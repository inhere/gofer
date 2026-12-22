package httpapi

import (
	"errors"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/gookit/rux/v2"

	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/inbox"
	"github.com/inhere/gofer/internal/job"
	"github.com/inhere/gofer/internal/today"
)

// N3 「今天」 (design docs/design/2026-10-09-n3-today-decision-home-design.md §2): the
// handlers only bind / validate and forward; the aggregation lives in internal/today.
// Reads follow the work-item rule (every person / job caller, never a worker transport
// token); the action audit is a person's (SEC-01 default-denies it for job credentials).

func (s *Server) todayReady(c *rux.Context) bool {
	if s.today == nil {
		writeError(c, http.StatusServiceUnavailable, "today unavailable", "no job store wired on this server")
		return false
	}
	return workNotAWorker(c)
}

// GET /v1/today?since=<unix>&include_exec=1
func (s *Server) handleToday(c *rux.Context) {
	if !s.todayReady(c) {
		return
	}
	var since int64
	if raw := strings.TrimSpace(c.Query("since")); raw != "" {
		parsed, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || parsed < 0 {
			writeError(c, http.StatusBadRequest, "invalid since", "since must be a non-negative unix timestamp")
			return
		}
		since = parsed
	}
	respHolder := today.Query{Since: since, IncludeExec: queryBool(c, "include_exec"), Lang: s.requestLang(c), DeferSnooze: true}
	if s.ceilingActive(c) {
		// gofer-7798 第二期: a caller whose ceiling bounds projects reads only the cards of its own —
		// a card that names no project counts as outside (ceilingAllowsProject). The unrestricted
		// caller passes no predicate at all, so its queue stays exactly what it was. The digest is
		// narrowed the same way: the literal project list for the 「自上次打开」 counts, the predicate
		// for the work items behind the title / text.
		scope := s.scopeFilter(c)
		respHolder.ProjectAllowed = scope
		respHolder.Projects = s.scopedProjectKeys(scope)
	}
	resp, err := s.today.Today(respHolder)
	if err != nil {
		writeError(c, http.StatusInternalServerError, "build today failed", err.Error())
		return
	}
	waiting, _, err := s.waitingFor(c, resp.Cards)
	if err != nil {
		writeError(c, http.StatusInternalServerError, "build today failed", err.Error())
		return
	}
	waiting, snoozed, err := s.today.ApplySnoozes(waiting, respHolder.IncludeExec, !s.ceilingActive(c))
	if err != nil {
		writeError(c, http.StatusInternalServerError, "build today failed", err.Error())
		return
	}
	resp.Snoozed = len(snoozed)
	waiting, err = s.filterClearedWaiting(c, waiting)
	if err != nil {
		writeError(c, http.StatusInternalServerError, "read inbox state failed", err.Error())
		return
	}
	resp.Waiting = waiting
	ic := s.inboxConfig()
	for i := range resp.Waiting {
		resp.Waiting[i].Column = inbox.Column(resp.Waiting[i], ic)
		// The shared delivery vocabulary (design 2026-12-04 §R2): the same mapping the inbox
		// items carry, so the home page and the inbox cannot disagree about a queued text.
		resp.Waiting[i].DeliveryState = inbox.DeliveryStateOf(resp.Waiting[i].Kind, resp.Waiting[i].Key)
	}
	s.scopeTodayStatus(c, &resp)
	c.JSON(http.StatusOK, resp)
}

// filterClearedWaiting hides waiting cards the caller already cleared in their personal inbox
// state (POST /v1/inbox/state action=clear) when the card's SourceRevision has not changed.
func (s *Server) filterClearedWaiting(c *rux.Context, cards []today.Card) ([]today.Card, error) {
	if len(cards) == 0 || callerKindFromCtx(c) != callerKindUser || s.jobs == nil || s.jobs.Meta() == nil || !s.inboxConfig().IsEnabled() {
		return cards, nil
	}
	caller := strings.TrimSpace(callerFromCtx(c))
	if caller == "" {
		return cards, nil
	}
	states, err := s.jobs.Meta().ListInboxItemStates(caller)
	if err != nil {
		return nil, err
	}
	if len(states) == 0 {
		return cards, nil
	}
	kept := make([]today.Card, 0, len(cards))
	for _, card := range cards {
		if st, exists := states[card.Key]; exists && st.ClearedAt != nil && st.SourceRevision == inbox.SourceRevision(card) {
			continue
		}
		kept = append(kept, card)
	}
	return kept, nil
}

// scopeTodayStatus narrows today's status bar for a caller under a ceiling (gofer-7798 第二期,
// 计划决策 2): the runner / worker rows keep only what the ceiling's workers / runners dimensions
// admit, the jobs-running-now count is recomputed over the caller's projects, and the
// server-global numbers (today's usage, the steward's day) are not returned at all. A caller
// without a ceiling leaves the response untouched.
func (s *Server) scopeTodayStatus(c *rux.Context, resp *today.Response) {
	ceil := s.ceilingOf(c)
	if ceil == nil {
		return
	}
	resp.Status.UsageToday = nil
	resp.Status.StewardToday = nil
	resp.Status.Runners.RunnerStatus = s.todayRunnersFor(ceil)
	resp.Status.Alerts = nil
	for _, name := range resp.Status.Runners.Offline {
		resp.Status.Alerts = append([]string{i18n.T(s.requestLang(c), "today.status.runner_offline", "name", name)}, resp.Status.Alerts...)
	}
	if len(ceil.Projects) == 0 || s.jobs == nil {
		return
	}
	byStatus, err := s.jobs.Meta().CountJobsByStatusProjects(s.scopedProjectKeys(s.scopeFilter(c)))
	if err != nil {
		return // a failed count must not break the home page
	}
	resp.Status.Runners.RunningJobs = byStatus[job.StatusRunning]
}

// todayRunnersFor is todayRunners for a caller under a ceiling: the built-in local runner only
// when the ceiling's runners dimension admits it, the registered workers it admits, and the peer
// runners it admits.
func (s *Server) todayRunnersFor(ceil *config.CallerCeiling) today.RunnerStatus {
	out := today.RunnerStatus{}
	if ceil.AllowsRunner(config.BuiltinLocalRunnerAlias) {
		out.Online, out.Total = 1, 1
	}
	for id := range s.workerConfigs() {
		if !ceil.AllowsWorker(id) {
			continue
		}
		out.Total++
		if s.workers != nil {
			if ws, ok := s.workers.WorkerStatus(id); ok && ws.Connected {
				out.Online++
				continue
			}
		}
		out.Offline = append(out.Offline, id)
	}
	probes := s.probeIndex()
	for name, rc := range s.runners {
		if rc.Type != runnerTypePeerHTTP || !ceil.AllowsRunner(name) {
			continue
		}
		out.Total++
		if pr, ok := probes[name]; ok && pr.Up {
			out.Online++
		} else {
			out.Offline = append(out.Offline, name)
		}
	}
	sort.Strings(out.Offline)
	return out
}

// POST /v1/today/actions {card_key, action_id, advice_action_id?, title?, label?, kind?}
func (s *Server) handleTodayAction(c *rux.Context) {
	if !s.todayReady(c) {
		return
	}
	if callerKindFromCtx(c) != callerKindUser {
		writeError(c, http.StatusForbidden, "today action requires a user caller", "only a person records home-page actions")
		return
	}
	var body today.ActionInput
	if err := c.BindJSON(&body); err != nil {
		writeError(c, http.StatusBadRequest, "invalid request body", err.Error())
		return
	}
	h, err := s.today.RecordAction(body, workBy(c))
	if err != nil {
		if errors.Is(err, today.ErrInvalidAction) {
			writeError(c, http.StatusBadRequest, "invalid today action", err.Error())
			return
		}
		writeError(c, http.StatusInternalServerError, "record today action failed", err.Error())
		return
	}
	c.JSON(http.StatusOK, h)
}

// GET /v1/today/handled?days=7
func (s *Server) handleTodayHandled(c *rux.Context) {
	if !s.todayReady(c) {
		return
	}
	days := 7
	if raw := strings.TrimSpace(c.Query("days")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 || n > today.MaxHandledDays {
			writeError(c, http.StatusBadRequest, "invalid days", "days must be 1-"+strconv.Itoa(today.MaxHandledDays))
			return
		}
		days = n
	}
	var rows []today.Handled
	var err error
	if s.ceilingActive(c) {
		// gofer-7798 第二期: the handled rows are recorded with the project the card belonged to, so
		// a restricted caller sees only its own.
		rows, err = s.today.HandledSinceScoped(days, s.scopeFilter(c))
	} else {
		rows, err = s.today.HandledSince(days)
	}
	if err != nil {
		writeError(c, http.StatusInternalServerError, "list handled failed", err.Error())
		return
	}
	c.JSON(http.StatusOK, map[string]any{"handled": rows, "days": days})
}

// todayRunners is the status bar's runner count: the built-in local runner (always
// up), the registered workers (connected or not) and the peer runners (probe up).
func (s *Server) todayRunners() today.RunnerStatus {
	out := today.RunnerStatus{Online: 1, Total: 1}
	for id := range s.workerConfigs() {
		out.Total++
		if s.workers != nil {
			if ws, ok := s.workers.WorkerStatus(id); ok && ws.Connected {
				out.Online++
				continue
			}
		}
		out.Offline = append(out.Offline, id)
	}
	probes := s.probeIndex()
	for name, rc := range s.runners {
		if rc.Type != runnerTypePeerHTTP {
			continue
		}
		out.Total++
		if pr, ok := probes[name]; ok && pr.Up {
			out.Online++
		} else {
			out.Offline = append(out.Offline, name)
		}
	}
	sort.Strings(out.Offline)
	return out
}
