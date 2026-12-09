package httpapi

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/gookit/rux/v2"

	"github.com/inhere/gofer/internal/authz"
	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/job"
	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/stage"
	"github.com/inhere/gofer/internal/util"
)

var planIDPattern = regexp.MustCompile(`^[A-Za-z0-9._:-]+$`)

func validExplicitPlanID(id string) bool {
	return len(id) >= jobstore.PlanIDMinLength && planIDPattern.MatchString(id)
}

type planView struct {
	PlanID      string `json:"plan_id"`
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
	Status      string `json:"status"`
	Owner       string `json:"owner,omitempty"`
	Progress    int    `json:"progress,omitempty"`
	// Project is the project this plan's todos are dispatched into (PLAN-02 P2).
	Project             string `json:"project,omitempty"`
	SupervisorSessionID string `json:"supervisor_session_id,omitempty"`
	// Paused holds the chain advance (PLAN-03); BlockedTodo names the item a failed
	// chain job parked the plan on ("" = not blocked, and status is then never
	// `blocked`).
	Paused      bool   `json:"paused,omitempty"`
	BlockedTodo string `json:"blocked_todo,omitempty"`
	// PausedReason and PausedUntil are the watch note of a paused plan: why it is held and
	// when to look at it again (unix seconds). Omitted when unset / not paused.
	PausedReason string `json:"paused_reason,omitempty"`
	PausedUntil  int64  `json:"paused_until,omitempty"`
	// Leader is the plan's own leader-round switch (LEAD-02): on|off, always present
	// (the default `off` is the fact the plan page's toggle renders).
	Leader string `json:"leader"`
	// Notify is the plan's end-notification switch (gofer-3db4): on|off, always present.
	// With it on, every job the plan dispatches tells the supervisor session that it
	// ended; a plan with it on and NO supervisor session notifies nobody, which the
	// `notify_unbound` warning below states out loud.
	Notify string `json:"notify"`
	// CompleteOn is when the plan's todos count as done: job (default) | merge, always present.
	CompleteOn string   `json:"complete_on"`
	Tags       []string `json:"tags,omitempty"`
	// Warnings carries what the write could not express as an error — today only "turning
	// the leader on will wake a round when the N member jobs still in flight finish"
	// (LEAD-02, 0.2 decision ④). Omitted when there is nothing to say.
	Warnings  []string `json:"warnings,omitempty"`
	CreatedAt int64    `json:"created_at"`
	UpdatedAt int64    `json:"updated_at"`
	// Flow is what a create did about the plan's flow (linked work item, current step, hints);
	// only the create response carries it.
	Flow *stage.PlanLink `json:"flow,omitempty"`
}

// planListItem 是 list 响应项：header + 进度汇总（列表进度条数据源，P4/T10）。
// completion 是唯一进度口径（待办优先、无待办回落 job，jobstore.RollupPlanCompletion）；
// counts / todo_counts 是原始汇总。detail（planDetail）另含 jobs/todos/decisions 明细。
type planListItem struct {
	planView
	Counts     jobstore.PlanCounts     `json:"counts"`
	TodoCounts jobstore.PlanTodoCounts `json:"todo_counts"`
	// NeedsReview counts the plan's jobs waiting for a human verdict (gofer-rj5e): the
	// plan overview's "待验收" progress segment and blocker column read it, and the
	// list carries it so the overview does not fetch every plan's detail.
	NeedsReview int `json:"needs_review"`
	// FailedJobs is the same figure as counts.failed (failed + timeout + cancelled),
	// spelled out for the blocker column.
	FailedJobs int                     `json:"failed_jobs"`
	Completion jobstore.PlanCompletion `json:"completion"`
	// Driver 是这个 plan 的推进引擎等级（record / assist / auto），未启用时为空并省略；
	// 列表行的「只记录」徽标读它（设计 2026-11-16 §1，R12），不用逐个拉详情。
	Driver string `json:"driver,omitempty"`
	// WorkItem is the flow the plan belongs to (the work item that links it); omitted when none does.
	WorkItem *planWorkItemView `json:"work_item,omitempty"`
}

// effectivePlanLeader normalises the column for the wire: anything that is not `on`
// (an empty string from a pre-LEAD-02 row, a value an older server wrote) reads as
// `off`, so a client never has to learn the column's history.
func effectivePlanLeader(leader string) string {
	if leader == jobstore.PlanLeaderOn {
		return jobstore.PlanLeaderOn
	}
	return jobstore.PlanLeaderOff
}

// effectivePlanNotify normalises the column for the wire, like effectivePlanLeader:
// anything that is not `on` reads as `off`, so a client never learns the column's
// history.
func effectivePlanNotify(notify string) string {
	if notify == jobstore.PlanNotifyOn {
		return jobstore.PlanNotifyOn
	}
	return jobstore.PlanNotifyOff
}

func toPlanView(p jobstore.Plan) planView {
	return planView{
		PlanID: p.PlanID, Title: p.Title, Description: p.Description,
		Status: p.Status, Owner: p.Owner, Progress: p.Progress,
		Project:             p.ProjectKey,
		SupervisorSessionID: p.SupervisorSessionID,
		Paused:              p.Paused,
		BlockedTodo:         p.BlockedTodo,
		PausedReason:        p.PausedReason,
		PausedUntil:         p.PausedUntil,
		Leader:              effectivePlanLeader(p.Leader),
		Notify:              effectivePlanNotify(p.Notify),
		CompleteOn:          effectivePlanCompleteOn(p.CompleteOn),
		Tags:                p.Tags,
		CreatedAt:           p.CreatedAt, UpdatedAt: p.UpdatedAt,
	}
}

type todoView struct {
	TodoID string `json:"todo_id"`
	PlanID string `json:"plan_id"`
	JobID  string `json:"job_id,omitempty"`
	Title  string `json:"title"`
	Done   bool   `json:"done"`
	// Lifecycle fields (Part C §C2): status pending|ready|doing|done|skipped with
	// auto-stamped transition times and a short outcome note.
	Status    string `json:"status"`
	StartedAt int64  `json:"started_at,omitempty"`
	DoneAt    int64  `json:"done_at,omitempty"`
	Note      string `json:"note,omitempty"`
	Sort      int    `json:"sort,omitempty"`
	CreatedAt int64  `json:"created_at"`
	UpdatedAt int64  `json:"updated_at"`
	// PLAN-02 P2 dispatch fields: the agent this item is assigned to, the project it
	// runs in (overriding the plan's), the task book + vars, its verify step, review
	// gate, runner, cwd and timeout — and dispatch_error, the reason the last dispatch
	// attempt started nothing.
	Assignee      string            `json:"assignee,omitempty"`
	Project       string            `json:"project,omitempty"`
	Template      string            `json:"template,omitempty"`
	Vars          map[string]string `json:"vars,omitempty"`
	Verify        []string          `json:"verify,omitempty"`
	Review        bool              `json:"review,omitempty"`
	Runner        string            `json:"runner,omitempty"`
	Cwd           string            `json:"cwd,omitempty"`
	TimeoutSec    int               `json:"timeout_sec,omitempty"`
	DispatchError string            `json:"dispatch_error,omitempty"`
	// PLAN-03 chain fields: After lists the items this one waits for, Auto whether the
	// chain may start it, Cmd the argv of an exec item.
	After []string `json:"after,omitempty"`
	Auto  bool     `json:"auto"`
	Cmd   []string `json:"cmd,omitempty"`
	// Model is the model the item's job asks for (empty = the agent's own default).
	Model string `json:"model,omitempty"`
	// Budget is the spend ceiling the item's job runs under (N2 §B; absent = unlimited).
	Budget *job.Budget `json:"budget,omitempty"`
	// Acceptance is the item's acceptance criteria (gofer-3nxa.4).
	Acceptance string `json:"acceptance,omitempty"`
	// CheckPrompt / CheckPromptSource are the item's delivery-check requirement and its source.
	CheckPrompt       string `json:"check_prompt,omitempty"`
	CheckPromptSource string `json:"check_prompt_source,omitempty"`
	// Scope is the item's declared change scope (path globs, gofer-3nxa.3).
	Scope []string `json:"scope,omitempty"`
	// PrimeKeywords are the task keywords of the item's job (gofer-11tz): the job the
	// item dispatches gets its tracker-prime material selected and ranked by them.
	PrimeKeywords []string `json:"prime_keywords,omitempty"`
	// ContinueFrom names the todo whose agent session this item continues; ContinuedBy
	// the successor that has taken THIS item's session; ContinueNote why the last
	// dispatch did not continue (empty when it did, or was never tried).
	ContinueFrom string `json:"continue_from,omitempty"`
	ContinuedBy  string `json:"continued_by,omitempty"`
	ContinueNote string `json:"continue_note,omitempty"`
	// Revises is the todo this item replaces after somebody sent it back (reject-todo),
	// ReviseReason the reason given; both empty for an ordinary item. A `revision` item's
	// replacements are the items whose revises names it.
	Revises      string `json:"revises,omitempty"`
	ReviseReason string `json:"revise_reason,omitempty"`
	// Jobs are the runs attached to this todo (jobs.todo_id, SUP-01 C), newest
	// first — the plan view shows them under the item instead of asking the client
	// for one jobs query per todo. Empty for an item nobody has run.
	Jobs []todoJobView `json:"jobs,omitempty"`
}

// todoJobView is one job attached to a todo: enough to link to it and see how it
// went at a glance (id/status/agent/duration).
type todoJobView struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	Agent  string `json:"agent,omitempty"`
	// StartedAt/EndedAt are unix seconds (EndedAt 0 while the run is live) and
	// DurationSec is how long it took (or has been running) — the "用时" the plan
	// view shows.
	StartedAt   int64 `json:"started_at,omitempty"`
	EndedAt     int64 `json:"ended_at,omitempty"`
	DurationSec int64 `json:"duration_sec,omitempty"`
	// DeliveryState / PRURL summarise the job's delivery outcome (job.DeliveryResult
	// state and PR link) so the plan view can show "PR opened" / "delivery failed"
	// next to the run. Absent when the job has no (decodable) delivery record.
	DeliveryState string `json:"delivery_state,omitempty"`
	PRURL         string `json:"pr_url,omitempty"`
}

func toTodoJobView(rec jobstore.JobRecord, now int64) todoJobView {
	end := rec.EndedAt
	if end == 0 {
		end = now
	}
	dur := end - rec.StartedAt
	if dur < 0 {
		dur = 0
	}
	v := todoJobView{
		ID: rec.ID, Status: rec.Status, Agent: rec.Agent,
		StartedAt: rec.StartedAt, EndedAt: rec.EndedAt, DurationSec: dur,
	}
	if d := job.DeliveryFromJSON(rec.DeliveryJSON); d != nil {
		v.DeliveryState, v.PRURL = d.State, d.PRURL
	}
	return v
}

// todoJobsByTodo loads the jobs attached to each of a plan's todos (one query per
// todo, bounded — a plan has tens of items, not thousands). A failure leaves that
// item's list empty rather than failing the whole plan view: the checklist itself
// is what the page is for.
func (s *Server) todoJobsByTodo(todos []jobstore.PlanTodo) map[string][]todoJobView {
	now := time.Now().Unix()
	out := make(map[string][]todoJobView, len(todos))
	for _, t := range todos {
		recs, err := s.jobs.Meta().ListJobsByTodo(t.TodoID, todoJobsLimit)
		if err != nil {
			slog.Warn("plan view: list todo jobs", "todo_id", t.TodoID, "err", err)
			continue
		}
		views := make([]todoJobView, 0, len(recs))
		for _, rec := range recs {
			views = append(views, toTodoJobView(rec, now))
		}
		out[t.TodoID] = views
	}
	return out
}

// todoJobsLimit bounds the runs listed per todo (the newest ones are the ones a
// reader acts on; the full history is `job list`).
const todoJobsLimit = 10

func toTodoView(t jobstore.PlanTodo) todoView {
	return todoView{
		TodoID: t.TodoID, PlanID: t.PlanID, JobID: t.JobID, Title: t.Title,
		Done: t.Done, Status: t.Status, StartedAt: t.StartedAt, DoneAt: t.DoneAt,
		Note: t.Note, Sort: t.Sort, CreatedAt: t.CreatedAt, UpdatedAt: t.UpdatedAt,
		Assignee: t.Assignee, Project: t.ProjectKey, Template: t.Template,
		Vars: t.Vars, Verify: t.Verify, Review: t.Review, Runner: t.Runner,
		Cwd: t.Cwd, TimeoutSec: t.TimeoutSec, DispatchError: t.DispatchError,
		After: t.After, Auto: t.Auto, Cmd: t.Cmd, Model: t.Model, Budget: t.Budget,
		Acceptance: t.Acceptance, CheckPrompt: t.CheckPrompt, CheckPromptSource: t.CheckPromptSource, Scope: t.Scope, PrimeKeywords: t.PrimeKeywords,
		ContinueFrom: t.ContinueFrom, ContinuedBy: t.ContinuedBy, ContinueNote: t.ContinueNote,
		Revises: t.Revises, ReviseReason: t.ReviseReason,
	}
}

type createPlanReq struct {
	PlanID      string `json:"plan_id,omitempty"`
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
	// Project is the project this plan's todos are dispatched into (PLAN-02 P2); a
	// todo may still override it. Empty = the plan names none.
	Project             string `json:"project,omitempty"`
	SupervisorSessionID string `json:"supervisor_session_id,omitempty"`
	// Leader opts the plan into leader rounds at creation (LEAD-02, `plan create
	// --leader`). Empty/`off` is the default.
	Leader string `json:"leader,omitempty"`
	// Notify opts the plan into end-notifications at creation (gofer-3db4, `plan create
	// --notify`): every job it dispatches tells the plan's supervisor session that it
	// ended. Empty/`off` is the default.
	Notify string `json:"notify,omitempty"`
	// CompleteOn picks when the plan's todos count as done: job (default) | merge.
	CompleteOn string   `json:"complete_on,omitempty"`
	Tags       []string `json:"tags,omitempty"`
	// Issue / WorkItemID name the flow the plan belongs to: the plan is linked to the work item
	// (`work link --plan`) when it has a flow in progress. NoStageHint silences the "no flow
	// yet" hint.
	Issue       string `json:"issue,omitempty"`
	WorkItemID  string `json:"work_item_id,omitempty"`
	NoStageHint bool   `json:"no_stage_hint,omitempty"`
}

// updatePlanReq is the PATCH /v1/plans/{id} body (P6): move a plan along its lifecycle
// and/or flip its leader switch (LEAD-02). Every field is optional and an absent one
// keeps the plan's current value; at least one must be present. The order of the two
// writes is the handler's business (status first, then the switch).
// 系统不自动推进 plan 状态（C2：plan 是纯归组），全部由调用方显式置。
type updatePlanReq struct {
	Status   string `json:"status,omitempty"`
	Progress *int   `json:"progress,omitempty"`
	// Leader flips the per-plan leader-round switch: on|off. Empty = leave it alone.
	Leader string `json:"leader,omitempty"`
	// Notify flips the per-plan end-notification switch: on|off. A pointer so an omitted
	// field preserves the plan's value while an explicit `off` turns it off (gofer-3db4).
	Notify              *string   `json:"notify,omitempty"`
	CompleteOn          *string   `json:"complete_on,omitempty"`
	Tags                *[]string `json:"tags,omitempty"`
	Untag               []string  `json:"untag,omitempty"`
	SupervisorSessionID *string   `json:"supervisor_session_id,omitempty"`
	// Expect is the card's fingerprint (see stale_card.go); empty = no condition.
	Expect string `json:"expect,omitempty"`
}

// planStatusRemovedActive is the retired plan status (F15): `active` duplicated `open`
// — nothing ever set it and nothing distinguished the two — so PATCHing it now fails
// with a pointer to the surviving value instead of a bare "invalid status" (an operator
// or a script that still sends it needs to know what to send instead).
const planStatusRemovedActive = "active"

// validPlanStatus 白名单：jobstore.SetPlanStatus 不校验取值，必须在入口挡住。
// `blocked` 也在列：它是 PLAN-03 的链停状态，由推进逻辑写入，也允许人工把 plan
// 直接标成 blocked（与 open 一样是"等人处理"的显式表达）。
func validPlanStatus(s string) bool {
	switch s {
	case jobstore.PlanOpen, jobstore.PlanDone, jobstore.PlanArchived, jobstore.PlanBlocked:
		return true
	}
	return false
}

func (s *Server) handleCreatePlan(c *rux.Context) {
	var body createPlanReq
	if err := c.BindJSON(&body); err != nil {
		writeError(c, http.StatusBadRequest, "invalid request body", err.Error())
		return
	}
	if !s.requireProjectScope(c, strings.TrimSpace(body.Project)) {
		return
	}
	planID := strings.TrimSpace(body.PlanID)
	if planID != "" && !validExplicitPlanID(planID) {
		writeError(c, http.StatusBadRequest, "invalid plan id", "plan id must be at least 9 characters (short ids are too easy to collide) and contain only A-Z, a-z, 0-9, '.', '_', ':' or '-'")
		return
	}
	if planID == "" {
		planID = util.ShortID("plan-", time.Now())
	}
	if body.SupervisorSessionID != "" && callerFromCtx(c) == "" {
		writeError(c, http.StatusUnauthorized, "authenticated caller required", "supervisor_session_id cannot be bound without an authenticated caller")
		return
	}
	leader := strings.TrimSpace(body.Leader)
	if leader == "" {
		leader = jobstore.PlanLeaderOff
	}
	if !jobstore.ValidPlanLeader(leader) {
		writeError(c, http.StatusBadRequest, "invalid leader", "leader must be on or off")
		return
	}
	// gofer-3db4: the end-notification switch. Like leader it defaults to off, so an old
	// client (one that never sends the field) creates a plan that notifies nobody.
	planNotify := strings.TrimSpace(body.Notify)
	if planNotify == "" {
		planNotify = jobstore.PlanNotifyOff
	}
	if !jobstore.ValidPlanNotify(planNotify) {
		writeError(c, http.StatusBadRequest, "invalid notify", "notify must be on or off")
		return
	}
	completeOn, ok := parseCreateCompleteOn(c, body.CompleteOn)
	if !ok {
		return
	}
	now := time.Now().Unix()
	p := jobstore.Plan{
		PlanID: planID, Title: body.Title, Description: body.Description,
		Status: jobstore.PlanOpen, Owner: callerFromCtx(c),
		ProjectKey:          strings.TrimSpace(body.Project),
		SupervisorSessionID: strings.TrimSpace(body.SupervisorSessionID),
		Leader:              leader,
		Notify:              planNotify,
		CompleteOn:          completeOn,
		Tags:                jobstore.NormalizePlanTags(body.Tags),
		CreatedAt:           now, UpdatedAt: now,
	}
	if p.SupervisorSessionID != "" {
		// Binding a session at CREATE time is the same question PATCH asks, and the design
		// keeps this route Public (附录 A #93: 「仅在绑定 supervisor_session_id 时要求会话属于
		// 本人或 can_admin」), so the arm stays in the handler: the root check is the
		// plan.supervise.others permission, which is 仅根 (authz.PermPlanSuperviseOthers).
		if err := validatePlanSupervisorSession(s.jobs.Meta(), p.SupervisorSessionID, p.Owner, p.ProjectKey, s.callerIsRootAdmin(c)); err != nil {
			writeError(c, http.StatusBadRequest, "invalid supervisor session", err.Error())
			return
		}
	}
	if _, ok, _ := s.jobs.Meta().GetPlan(planID); ok {
		writeError(c, http.StatusConflict, "plan already exists", "plan already exists")
		return
	}
	if strings.TrimSpace(body.Issue) != "" || strings.TrimSpace(body.WorkItemID) != "" {
		// Linking the plan is a work-item write: the same readiness and caller rules as `work link`.
		if !s.workReady(c) || !workNotAWorker(c) {
			return
		}
	}
	if wid := strings.TrimSpace(body.WorkItemID); wid != "" {
		if _, ok, _ := s.jobs.Meta().GetWorkItem(wid); !ok {
			writeError(c, http.StatusNotFound, "work item not found", wid)
			return
		}
		if !s.requireResourceScope(c, "work_item", wid) {
			return
		}
	}
	if issue := strings.TrimSpace(body.Issue); issue != "" {
		// An item already linked to the issue may belong to a project outside the caller's scope.
		if linked, err := s.work.Store().WorkItemsLinkedToIssue(issue); err == nil && len(linked) > 0 {
			if !s.requireResourceScope(c, "work_item", linked[0].ID) {
				return
			}
		}
	}
	if err := s.jobs.Meta().InsertPlan(p); err != nil {
		writeError(c, http.StatusInternalServerError, "create plan failed", err.Error())
		return
	}
	view := toPlanView(p)
	view.Flow = s.linkNewPlan(c, planID, body, p.ProjectKey)
	// gofer-3db4: notify on with nobody to tell is the one combination whose promise
	// cannot be kept — the create says it instead of failing silently at each dispatch.
	if p.NotifyOn() && p.SupervisorSessionID == "" {
		view.Warnings = append(view.Warnings, "notify is on but the plan has no supervisor session: its jobs notify nobody (bind one with supervisor_session_id)")
	}
	c.JSON(http.StatusOK, view)
}

// handleListPlans returns one page of plans plus the paging facts around it (F-d).
// Query params: status, project, q (plan-id prefix or title substring), limit, offset —
// a non-numeric limit/offset falls back to 0 (the default page / no skip), like the job
// list. The response carries the effective limit and offset, so a caller that named
// neither (or asked for more than the cap) can still render "showing a–b of total".
func (s *Server) handleListPlans(c *rux.Context) {
	limit, _ := strconv.Atoi(c.Query("limit"))
	offset, _ := strconv.Atoi(c.Query("offset"))
	statuses := strings.Split(c.Query("status"), ",")
	if len(statuses) == 1 && strings.TrimSpace(statuses[0]) == "" {
		statuses = nil
	}
	filter := jobstore.PlanFilter{
		Status:     "",
		Statuses:   statuses,
		ProjectKey: c.Query("project"),
		Q:          c.Query("q"),
		Tags:       c.Req.URL.Query()["tag"],
		Limit:      limit,
		Offset:     offset,
	}
	list, err := s.jobs.Meta().ListPlans(filter)
	if err != nil {
		writeError(c, http.StatusInternalServerError, "list plans failed", err.Error())
		return
	}
	total, err := s.jobs.Meta().CountPlans(filter)
	if err != nil {
		writeError(c, http.StatusInternalServerError, "count plans failed", err.Error())
		return
	}
	// Filter: a restricted caller sees the plans of its projects only, and the total must
	// not leak how many others exist.
	if s.ceilingActive(c) {
		list = scopeRows(s, c, list, func(p jobstore.Plan) string { return p.ProjectKey })
		total = len(list)
	}
	ids := make([]string, len(list))
	for i, p := range list {
		ids[i] = p.PlanID
	}
	// One grouped query for every listed plan's todos and one for its jobs (no per-plan
	// query): the overview needs the todo roll-up, the job roll-up and the needs-review
	// / failed figures of each row.
	todoCounts, err := s.jobs.Meta().PlanTodoCountsByPlan(ids)
	if err != nil {
		writeError(c, http.StatusInternalServerError, "plan todo counts failed", err.Error())
		return
	}
	jobCounts, err := s.jobs.Meta().PlanJobStatusCountsByPlan(ids)
	if err != nil {
		writeError(c, http.StatusInternalServerError, "plan job counts failed", err.Error())
		return
	}
	out := make([]planListItem, 0, len(list))
	// 一次查出所有启用推进引擎的 plan（不是一个 plan 一次查询），列表行据此显示等级徽标。
	drivers, err := s.jobs.Meta().ListPlanDrivers()
	if err != nil {
		writeError(c, http.StatusInternalServerError, "plan drivers failed", err.Error())
		return
	}
	driverLevel := make(map[string]string, len(drivers))
	for _, d := range drivers {
		driverLevel[d.PlanID] = d.Level
	}
	flows, err := s.jobs.Meta().PlanFlows(ids)
	if err != nil {
		writeError(c, http.StatusInternalServerError, "plan flows failed", err.Error())
		return
	}
	for _, p := range list {
		jc, tc := jobstore.RollupPlanCounts(jobCounts[p.PlanID]), todoCounts[p.PlanID]
		out = append(out, planListItem{
			planView:    toPlanView(p),
			Counts:      jc,
			TodoCounts:  tc,
			NeedsReview: jobCounts[p.PlanID][job.StatusNeedsReview],
			FailedJobs:  jc.Failed,
			Completion:  jobstore.RollupPlanCompletion(jc, tc),
			Driver:      driverLevel[p.PlanID],
		})
		if f, ok := flows[p.PlanID]; ok {
			out[len(out)-1].WorkItem = toPlanWorkItemView(f)
		}
	}
	c.JSON(http.StatusOK, map[string]any{
		"plans":  out,
		"total":  total,
		"limit":  jobstore.NormalizePlanLimit(limit),
		"offset": max(offset, 0),
	})
}

// planUsageView is the plan's token/cost roll-up on the wire (PLAN-02 P2): what the
// plan's jobs reported, in total and per agent. jobs counts every attached job (one
// that reported no usage still ran); the sums only see the rows that carried numbers.
type planUsageView struct {
	Jobs        int   `json:"jobs"`
	TotalTokens int64 `json:"total_tokens"`
	// CacheReadTokens / CacheWriteTokens are the prompt-cache totals of the plan's jobs.
	CacheReadTokens  int64                     `json:"cache_read_tokens"`
	CacheWriteTokens int64                     `json:"cache_write_tokens"`
	CostUSD          float64                   `json:"cost_usd"`
	ByAgent          map[string]planUsageAgent `json:"by_agent"`
	// Session is the usage of the plan's supervising terminal session (Claude Code and
	// its sub-agents) attributed to the plan at ingest: only deltas reported while the
	// session was bound and the plan open/blocked. Omitted when nothing was attributed.
	Session *planSessionUsageView `json:"session,omitempty"`
	// Overall is jobs + session: the plan's whole token / cost bill.
	Overall planUsageOverall `json:"overall"`
}

// planSessionUsageView is sessionUsageView plus how many sessions contributed (a plan
// rebound to another session keeps the first one's share).
type planSessionUsageView struct {
	sessionUsageView
	Sessions int `json:"sessions"`
}

type planUsageOverall struct {
	TotalTokens int64   `json:"total_tokens"`
	CostUSD     float64 `json:"cost_usd"`
	// EstimatedCostUSD is the part of CostUSD estimated from the pricing table
	// (gofer-2ldy) — usage that reported no cost of its own.
	EstimatedCostUSD float64 `json:"estimated_cost_usd,omitempty"`
}

type planUsageAgent struct {
	Jobs             int     `json:"jobs"`
	TotalTokens      int64   `json:"total_tokens"`
	InputTokens      int64   `json:"input_tokens"`
	OutputTokens     int64   `json:"output_tokens"`
	CacheReadTokens  int64   `json:"cache_read_tokens"`
	CacheWriteTokens int64   `json:"cache_write_tokens"`
	CostUSD          float64 `json:"cost_usd"`
}

func toPlanUsageView(u jobstore.PlanUsage, su jobstore.PlanSessionUsage, price func(string) (config.ModelPrice, bool)) planUsageView {
	byAgent := make(map[string]planUsageAgent, len(u.ByAgent))
	for key, a := range u.ByAgent {
		byAgent[key] = planUsageAgent{
			Jobs: a.Jobs, TotalTokens: a.TotalTokens, InputTokens: a.InputTokens,
			OutputTokens: a.OutputTokens, CostUSD: a.CostUSD,
			CacheReadTokens: a.CacheReadTokens, CacheWriteTokens: a.CacheWriteTokens,
		}
	}
	v := planUsageView{Jobs: u.Jobs, TotalTokens: u.TotalTokens, CostUSD: u.CostUSD, ByAgent: byAgent,
		CacheReadTokens: u.CacheReadTokens, CacheWriteTokens: u.CacheWriteTokens,
		Overall: planUsageOverall{TotalTokens: u.TotalTokens, CostUSD: u.CostUSD}}
	if !su.Usage.Empty() {
		tot := su.Usage.Total()
		v.Session = &planSessionUsageView{
			sessionUsageView: sessionUsageView{Main: su.Usage.Main, Sub: su.Usage.Sub, Total: tot, ByModel: su.Usage.ByModel},
			Sessions:         su.Sessions,
		}
		v.Overall.TotalTokens += tot.TotalTokens
		v.Overall.CostUSD += tot.CostUSD
		if price != nil {
			est, unpriced := su.Usage.EstimateCost(price)
			v.Session.EstimatedCostUSD, v.Session.UnpricedModels = est, unpriced
			v.Overall.CostUSD += est
			v.Overall.EstimatedCostUSD += est
		}
	}
	return v
}

type planDetail struct {
	planView
	Counts     jobstore.PlanCounts     `json:"counts"`
	TodoCounts jobstore.PlanTodoCounts `json:"todo_counts"`
	// NeedsReview / FailedJobs mirror the list item's fields (gofer-rj5e), so the plan
	// page's progress header reads the same figures as the overview.
	NeedsReview int                     `json:"needs_review"`
	FailedJobs  int                     `json:"failed_jobs"`
	Completion  jobstore.PlanCompletion `json:"completion"`
	Usage       planUsageView           `json:"usage"`
	Jobs        []job.JobResult         `json:"jobs"`
	Todos       []todoView              `json:"todos"`
	Decisions   []decisionView          `json:"decisions"`
	// LeaderRound is the plan's leader-round state (MCP-05 阶段 B): the cap, how many
	// rounds the plan has spent and the last leader job it started — the "leader 第 N/M
	// 轮" line the plan page shows, plus the link to the round's job. LEAD-02: present
	// only while the plan itself is opted in (`"leader": "on"`), and it no longer shares
	// the `leader` key with the switch above.
	LeaderRound *planLeaderRoundView `json:"leader_round,omitempty"`
	// WorkItem is the flow the plan belongs to (the work item that links it); omitted when none does.
	WorkItem *planWorkItemView `json:"work_item,omitempty"`
}

// planLeaderRoundView is the leader-round state of one plan (MCP-05 阶段 B). Round counts
// the rounds SPENT (a leader job was started), so "round 0" means the leader has not been
// woken for this plan yet; MaxRounds is the configured cap; Active says the GLOBAL master
// switch is on, i.e. whether a round would actually fire for this plan (LEAD-02).
type planLeaderRoundView struct {
	Round     int    `json:"round"`
	MaxRounds int    `json:"max_rounds"`
	LastJobID string `json:"last_job_id,omitempty"`
	Active    bool   `json:"active"`
}

func (s *Server) handleGetPlan(c *rux.Context) {
	id := c.Param("id")
	p, ok, err := s.jobs.Meta().GetPlan(id)
	if err != nil {
		writeError(c, http.StatusInternalServerError, "get plan failed", err.Error())
		return
	}
	if !ok {
		writeError(c, http.StatusNotFound, "unknown plan", "no plan with id "+id)
		return
	}
	jobs, err := s.jobs.ListJobs(job.ListOpts{Plan: id, Limit: 1000})
	if err != nil {
		writeError(c, http.StatusInternalServerError, "list plan jobs failed", err.Error())
		return
	}
	raw, err := s.jobs.Meta().PlanJobStatusCounts(id)
	if err != nil {
		writeError(c, http.StatusInternalServerError, "plan counts failed", err.Error())
		return
	}
	todos, err := s.jobs.Meta().ListTodosByPlan(id)
	if err != nil {
		writeError(c, http.StatusInternalServerError, "list plan todos failed", err.Error())
		return
	}
	todoViews := make([]todoView, 0, len(todos))
	jobsByTodo := s.todoJobsByTodo(todos)
	for _, t := range todos {
		tv := toTodoView(t)
		tv.Jobs = jobsByTodo[t.TodoID]
		todoViews = append(todoViews, tv)
	}
	jc, tc := jobstore.RollupPlanCounts(raw), jobstore.CountTodos(todos)
	// Additive: inline the plan's decisions so PlanDetail gets everything in one
	// request on the existing poll (decision channel, Part C §C3).
	decisions, err := s.jobs.Meta().ListDecisions("", id)
	if err != nil {
		writeError(c, http.StatusInternalServerError, "list plan decisions failed", err.Error())
		return
	}
	decisionViews := make([]decisionView, 0, len(decisions))
	for _, d := range decisions {
		decisionViews = append(decisionViews, toDecisionView(*d))
	}
	// PLAN-02 P2: the plan's own usage roll-up, so the plan page answers "what has this
	// cost so far" without opening every job of it.
	usage, err := s.jobs.Meta().PlanUsage(id)
	if err != nil {
		writeError(c, http.StatusInternalServerError, "plan usage failed", err.Error())
		return
	}
	sessUsage, err := s.jobs.Meta().PlanSessionUsage(id)
	if err != nil {
		writeError(c, http.StatusInternalServerError, "plan session usage failed", err.Error())
		return
	}
	var leaderRound *planLeaderRoundView
	if effectivePlanLeader(p.Leader) == jobstore.PlanLeaderOn {
		st := s.jobs.LeaderStatus(id)
		leaderRound = &planLeaderRoundView{
			Round: st.Round, MaxRounds: st.MaxRounds, LastJobID: st.LastJobID, Active: st.Enabled,
		}
	}
	uv := toPlanUsageView(usage, sessUsage, s.priceFor)
	if s.projects != nil {
		// gofer-2ldy: the plan's jobs that reported no cost, priced from the table.
		cfg := s.projects.Config()
		for _, j := range jobs {
			if e := job.EstimateJobCost(cfg, j); e > 0 {
				uv.Overall.CostUSD += e
				uv.Overall.EstimatedCostUSD += e
			}
		}
	}
	c.JSON(http.StatusOK, planDetail{
		planView:    toPlanView(p),
		Counts:      jc,
		TodoCounts:  tc,
		NeedsReview: raw[job.StatusNeedsReview],
		FailedJobs:  jc.Failed,
		Completion:  jobstore.RollupPlanCompletion(jc, tc),
		Usage:       uv,
		Jobs:        jobs,
		Todos:       todoViews,
		Decisions:   decisionViews,
		LeaderRound: leaderRound,
		WorkItem:    s.planWorkItemOf(id),
	})
}

func (s *Server) handleUpdatePlan(c *rux.Context) {
	id := c.Param("id")
	var body updatePlanReq
	if err := c.BindJSON(&body); err != nil {
		writeError(c, http.StatusBadRequest, "invalid request body", err.Error())
		return
	}
	status := strings.TrimSpace(body.Status)
	if status != "" && !validPlanStatus(status) {
		if status == planStatusRemovedActive {
			writeError(c, http.StatusBadRequest, "invalid status",
				`status "active" was removed; use "open"`)
			return
		}
		writeError(c, http.StatusBadRequest, "invalid status",
			"status must be one of open/done/archived/blocked")
		return
	}
	// LEAD-02: the leader switch rides the same PATCH (`plan set <plan> --leader on`), so
	// every field is optional — but a body that would change nothing is a caller's bug,
	// not a silent 200.
	leader := strings.TrimSpace(body.Leader)
	if leader != "" && !jobstore.ValidPlanLeader(leader) {
		writeError(c, http.StatusBadRequest, "invalid leader", "leader must be on or off")
		return
	}
	// gofer-3db4: the end-notification switch rides the same PATCH (`plan set <plan>
	// --notify on|off`). Validated before anything is written, like leader.
	planNotify := ""
	if body.Notify != nil {
		planNotify = strings.TrimSpace(*body.Notify)
		if !jobstore.ValidPlanNotify(planNotify) {
			writeError(c, http.StatusBadRequest, "invalid notify", "notify must be on or off")
			return
		}
	}
	completeOn, ok := parseUpdateCompleteOn(c, body.CompleteOn)
	if !ok {
		return
	}
	// `expect` is a condition, never an update on its own: a body that only carries it is
	// still 「nothing to update」.
	if err := s.jobs.Meta().GuardPlanFingerprint(id, body.Expect); err != nil {
		if s.staleOr(c, err, "update plan", "") {
			return
		}
		writeError(c, http.StatusInternalServerError, "update plan failed", err.Error())
		return
	}
	if status == "" && body.Progress == nil && leader == "" && body.Tags == nil && len(body.Untag) == 0 && body.SupervisorSessionID == nil && body.Notify == nil && completeOn == "" {
		writeError(c, http.StatusBadRequest, "nothing to update",
			"give at least one of status / progress / leader / notify / tags / untag")
		return
	}
	// SetPlanStatus 用裸 UPDATE、不看 affected rows：不存在的 plan 会「假成功」。
	// 故先 GetPlan 判存在（同 handleAttachPlanJob 的前置模式）。
	prev, ok, err := s.jobs.Meta().GetPlan(id)
	if err != nil {
		writeError(c, http.StatusInternalServerError, "get plan failed", err.Error())
		return
	} else if !ok {
		writeError(c, http.StatusNotFound, "unknown plan", "no plan with id "+id)
		return
	}
	// The route's plan-manage rule (InHandler(plan.manage.others, deny)) runs BEFORE anything
	// is written: someone else's plan is not this caller's to change.
	if !s.mayManagePlan(c, prev.Owner) {
		s.denyPlanAction(c, authz.PermPlanManageOthers)
		return
	}
	// LEAD-02 + design §1: flipping the per-plan leader switch ON is one of the job.submit
	// entries (「PATCH 开启 leader」) — the flip arms the plan's leader rounds, so it needs the
	// permission, and it is asked BEFORE the switch is written.
	turningOn := leader == jobstore.PlanLeaderOn && effectivePlanLeader(prev.Leader) != jobstore.PlanLeaderOn
	if turningOn && !s.can(c, authz.PermJobSubmit) {
		s.denyPlanAction(c, authz.PermJobSubmit)
		return
	}
	if body.SupervisorSessionID != nil {
		caller := callerFromCtx(c)
		// A plan is the operator's artifact: its OWNER moves the supervisor binding, and so
		// does a caller holding plan.supervise.others — the permission form of the old
		// can_admin arm (design §1: 给他人 plan 绑定 supervisor，或绑定他人会话). The owner is
		// whoever created the plan (often an agent), and after a token split the person on
		// the web is a different caller entirely and must still be able to fix the binding
		// (gofer-ka6r).
		supervise := s.maySupervisePlan(c)
		if !supervise && (prev.Owner == "" || caller == "" || prev.Owner != caller) {
			s.denyPlanAction(c, authz.PermPlanSuperviseOthers)
			return
		}
		sid := strings.TrimSpace(*body.SupervisorSessionID)
		if sid != "" {
			if err := validatePlanSupervisorSession(s.jobs.Meta(), sid, caller, prev.ProjectKey, supervise); err != nil {
				writeError(c, http.StatusBadRequest, "invalid supervisor session", err.Error())
				return
			}
		}
	}
	progress := -1 // <0 = 保持原 progress（plans.go:112）
	if body.Progress != nil {
		progress = *body.Progress
	}
	next := status
	if next == "" {
		next = prev.Status // 省略 status 时保持现状（LEAD-02：允许只改 leader）
	}
	if err := s.jobs.Meta().SetPlanStatus(id, next, progress); err != nil {
		writeError(c, http.StatusInternalServerError, "update plan failed", err.Error())
		return
	}
	// PLAN-03: keep "status=blocked ⟺ blocked_todo is set" true — a human moving the
	// plan off `blocked` by hand also clears the item it parked on (the reverse, an
	// explicit status=blocked with no item, is a plan-level note and leaves it empty).
	if status != "" && status != jobstore.PlanBlocked {
		if err := s.jobs.Meta().ClearPlanBlocked(id); err != nil {
			writeError(c, http.StatusInternalServerError, "update plan failed", err.Error())
			return
		}
	}
	if leader != "" {
		if err := s.jobs.Meta().SetPlanLeader(id, leader); err != nil {
			writeError(c, http.StatusInternalServerError, "update plan failed", err.Error())
			return
		}
	}
	if body.Tags != nil || len(body.Untag) > 0 {
		if _, ok, err := s.jobs.Meta().UpdatePlanTags(id, body.Tags, body.Untag); err != nil {
			writeError(c, http.StatusInternalServerError, "update plan tags failed", err.Error())
			return
		} else if !ok {
			writeError(c, http.StatusNotFound, "unknown plan", "no plan with id "+id)
			return
		}
	}
	if body.SupervisorSessionID != nil {
		if err := s.jobs.Meta().SetPlanSupervisorSessionID(id, strings.TrimSpace(*body.SupervisorSessionID)); err != nil {
			writeError(c, http.StatusInternalServerError, "update plan supervisor session failed", err.Error())
			return
		}
	}
	if body.Notify != nil {
		if err := s.jobs.Meta().SetPlanNotify(id, planNotify); err != nil {
			writeError(c, http.StatusInternalServerError, "update plan notify failed", err.Error())
			return
		}
	}
	if completeOn != "" {
		if err := s.jobs.Meta().SetPlanCompleteOn(id, completeOn); err != nil {
			writeError(c, http.StatusInternalServerError, "update plan complete_on failed", err.Error())
			return
		}
	}
	p, ok, err := s.jobs.Meta().GetPlan(id)
	if err != nil || !ok {
		writeError(c, http.StatusInternalServerError, "reload plan failed", "")
		return
	}
	view := toPlanView(p)
	// 0.2 decision ④: the member jobs started BEFORE the switch existed are the ones the
	// operator cannot see coming, so turning the leader on reports how many will wake it.
	if turningOn {
		if n := s.livePlanJobs(id); n > 0 {
			view.Warnings = []string{leaderWakeWarning(s.jobs.Config().LeaderConfig(), n)}
		}
	}
	// gofer-3db4: a notify-on plan with nobody to tell is the one state whose promise
	// cannot be kept, so the write says it instead of failing silently at every dispatch.
	if p.NotifyOn() && p.SupervisorSessionID == "" {
		view.Warnings = append(view.Warnings, "notify is on but the plan has no supervisor session: its jobs notify nobody (bind one with --supervisor-session-id, or plan set <plan> --supervisor-session-id <sid>)")
	}
	c.JSON(http.StatusOK, view)
}

// validatePlanSupervisorSession answers "may this caller bind sid as the plan's
// supervisor" (gofer-ka6r). The session must exist and belong to the plan's
// project; beyond that the caller must OWN it — except for an admin (can_admin;
// the entry layer decides), who may bind any caller's session, which is the only
// way a person on the web can fix a binding the plan's own (agent) owner created.
// The error names BOTH callers and the way out: "unknown or not owned by the
// authenticated caller" left the operator guessing whether the session was
// missing, theirs, or somebody else's.
func validatePlanSupervisorSession(meta *jobstore.Store, sid, caller, projectKey string, admin bool) error {
	if caller == "" {
		return errors.New("supervisor_session_id requires an authenticated caller")
	}
	session, ok, err := meta.GetAgentSession(sid)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("supervisor session %s is not registered with this server", sid)
	}
	if !admin && session.CallerID != caller {
		owner := "no authenticated caller"
		if session.CallerID != "" {
			owner = "caller " + session.CallerID
		}
		return fmt.Errorf("supervisor session %s belongs to %s, this request is caller %s; a caller holding can_admin may bind it anyway, and an admin can hand the session over first (`gofer session owner %s %s`) so its own hooks beat again",
			sid, owner, caller, sid, caller)
	}
	if projectKey != "" && session.ProjectKey != projectKey {
		return errors.New("supervisor session project does not match plan project")
	}
	return nil
}

// livePlanJobs counts the plan's attached jobs that have NOT finished: those are the
// ones whose terminal state will later fire the leader rules, i.e. what the "turning the
// leader on" warning is about. A store error reads as 0 — the warning is advisory and
// must never fail the write it accompanies.
func (s *Server) livePlanJobs(planID string) int {
	raw, err := s.jobs.Meta().PlanJobStatusCounts(planID)
	if err != nil {
		return 0
	}
	n := 0
	for status, count := range raw {
		if !job.IsFinished(status) {
			n += count
		}
	}
	return n
}

type attachJobReq struct {
	JobID string `json:"job_id"`
}

// handleRunPlan is POST /v1/plans/{id}/run (PLAN-03): start the chain — queue every
// pending item whose dependencies are satisfied and that has an assignee, release a
// pause/block first, and return the plan as it stands. The response is the plan header
// (the same shape PATCH returns), so a caller sees the status/paused/blocked it just
// produced; the items and their jobs are on GET /v1/plans/{id}.
func (s *Server) handleRunPlan(c *rux.Context) {
	if !s.mayAdvancePlan(c, c.Param("id")) {
		return
	}
	p, err := s.jobs.RunPlan(c.Param("id"), callerFromCtx(c))
	if err != nil {
		writeError(c, planActionStatus(err), "run plan failed", err.Error())
		return
	}
	c.JSON(http.StatusOK, toPlanView(p))
}

// handlePausePlan is POST /v1/plans/{id}/pause (PLAN-03): hold the automatic chain
// advance. Items already running are NOT cancelled — the pause is about what starts
// next.
func (s *Server) handlePausePlan(c *rux.Context) {
	if !s.mayManagePlanOf(c, c.Param("id")) {
		return
	}
	req, ok := readPlanWatchBody(c)
	if !ok {
		return
	}
	if err := s.jobs.Meta().GuardPlanFingerprint(c.Param("id"), req.Expect); err != nil {
		if s.staleOr(c, err, "pause plan", "") {
			return
		}
		writeError(c, http.StatusInternalServerError, "pause plan failed", err.Error())
		return
	}
	p, err := s.jobs.WatchPlan(c.Param("id"), req.Reason, req.Until)
	if err != nil {
		writeError(c, planActionStatus(err), "pause plan failed", err.Error())
		return
	}
	c.JSON(http.StatusOK, toPlanView(p))
}

// handleResumePlan is POST /v1/plans/{id}/resume (PLAN-03): release a pause and a
// block, then advance the chain from wherever it stands.
func (s *Server) handleResumePlan(c *rux.Context) {
	if !s.mayAdvancePlan(c, c.Param("id")) {
		return
	}
	expect, ok := s.bindPlanExpect(c)
	if !ok {
		return
	}
	if err := s.jobs.Meta().GuardPlanFingerprint(c.Param("id"), expect); err != nil {
		if s.staleOr(c, err, "resume plan", "") {
			return
		}
		writeError(c, http.StatusInternalServerError, "resume plan failed", err.Error())
		return
	}
	p, err := s.jobs.ResumePlan(c.Param("id"), callerFromCtx(c))
	if err != nil {
		writeError(c, planActionStatus(err), "resume plan failed", err.Error())
		return
	}
	c.JSON(http.StatusOK, toPlanView(p))
}

// bindPlanExpect reads the optional `expect` of a plan action's body. An empty body (the CLI's
// plain call) is no condition. On a malformed body it writes the 400 and returns ok=false.
func (s *Server) bindPlanExpect(c *rux.Context) (string, bool) {
	if c.Req.ContentLength == 0 {
		return "", true
	}
	var body struct {
		Expect string `json:"expect,omitempty"`
	}
	if err := c.BindJSON(&body); err != nil {
		writeError(c, http.StatusBadRequest, "invalid request body", err.Error())
		return "", false
	}
	return body.Expect, true
}

// planActionStatus maps the plan actions' errors: an unknown plan is a 404, anything
// else the service refused is the caller's to fix (400).
func planActionStatus(err error) int {
	if errors.Is(err, job.ErrBadWatch) {
		return http.StatusBadRequest
	}
	if errors.Is(err, job.ErrInvalidRequest) {
		return http.StatusNotFound
	}
	return http.StatusInternalServerError
}

func (s *Server) handleAttachPlanJob(c *rux.Context) {
	id := c.Param("id")
	var body attachJobReq
	if err := c.BindJSON(&body); err != nil {
		writeError(c, http.StatusBadRequest, "invalid request body", err.Error())
		return
	}
	jobID := strings.TrimSpace(body.JobID)
	if jobID == "" {
		writeError(c, http.StatusBadRequest, "job_id required", "attach requires a job_id")
		return
	}
	if !s.requireResourceScope(c, "job", jobID) {
		return
	}
	planOwner := ""
	if p, ok, err := s.jobs.Meta().GetPlan(id); err != nil {
		writeError(c, http.StatusInternalServerError, "get plan failed", err.Error())
		return
	} else if !ok {
		writeError(c, http.StatusNotFound, "unknown plan", "no plan with id "+id)
		return
	} else {
		planOwner = p.Owner
	}
	if !s.mayManagePlan(c, planOwner) {
		s.denyPlanAction(c, authz.PermPlanManageOthers)
		return
	}
	// The attach goes through the Service, not the metadata store directly: the row is a
	// projection of the in-memory entry, so a bare UPDATE would be invisible to the
	// readers this process serves and would be overwritten by the job's next persist
	// (gofer-z414).
	ok, err := s.jobs.AttachJobToPlan(jobID, id)
	if err != nil {
		writeError(c, http.StatusInternalServerError, "attach job failed", err.Error())
		return
	}
	if !ok {
		writeError(c, http.StatusNotFound, "unknown job", "no job with id "+jobID)
		return
	}
	_ = s.jobs.Meta().TouchPlan(id)
	p, _, _ := s.jobs.Meta().GetPlan(id)
	c.JSON(http.StatusOK, toPlanView(p))
}

// addTodoReq is POST /v1/plans/{id}/todos. The PLAN-02 P2 dispatch fields may be set at
// creation too, but the item is created `pending`: creating an item is planning, and
// only `ready` (or an explicit dispatch) starts work.
//
// Status is decoded only to be REFUSED (design 2026-12-04-handoff-reliability §R1): the
// terminal `revision` state is written by reject-todo alone, and silently creating a
// pending item from a body that asked for something else would be worse than a 400.
type addTodoReq struct {
	Title  string `json:"title"`
	JobID  string `json:"job_id,omitempty"`
	Note   string `json:"note,omitempty"`
	Sort   int    `json:"sort,omitempty"`
	Status string `json:"status,omitempty"`
	jobstore.TodoPatch
}

func (s *Server) handleAddPlanTodo(c *rux.Context) {
	id := c.Param("id")
	var body addTodoReq
	if err := c.BindJSON(&body); err != nil {
		writeError(c, http.StatusBadRequest, "invalid request body", err.Error())
		return
	}
	if strings.TrimSpace(body.Title) == "" {
		writeError(c, http.StatusBadRequest, "title required", "a todo requires a title")
		return
	}
	if refuseRevisionStatus(c, strings.TrimSpace(body.Status)) {
		return
	}
	if body.ProjectKey != nil && *body.ProjectKey != "" && !s.requireProjectScope(c, *body.ProjectKey) {
		return
	}
	if body.JobID != "" && !s.requireResourceScope(c, "job", body.JobID) {
		return
	}
	if p, ok, err := s.jobs.Meta().GetPlan(id); err != nil {
		writeError(c, http.StatusInternalServerError, "get plan failed", err.Error())
		return
	} else if !ok {
		writeError(c, http.StatusNotFound, "unknown plan", "no plan with id "+id)
		return
	} else if !s.mayManagePlan(c, p.Owner) {
		s.denyPlanAction(c, authz.PermPlanManageOthers)
		return
	}
	now := time.Now()
	t := jobstore.PlanTodo{
		TodoID: util.ShortID("todo-", now),
		PlanID: id,
		JobID:  strings.TrimSpace(body.JobID),
		Title:  body.Title,
		Status: jobstore.TodoPending,
		Note:   body.Note,
		Sort:   body.Sort,
		// PLAN-03: a new item joins the chain by default (the body may still say
		// auto=false through the patch below).
		Auto: true,
		// The item's ceiling owner is whoever created it: a later dispatch by somebody
		// else carries it as an extra owner, so an item authored by a restricted caller
		// stays bounded (design 2026-10-18, 上限所有者).
		AuthorCaller: callerFromCtx(c),
		CreatedAt:    now.Unix(),
		UpdatedAt:    now.Unix(),
	}
	if err := job.CheckBudget(body.Budget); err != nil {
		writeError(c, http.StatusBadRequest, "invalid budget", err.Error())
		return
	}
	s.canonicalTodoRunner(&body.TodoPatch)
	t.ApplyTodoPatch(body.TodoPatch)
	if err := s.jobs.Meta().InsertTodo(t); err != nil {
		if jobstore.IsTodoContinueError(err) {
			writeError(c, http.StatusBadRequest, "invalid continue_from", err.Error())
			return
		}
		writeError(c, http.StatusInternalServerError, "add todo failed", err.Error())
		return
	}
	_ = s.jobs.Meta().TouchPlan(id)
	// Answer with the stored row: the store adds the implied `after` of continue_from.
	if stored, ok, err := s.jobs.Meta().GetTodo(t.TodoID); err == nil && ok {
		t = stored
	}
	c.JSON(http.StatusOK, toTodoView(t))
}

// updateTodoReq moves a todo along its lifecycle and/or updates its note.
// status (pending|ready|doing|done|skipped) wins over the legacy done flag; done is a
// *bool so an old client's {"done":...} body keeps working while a status-only
// or note-only body doesn't accidentally reset done=false. append_note appends
// a line to the current note (atomically, newline-separated) and is mutually
// exclusive with note (overwrite).
//
// The PLAN-02 P2 dispatch fields (assignee/project/template/vars/verify/review/runner/
// cwd/timeout_sec) travel in the same body — one update describes the item AND the
// request it dispatches with.
type updateTodoReq struct {
	Done       *bool   `json:"done,omitempty"`
	Status     string  `json:"status,omitempty"`
	Note       *string `json:"note,omitempty"`
	AppendNote string  `json:"append_note,omitempty"`
	// Expect is the fingerprint the caller's card had (see jobstore.TodoFingerprint); a todo
	// that has changed since is refused with 409 stale_card and nothing is written. Empty =
	// no condition.
	Expect string `json:"expect,omitempty"`
	jobstore.TodoPatch
}

func (s *Server) handleUpdateTodo(c *rux.Context) {
	tid := c.Param("todo_id")
	var body updateTodoReq
	if err := c.BindJSON(&body); err != nil {
		writeError(c, http.StatusBadRequest, "invalid request body", err.Error())
		return
	}
	if body.ProjectKey != nil && *body.ProjectKey != "" && !s.requireProjectScope(c, *body.ProjectKey) {
		return
	}
	status := strings.TrimSpace(body.Status)
	if status == "" && body.Done != nil {
		// Legacy二态 body: map onto the lifecycle.
		status = jobstore.TodoPending
		if *body.Done {
			status = jobstore.TodoDone
		}
	}
	if status != "" && !jobstore.ValidTodoStatus(status) {
		writeError(c, http.StatusBadRequest, "invalid status",
			"status must be one of pending|ready|doing|done|skipped")
		return
	}
	if refuseRevisionStatus(c, status) {
		return
	}
	// SEC-01: a job credential may move a checklist item only under its own narrow
	// rule (a leader job, its own plan, ready|skipped). Checked BEFORE any write, so a
	// refused call leaves the item exactly as it was.
	if status != "" && !s.jobMaySetTodo(c, tid, status) {
		return
	}
	// The route's plan.manage.others rule (InHandler(plan.manage.others, deny)): the item's
	// resource owner is the owner of the PLAN it lives in. Checked before any write too.
	owner, known, err := s.todoPlanOwner(tid)
	if err != nil {
		writeError(c, http.StatusInternalServerError, "get todo failed", err.Error())
		return
	}
	if known && !s.mayManagePlan(c, owner) {
		s.denyPlanAction(c, authz.PermPlanManageOthers)
		return
	}
	// A move to `ready` or an assignee may DISPATCH the item, and a dispatch starts a job:
	// job.submit (design §1 「todo PATCH（改为 ready 或改 assignee 即派发）」). Asked before the
	// write as well, so a refused update changes nothing.
	if (status == jobstore.TodoReady || body.Assignee != nil) && !s.can(c, authz.PermJobSubmit) {
		s.denyPlanAction(c, authz.PermJobSubmit)
		return
	}
	if body.Note != nil && body.AppendNote != "" {
		writeError(c, http.StatusBadRequest, "conflicting note fields",
			"note (overwrite) and append_note are mutually exclusive")
		return
	}
	if status == "" && body.Note == nil && body.AppendNote == "" && body.TodoPatch.Empty() {
		writeError(c, http.StatusBadRequest, "empty update",
			"provide status, done, note, append_note or a dispatch field")
		return
	}
	if err := job.CheckBudget(body.Budget); err != nil {
		writeError(c, http.StatusBadRequest, "invalid budget", err.Error())
		return
	}
	if body.Expect != "" {
		if cur, found, err := s.jobs.Meta().GetTodo(tid); err == nil && found && jobstore.TodoFingerprint(cur) != body.Expect {
			s.writeStaleTodo(c, cur)
			return
		}
	}
	s.canonicalTodoRunner(&body.TodoPatch)
	if !body.TodoPatch.Empty() {
		ok, err := s.jobs.Meta().UpdateTodoPatch(tid, body.TodoPatch)
		if err != nil {
			if jobstore.IsTodoContinueError(err) {
				writeError(c, http.StatusBadRequest, "invalid continue_from", err.Error())
				return
			}
			writeError(c, http.StatusInternalServerError, "update todo failed", err.Error())
			return
		}
		if !ok {
			writeError(c, http.StatusNotFound, "unknown todo", "no todo with id "+tid)
			return
		}
	}
	if status != "" || body.Note != nil {
		ok, err := s.jobs.Meta().UpdateTodoStatusIf(tid, status, body.Note, body.Expect)
		if errors.Is(err, jobstore.ErrTodoStale) {
			cur, _, _ := s.jobs.Meta().GetTodo(tid)
			s.writeStaleTodo(c, cur)
			return
		}
		if err != nil {
			writeError(c, http.StatusInternalServerError, "update todo failed", err.Error())
			return
		}
		if !ok {
			writeError(c, http.StatusNotFound, "unknown todo", "no todo with id "+tid)
			return
		}
	}
	if body.AppendNote != "" {
		ok, err := s.jobs.Meta().AppendTodoNote(tid, body.AppendNote)
		if err != nil {
			writeError(c, http.StatusInternalServerError, "append todo note failed", err.Error())
			return
		}
		if !ok {
			writeError(c, http.StatusNotFound, "unknown todo", "no todo with id "+tid)
			return
		}
	}
	// PLAN-02 P2: the two conditions may arrive in either order, so a write that moved
	// the item to `ready` OR set its assignee is a dispatch trigger (the dispatcher
	// itself re-checks both, and stays silent when the item is not ready yet).
	// PLAN-03: a status write ALSO releases a block and advances the plan's chain (a
	// human marking an item done/skipped moves the plan exactly like a finished job).
	// Re-read after the write: the response must show what the dispatch did to the item.
	if status == jobstore.TodoReady || body.Assignee != nil {
		s.dispatchTodoNow(c, tid)
	}
	if status != "" {
		s.jobs.PlanTodoChanged(tid, status, callerFromCtx(c))
	}
	t, _, err := s.jobs.Meta().GetTodo(tid)
	if err != nil {
		writeError(c, http.StatusInternalServerError, "get todo failed", err.Error())
		return
	}
	c.JSON(http.StatusOK, toTodoView(t))
}

// handleGetTodo serves GET /v1/todos/{todo_id}: one checklist item by id alone, in the
// same shape the plan's todo list uses. A reader that holds only a todo id (the web
// @todo-… reference) needs it to find the plan it belongs to; the project ceiling is
// enforced from the declaration (Resource("todo")), so an item of a foreign project
// answers the same 404 as a missing one.
func (s *Server) handleGetTodo(c *rux.Context) {
	tid := c.Param("todo_id")
	t, ok, err := s.jobs.Meta().GetTodo(tid)
	if err != nil {
		writeError(c, http.StatusInternalServerError, "get todo failed", err.Error())
		return
	}
	if !ok {
		writeError(c, http.StatusNotFound, "unknown todo", "no todo with id "+tid)
		return
	}
	c.JSON(http.StatusOK, toTodoView(t))
}

// writeStaleTodo answers 409 stale_card with the todo as it is now.
func (s *Server) writeStaleTodo(c *rux.Context, cur jobstore.PlanTodo) {
	s.writeErrorKey(c, http.StatusConflict, "update todo failed", "stale_card",
		"fingerprint", jobstore.TodoFingerprint(cur), "step", cur.JobID, "status", cur.Status)
}

// dispatchTodoNow runs the PLAN-02 dispatcher for a just-written todo and never fails
// the write: the caller's update IS stored, and a refused dispatch is reported on the
// item itself (dispatch_error) plus the event stream — that is what the design asks
// for, and a 500 here would tell a client its update failed when it did not.
func (s *Server) dispatchTodoNow(c *rux.Context, todoID string) {
	if _, err := s.jobs.MaybeDispatchTodo(todoID, callerFromCtx(c)); err != nil {
		slog.Warn("todo dispatch", "todo_id", todoID, "err", err)
	}
}

// todoDispatchView is the dispatch response (POST /v1/todos/{id}/dispatch): the item
// as it stands now, the job the call started (absent when none was) and the reason.
type todoDispatchView struct {
	Todo       todoView       `json:"todo"`
	Job        *job.JobResult `json:"job,omitempty"`
	Dispatched bool           `json:"dispatched"`
	Reason     string         `json:"reason,omitempty"`
}

// handleDispatchTodo is the EXPLICIT dispatch (PLAN-02 P2): `plan dispatch <todo>` and
// gofer_dispatch_todo. It ignores the item's status — re-running a done item or kicking
// a pending one is exactly what a human reaches for — but still needs an assignee and no
// live job, and it answers with what happened instead of failing the request.
func (s *Server) handleDispatchTodo(c *rux.Context) {
	tid := c.Param("todo_id")
	if !s.mayDispatchTodo(c, tid) {
		return
	}
	d, err := s.jobs.DispatchTodo(tid, callerFromCtx(c))
	if err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, job.ErrInvalidRequest) {
			// Unknown todo, or no assignee to run: both are the caller's to fix.
			status = http.StatusBadRequest
			if _, ok, gerr := s.jobs.Meta().GetTodo(tid); gerr == nil && !ok {
				status = http.StatusNotFound
			}
		}
		if errors.Is(err, job.ErrContinuationWorktreeGone) {
			status = http.StatusConflict
		}
		writeError(c, status, "dispatch todo failed", err.Error())
		return
	}
	out := todoDispatchView{Todo: toTodoView(d.Todo), Job: d.Job, Dispatched: d.Job != nil}
	if d.Job == nil {
		out.Reason = d.Reason
	}
	c.JSON(http.StatusOK, out)
}

// canonicalTodoRunner stores a todo's runner under its canonical spelling (G043):
// a todo created with `runner: server` and one with `runner: local` are the same
// runner and must read back the same. Dispatch normalizes again at Submit, so this
// only makes the stored/displayed value consistent.
func (s *Server) canonicalTodoRunner(p *jobstore.TodoPatch) {
	if p.Runner == nil {
		return
	}
	v := s.resolveRunnerName(*p.Runner)
	p.Runner = &v
}
