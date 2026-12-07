package httpapi

import (
	"bytes"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/gookit/rux/v2"

	"github.com/inhere/gofer/internal/authz"
	"github.com/inhere/gofer/internal/delivery"
	"github.com/inhere/gofer/internal/job"
	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/util"
)

// createScheduleReq is the POST /v1/schedules body. enabled/catch_up default to
// true when omitted; the persisted shape remains the jobstore 1/0 integer form.
type createScheduleReq struct {
	Name     string         `json:"name"`
	Type     string         `json:"type"`
	Cron     string         `json:"cron"`
	DelaySec int64          `json:"delay_sec,omitempty"`
	RunAt    int64          `json:"run_at,omitempty"`
	Request  job.JobRequest `json:"request"`
	Enabled  *bool          `json:"enabled,omitempty"`
	CatchUp  *bool          `json:"catch_up,omitempty"`
	// Webhook enables the schedule's own external trigger endpoint (AUTO-02b): the
	// server mints a trigger_token, and POST /v1/schedules/{id}/trigger runs the
	// schedule for anyone presenting it.
	Webhook bool `json:"webhook,omitempty"`
	// Params declares the schedule's parameters (design 2026-10-22 §D1). Their defaults
	// are overlaid on the stored request env at every run; a run-now may override them.
	Params []job.ScheduleParam `json:"params,omitempty"`
	// Run health (design 2026-11-12 §1). Omitted = the new-schedule defaults: overlap
	// "skip", max_failures 3, max_runs 0 (unlimited). A `once` schedule ignores them.
	Overlap     string `json:"overlap,omitempty"`
	MaxRuns     *int   `json:"max_runs,omitempty"`
	MaxFailures *int   `json:"max_failures,omitempty"`
	// MissingReceiptAlert: this many consecutive runs without any gofer_submit_result raise
	// the 「巡检没有回执」 card (design 2026-12-04 R3). Omitted = 3; 0 = off.
	MissingReceiptAlert *int `json:"missing_receipt_alert,omitempty"`
	// Precheck is the command the server runs before each due tick (design 2026-11-12 §2);
	// setting one needs the schedule.precheck permission and a runner on this server.
	Precheck *job.SchedulePrecheck `json:"precheck,omitempty"`
	// Context is "on" (default for a new schedule) or "off": whether each run is told its
	// run number and how the previous run ended (design 2026-11-12 §3).
	Context string `json:"context,omitempty"`
	// Target is where a due run goes: omitted = submit request as a job; "seat:<seat id>" =
	// deliver request.prompt to the session sitting in that seat (the schedule only needs the
	// text: request carries the prompt, and project_key defaults to the seat's project).
	Target string `json:"target,omitempty"`
}

// Defaults of a newly created schedule's run health; schedules that existed before the
// feature keep overlap=allow and no failure pause (the migration writes those).
const (
	defaultScheduleOverlap     = jobstore.ScheduleOverlapSkip
	defaultScheduleMaxFailures = 3
)

// scheduleView is the JSON projection of one schedule. TriggerToken is masked for a caller that
// neither owns the schedule nor is a root administrator (gofer-hxld, restated on the authz root
// set by plan T1.5g/i); see scheduleToViewFor and mayReadScheduleSecret.
type scheduleView struct {
	ID         string         `json:"id"`
	Name       string         `json:"name"`
	Type       string         `json:"type"`
	Cron       string         `json:"cron"`
	Enabled    int            `json:"enabled"`
	CatchUp    int            `json:"catch_up"`
	NextRunAt  int64          `json:"next_run_at"`
	LastRunAt  int64          `json:"last_run_at"`
	LastJobID  string         `json:"last_job_id"`
	ProjectKey string         `json:"project_key"`
	Request    job.JobRequest `json:"request"`
	// TriggerToken is the schedule's webhook secret (AUTO-02b); empty = the trigger
	// endpoint is not enabled for it. It is shown to authenticated callers only (every
	// /v1 schedule read is authenticated).
	TriggerToken string `json:"trigger_token,omitempty"`
	// Params is the schedule's parameter declaration list (design 2026-10-22 §D1);
	// omitted when it declares none.
	Params []job.ScheduleParam `json:"params,omitempty"`
	// Run health (design 2026-11-12 §1). RunCount / ConsecutiveFailures count
	// timer-started runs only; PausedReason says why a disabled schedule stopped
	// ("failures" | "max_runs"; empty = stopped by hand or never paused).
	Overlap             string `json:"overlap"`
	MaxRuns             int    `json:"max_runs"`
	RunCount            int    `json:"run_count"`
	MaxFailures         int    `json:"max_failures"`
	ConsecutiveFailures int    `json:"consecutive_failures"`
	PausedReason        string `json:"paused_reason,omitempty"`
	// MissingReceiptAlert is the missing-receipt threshold (0 = off); MissingReceipts the
	// current streak of runs that reported nothing; ReceiptAlertAt when the card was last
	// raised (0 = none open).
	MissingReceiptAlert int   `json:"missing_receipt_alert"`
	MissingReceipts     int   `json:"missing_receipts"`
	ReceiptAlertAt      int64 `json:"receipt_alert_at,omitempty"`
	// Precheck is the schedule's pre-run check, omitted when it has none.
	Precheck *job.SchedulePrecheck `json:"precheck,omitempty"`
	// Context is "on" or "off" (see createScheduleReq).
	Context string `json:"context"`
	// Target is "" (a job schedule) or "seat:<seat id>"; LastResult is how the last delivery
	// to a seat ended: delivered / restarted:<job id> / offline / failed:<reason>.
	Target     string `json:"target,omitempty"`
	LastResult string `json:"last_result,omitempty"`
	// DeliveryState is the shared delivery vocabulary (internal/delivery) of a seat schedule's
	// last delivery: queued / sent / failed. Empty on a job schedule and on a seat schedule
	// that has not been delivered yet.
	DeliveryState string `json:"delivery_state,omitempty"`
}

func (s *Server) handleCreateSchedule(c *rux.Context) {
	// The route is InHandler (the pre-run check's permission depends on the body), so the
	// plain job.submit requirement the gate used to enforce is asked here, first.
	if !s.can(c, authz.PermJobSubmit) {
		s.denyScheduleAction(c, authz.PermJobSubmit)
		return
	}
	var req createScheduleReq
	if err := c.BindJSON(&req); err != nil {
		writeError(c, http.StatusBadRequest, "invalid request body", err.Error())
		return
	}
	if req.Name == "" {
		writeError(c, http.StatusBadRequest, "invalid schedule", "name is required")
		return
	}
	seatTarget, ok := s.seatScheduleTarget(c, req.Target, &req.Request)
	if !ok {
		return
	}
	if seatTarget && (req.Precheck.IsSet() || len(req.Params) > 0) {
		writeError(c, http.StatusBadRequest, "invalid schedule", "a seat schedule only delivers its text: precheck and params are not supported")
		return
	}
	if !s.requireProjectScope(c, req.Request.ProjectKey) {
		return
	}

	now := s.jobs.Now()
	scheduleType := strings.TrimSpace(req.Type)
	if scheduleType == "" {
		scheduleType = "cron"
	}
	cronExpr := strings.TrimSpace(req.Cron)
	next, err := nextScheduleRun(scheduleType, cronExpr, req.DelaySec, req.RunAt, now)
	if err != nil {
		writeError(c, http.StatusBadRequest, "invalid schedule", err.Error())
		return
	}

	req.Request.CallerID = callerFromCtx(c)
	// The stored request also carries the CEILING OWNER, so every replay of it (the cron
	// sweep, a webhook trigger, a run-now) is bounded by the creator without re-deriving
	// anything from the schedule row.
	req.Request.OriginCaller = callerFromCtx(c)
	// G043: the stored request carries the canonical runner spelling, so a
	// schedule created with `server` and one with `local` read back the same.
	req.Request.Runner = s.resolveRunnerName(req.Request.Runner)
	if !seatTarget {
		if err := s.validateScheduleRequest(req.Request); err != nil {
			writeError(c, scheduleStatus(err), "invalid schedule request", err.Error())
			return
		}
	}
	// Design 2026-10-22 §D1: the declarations themselves are validated at the boundary
	// (name shape, uniqueness, defaults fitting their type) and stored as opaque JSON.
	paramsJSON, err := job.EncodeScheduleParams(req.Params)
	if err != nil {
		writeError(c, http.StatusBadRequest, "invalid schedule params", err.Error())
		return
	}

	raw, err := json.Marshal(req.Request)
	if err != nil {
		writeError(c, http.StatusBadRequest, "marshal schedule request failed", err.Error())
		return
	}

	overlap, maxRuns, maxFailures, err := scheduleHealthInput(req.Overlap, req.MaxRuns, req.MaxFailures)
	if err != nil {
		writeError(c, http.StatusBadRequest, "invalid schedule", err.Error())
		return
	}
	contextMode, err := scheduleContextInput(req.Context)
	if err != nil {
		writeError(c, http.StatusBadRequest, "invalid schedule", err.Error())
		return
	}
	receiptAlert, err := scheduleReceiptAlertInput(req.MissingReceiptAlert)
	if err != nil {
		writeError(c, http.StatusBadRequest, "invalid schedule", err.Error())
		return
	}
	precheckJSON := ""
	if req.Precheck.IsSet() {
		if !s.acceptSchedulePrecheck(c, req.Precheck, req.Request.Runner) {
			return
		}
		if precheckJSON, err = job.EncodeSchedulePrecheck(req.Precheck); err != nil {
			writeError(c, http.StatusBadRequest, "invalid schedule precheck", err.Error())
			return
		}
	}
	enabled, catchUp := 1, 1
	if req.Enabled != nil && !*req.Enabled {
		enabled = 0
	}
	if req.CatchUp != nil && !*req.CatchUp {
		catchUp = 0
	}
	ts := now.Unix()
	rec := jobstore.ScheduleRecord{
		ID:                  newScheduleID(now),
		Name:                req.Name,
		ScheduleType:        scheduleType,
		CronExpr:            cronExpr,
		RequestJSON:         string(raw),
		Enabled:             enabled,
		NextRunAt:           next,
		CatchUp:             catchUp,
		ProjectKey:          req.Request.ProjectKey,
		ParamsJSON:          paramsJSON,
		Overlap:             overlap,
		MaxRuns:             maxRuns,
		MaxFailures:         maxFailures,
		PrecheckJSON:        precheckJSON,
		MissingReceiptAlert: receiptAlert,
		Context:             contextMode,
		Target:              strings.TrimSpace(req.Target),
		// The creator is the schedule's ceiling owner: the sweeper and the webhook submit
		// with it, so a timer made by a restricted caller stays bounded after the creating
		// request is gone (design 2026-10-18, 上限所有者).
		CreatorCaller: callerFromCtx(c),
		CreatedAt:     ts,
		UpdatedAt:     ts,
	}
	if req.Webhook {
		// AUTO-02b: the token is minted here and returned ONCE in the create response
		// (and on every authenticated read of the schedule, since the endpoint is for a
		// trusted operator's own automation).
		token, err := newTriggerToken()
		if err != nil {
			writeError(c, http.StatusInternalServerError, "generate trigger token failed", err.Error())
			return
		}
		rec.TriggerToken = token
	}
	if err := s.jobs.Meta().InsertSchedule(rec); err != nil {
		writeError(c, scheduleStatus(err), "create schedule failed", err.Error())
		return
	}
	c.JSON(http.StatusOK, scheduleToView(rec))
}

// handleListSchedules serves GET /v1/schedules. The trigger_token is masked for a caller that is
// neither the schedule's owner nor a root administrator (gofer-hxld).
func (s *Server) handleListSchedules(c *rux.Context) {
	list, err := s.jobs.Meta().ListSchedules(c.Query("project"), false)
	if err != nil {
		writeError(c, scheduleStatus(err), "list schedules failed", err.Error())
		return
	}
	list = scopeRows(s, c, list, func(r jobstore.ScheduleRecord) string { return r.ProjectKey })
	views := make([]scheduleView, 0, len(list))
	for _, rec := range list {
		views = append(views, s.scheduleToViewFor(c, rec))
	}
	c.JSON(http.StatusOK, map[string]any{"schedules": views})
}

// handleGetSchedule serves GET /v1/schedules/{id} (gofer-hxld: same masking).
func (s *Server) handleGetSchedule(c *rux.Context) {
	rec, ok, err := s.jobs.Meta().GetSchedule(c.Param("id"))
	if err != nil {
		writeError(c, scheduleStatus(err), "get schedule failed", err.Error())
		return
	}
	if !ok {
		writeError(c, http.StatusNotFound, "unknown schedule", "no schedule with id "+c.Param("id"))
		return
	}
	c.JSON(http.StatusOK, s.scheduleToViewFor(c, rec))
}

// scheduleOwner is the caller that created a schedule: the caller id the create handler
// stamped onto the stored request (handleCreateSchedule). jobstore keeps the request as
// an opaque JSON string, so the owner is read back out of it here; a schedule whose
// stored request cannot be decoded has no owner and is therefore nobody's (only a root
// administrator sees its secret).
func scheduleOwner(rec jobstore.ScheduleRecord) string {
	var req job.JobRequest
	if err := json.Unmarshal([]byte(rec.RequestJSON), &req); err != nil {
		return ""
	}
	return req.CallerID
}

// scheduleToViewFor projects a schedule for THIS caller: the owner and a root administrator see
// the real trigger_token, everyone else sees only its first four characters. Masking rather than
// hiding says "a webhook secret is configured here" — which is the truth a caller needs to ask
// its owner for one — while giving away nothing usable. The rule itself is mayReadScheduleSecret
// (authz_schedule_rules.go).
func (s *Server) scheduleToViewFor(c *rux.Context, rec jobstore.ScheduleRecord) scheduleView {
	v := scheduleToView(rec)
	if !s.mayReadScheduleSecret(c, scheduleOwner(rec)) {
		v.TriggerToken = maskSecret(v.TriggerToken)
	}
	return v
}

// maskSecret keeps the first four characters of a secret and stars out the rest (the
// whole value when it is short). The length is preserved so a reader can tell a 32-char
// token from a 6-char one; no part beyond the prefix is recoverable.
func maskSecret(secret string) string {
	if secret == "" {
		return ""
	}
	keep := 4
	if len(secret) <= keep {
		keep = 0
	}
	return secret[:keep] + strings.Repeat("*", len(secret)-keep)
}

func (s *Server) handleDeleteSchedule(c *rux.Context) {
	id := c.Param("id")
	rec, ok, err := s.jobs.Meta().GetSchedule(id)
	if err != nil {
		writeError(c, scheduleStatus(err), "get schedule failed", err.Error())
		return
	}
	if !ok {
		writeError(c, http.StatusNotFound, "unknown schedule", "no schedule with id "+id)
		return
	}
	if !s.mayManageSchedule(c, scheduleOwner(rec)) {
		return
	}
	if err := s.jobs.Meta().DeleteSchedule(id); err != nil {
		writeError(c, scheduleStatus(err), "delete schedule failed", err.Error())
		return
	}
	c.JSON(http.StatusOK, map[string]any{"status": "ok"})
}

func (s *Server) handleEnableSchedule(c *rux.Context) {
	s.setScheduleEnabled(c, 1)
}

func (s *Server) handleDisableSchedule(c *rux.Context) {
	s.setScheduleEnabled(c, 0)
}

// setScheduleEnabled serves both .../enable and .../disable. The manage rule decides whether the
// caller may touch this schedule at all; enabling additionally asks job.submit, because the
// switch turns the cron loop loose on it (design §1's job.submit row lists enable) — there is no
// permission checkpoint after this request. Both are checked before the write, so a refused
// request changes nothing.
func (s *Server) setScheduleEnabled(c *rux.Context, enabled int) {
	id := c.Param("id")
	rec, ok, err := s.jobs.Meta().GetSchedule(id)
	if err != nil {
		writeError(c, scheduleStatus(err), "get schedule failed", err.Error())
		return
	}
	if !ok {
		writeError(c, http.StatusNotFound, "unknown schedule", "no schedule with id "+id)
		return
	}
	if !s.mayManageSchedule(c, scheduleOwner(rec)) {
		return
	}
	if enabled == 1 && !s.can(c, authz.PermJobSubmit) {
		s.denyScheduleAction(c, authz.PermJobSubmit)
		return
	}
	// The 「等我」 card of a schedule gofer paused by itself carries a fingerprint; a schedule
	// that moved on since (enabled by hand, re-paused with another reason) is refused instead
	// of being switched to a state the person did not see. The check rides the write's lock.
	expect := s.scheduleExpect(c)
	if err := s.jobs.Meta().SetScheduleEnabledIf(id, enabled, expect); err != nil {
		if s.staleOr(c, err, "set schedule enabled", jobstore.ScheduleFingerprint(rec)) {
			return
		}
		writeError(c, scheduleStatus(err), "set schedule enabled failed", err.Error())
		return
	}
	rec, ok, err = s.jobs.Meta().GetSchedule(id)
	if err != nil {
		writeError(c, scheduleStatus(err), "get schedule failed", err.Error())
		return
	}
	if !ok {
		writeError(c, http.StatusNotFound, "unknown schedule", "no schedule with id "+id)
		return
	}
	c.JSON(http.StatusOK, s.scheduleToViewFor(c, rec))
}

// scheduleExpect reads the optional `expect` of an enable / disable request: a JSON body
// {"expect": "…"} or the same value as a query parameter (?expect=…), because the CLI's
// plain call sends neither. Empty = no condition. A body this endpoint cannot read adds no
// condition rather than failing a call whose contract has always been body-less.
func (s *Server) scheduleExpect(c *rux.Context) string {
	if v := strings.TrimSpace(c.Query("expect")); v != "" {
		return v
	}
	if c.Req.ContentLength == 0 {
		return ""
	}
	var body struct {
		Expect string `json:"expect"`
	}
	if err := c.BindJSON(&body); err != nil {
		return ""
	}
	return strings.TrimSpace(body.Expect)
}

// handleRunSchedule serves POST /v1/schedules/{id}/run-now: a schedule's stored request
// is run ON DEMAND by the caller asking for it. The run carries the CURRENT caller's
// identity (gofer-hxld) rather than the identity that created the schedule: the job row
// then names who actually asked for the run, and that caller's own quotas / auditing
// apply to it. The stored request keeps its creator's caller id — that is what the cron
// loop and the webhook use when nobody asked.
//
// Someone else's schedule needs `schedule.manage.others`, and the entry needs `job.submit`
// whether the schedule is the caller's own or not (plan T1.5e: mayStartScheduleJobs) —
// both before the submit, so a refused request starts nothing.
func (s *Server) handleRunSchedule(c *rux.Context) {
	id := c.Param("id")
	rec, ok, err := s.jobs.Meta().GetSchedule(id)
	if err != nil {
		writeError(c, scheduleStatus(err), "get schedule failed", err.Error())
		return
	}
	if !ok {
		writeError(c, http.StatusNotFound, "unknown schedule", "no schedule with id "+id)
		return
	}
	if !s.mayStartScheduleJobs(c, scheduleOwner(rec)) {
		return
	}
	params, err := job.DecodeScheduleParams(rec.ParamsJSON)
	if err != nil {
		writeError(c, http.StatusBadRequest, "invalid schedule params", err.Error())
		return
	}
	overrides, err := readScheduleRunParams(c)
	if err != nil {
		writeError(c, http.StatusBadRequest, "invalid run-now body", err.Error())
		return
	}
	var req job.JobRequest
	if err := json.Unmarshal([]byte(rec.RequestJSON), &req); err != nil {
		writeError(c, http.StatusBadRequest, "invalid schedule request", err.Error())
		return
	}
	// Design 2026-10-22 §D2: stored env < declared defaults < this run's values. An
	// override naming an undeclared param is refused here, so run-now cannot inject
	// arbitrary env variables into the stored request.
	if err := job.ApplyScheduleParams(&req, params, overrides); err != nil {
		writeError(c, http.StatusBadRequest, "invalid schedule params", err.Error())
		return
	}
	req.Channel = "cron"
	req.CallerID = callerFromCtx(c)
	// A run started by a person is bounded by THAT person (they asked for it), and the
	// schedule's own creator rides along as an extra owner: whoever pressed the button
	// must not lend their wider ceiling to a timer they do not own.
	req.OriginCaller = callerFromCtx(c)
	if rec.CreatorCaller != "" && rec.CreatorCaller != req.OriginCaller {
		req.ExtraCeilingOwners = []string{rec.CreatorCaller}
	}
	// gofer-3db4: a run-now fires the stored request on a timer's behalf — an
	// end-notification whose target has gone is dropped (with an event) instead of
	// refusing the run the person just asked for.
	req.NotifyDegradable = true
	run, err := s.jobs.ScheduleDispatcher().Dispatch(nil, rec, jobstore.ScheduleTriggerRunNow, req)
	if err != nil {
		writeError(c, scheduleStatus(err), "run schedule failed", err.Error())
		return
	}
	if run.Skipped {
		writeScheduleSkipped(c, run)
		return
	}
	if s.writeSeatScheduleRun(c, rec) {
		return
	}
	res := run.Result
	// §D3: the overrides a person chose are part of the schedule's own history — this is
	// what answers "who ran it for real, and with which settings" afterwards.
	detail := map[string]any{"schedule_id": rec.ID, "job_id": res.ID}
	if len(overrides) > 0 {
		detail["params"] = overrides
	}
	s.jobs.RecordScopedEvent(job.ScheduleEventScope(rec.ID), job.EventScheduleRunNow, rec.ProjectKey, detail)
	c.JSON(http.StatusOK, res)
}

// readScheduleRunParams reads the OPTIONAL run-now body (design 2026-10-22 §D3):
// {"params": {"CLEAN_APPLY": "1"}}. No body at all means "run with the defaults",
// which is what every pre-params caller sends.
func readScheduleRunParams(c *rux.Context) (map[string]string, error) {
	raw, _ := io.ReadAll(c.Req.Body)
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, nil
	}
	var body struct {
		Params map[string]string `json:"params"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return nil, fmt.Errorf(`body must be {"params":{"NAME":"value"}}: %w`, err)
	}
	return body.Params, nil
}

// newTriggerToken mints a schedule's webhook secret (AUTO-02b): 24 random bytes in
// base64url (32 chars, no padding) — long enough that guessing is hopeless and safe to
// put in a URL or a header. A crypto/rand failure is reported, never silently replaced
// by something predictable.
func newTriggerToken() (string, error) {
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

// handleRotateScheduleToken is POST /v1/schedules/{id}/rotate-token (AUTO-02b,
// authenticated): it mints a fresh secret, which also ENABLES the webhook for a schedule
// created without --webhook. The old token stops working immediately.
func (s *Server) handleRotateScheduleToken(c *rux.Context) {
	id := c.Param("id")
	rec, ok, err := s.jobs.Meta().GetSchedule(id)
	if err != nil {
		writeError(c, scheduleStatus(err), "get schedule failed", err.Error())
		return
	}
	if !ok {
		writeError(c, http.StatusNotFound, "unknown schedule", "no schedule with id "+id)
		return
	}
	if !s.mayManageSchedule(c, scheduleOwner(rec)) {
		return
	}
	token, err := newTriggerToken()
	if err != nil {
		writeError(c, http.StatusInternalServerError, "generate trigger token failed", err.Error())
		return
	}
	if err := s.jobs.Meta().SetScheduleTriggerToken(id, token); err != nil {
		writeError(c, scheduleStatus(err), "rotate trigger token failed", err.Error())
		return
	}
	rec, _, err = s.jobs.Meta().GetSchedule(id)
	if err != nil {
		writeError(c, scheduleStatus(err), "get schedule failed", err.Error())
		return
	}
	// The fresh secret travels under the same masking rule as a read: a caller that does
	// not own the schedule must not walk away with it just because it rotated it.
	c.JSON(http.StatusOK, s.scheduleToViewFor(c, rec))
}

// handleScheduleTrigger is POST /v1/schedules/{id}/trigger (AUTO-02b): the EXTERNAL
// webhook entry. It is registered OUTSIDE the /v1 auth group on purpose — the caller is
// some other system's automation, which has no gofer bearer — so the schedule's own
// trigger_token is the whole credential, compared in constant time.
//
// The run is exactly the run-now semantics (submit the stored request, channel
// "webhook"), plus an event ON THE NEW JOB saying a webhook caused it. Failures are
// distinguished: an unknown schedule is 404, a missing/wrong token (or a schedule whose
// webhook is off) is 401, and a repeat within triggerRateWindow is 429 — a webhook that
// fires in a storm must not queue a hundred identical jobs.
func (s *Server) handleScheduleTrigger(c *rux.Context) {
	id := c.Param("id")
	rec, ok, err := s.jobs.Meta().GetSchedule(id)
	if err != nil {
		writeError(c, scheduleStatus(err), "get schedule failed", err.Error())
		return
	}
	if !ok {
		writeError(c, http.StatusNotFound, "unknown schedule", "no schedule with id "+id)
		return
	}
	presented := c.Query("token")
	if presented == "" {
		presented = c.Header("X-Gofer-Trigger-Token")
	}
	if rec.TriggerToken == "" || subtle.ConstantTimeCompare([]byte(presented), []byte(rec.TriggerToken)) != 1 {
		writeError(c, http.StatusUnauthorized, "invalid trigger token",
			"a valid ?token= (or X-Gofer-Trigger-Token header) is required")
		return
	}
	if !s.allowScheduleTrigger(id, time.Now()) {
		writeError(c, http.StatusTooManyRequests, "schedule triggered too recently",
			"the same schedule may be triggered once every 10s")
		return
	}

	var req job.JobRequest
	if err := json.Unmarshal([]byte(rec.RequestJSON), &req); err != nil {
		writeError(c, http.StatusBadRequest, "invalid schedule request", err.Error())
		return
	}
	// Design 2026-10-22 §D2/§D3: a webhook caller has only the trigger_token, so it may
	// not choose parameter values — the run uses the DEFAULTS, exactly like a cron tick.
	// (No request body is read here at all.)
	params, err := job.DecodeScheduleParams(rec.ParamsJSON)
	if err != nil {
		writeError(c, http.StatusBadRequest, "invalid schedule params", err.Error())
		return
	}
	if err := job.ApplyScheduleParams(&req, params, nil); err != nil {
		writeError(c, http.StatusBadRequest, "invalid schedule params", err.Error())
		return
	}
	req.Channel = channelWebhook
	// An external caller has no gofer identity; the schedule's own record is the
	// provenance, and CallerID stays empty rather than being invented. The CEILING OWNER,
	// however, is the schedule's creator: a webhook has no caller of its own, so the run
	// must stay bounded by whoever configured it.
	req.CallerID = ""
	req.OriginCaller = rec.CreatorCaller
	req.ExtraCeilingOwners = nil
	// gofer-3db4: the webhook fires the schedule's stored request — the trigger is an
	// external event, not a caller naming a notify target, so an unusable one is dropped.
	req.NotifyDegradable = true
	run, err := s.jobs.ScheduleDispatcher().Dispatch(nil, rec, jobstore.ScheduleTriggerWebhook, req)
	if err != nil {
		writeError(c, scheduleStatus(err), "trigger schedule failed", err.Error())
		return
	}
	if run.Skipped {
		writeScheduleSkipped(c, run)
		return
	}
	if s.writeSeatScheduleRun(c, rec) {
		return
	}
	res := run.Result
	s.jobs.RecordJobEvent(res.ID, job.EventScheduleTriggered, map[string]any{
		"source": "webhook", "schedule_id": id,
	})
	c.JSON(http.StatusOK, res)
}

// channelWebhook is the JobRequest.Channel of a job a schedule's external webhook
// started (AUTO-02b), next to cli / web / mcp / cron.
const channelWebhook = "webhook"

// writeScheduleSkipped answers a run-now / webhook that the schedule's overlap policy
// refused: 409, naming the unfinished job (the skip is already on the schedule's own
// event stream, written by the dispatcher).
func writeScheduleSkipped(c *rux.Context, run job.ScheduleRun) {
	writeError(c, http.StatusConflict, "schedule run skipped",
		"the previous run (job "+run.PrevJobID+") has not finished and the schedule's overlap policy is skip")
}

// scheduleHealthInput validates the run-health fields of a create request and fills the
// defaults of a new schedule.
func scheduleHealthInput(overlap string, maxRuns, maxFailures *int) (string, int, int, error) {
	overlap = strings.TrimSpace(overlap)
	if overlap == "" {
		overlap = defaultScheduleOverlap
	}
	if overlap != jobstore.ScheduleOverlapSkip && overlap != jobstore.ScheduleOverlapAllow {
		return "", 0, 0, fmt.Errorf("overlap must be skip or allow")
	}
	runs, failures := 0, defaultScheduleMaxFailures
	if maxRuns != nil {
		runs = *maxRuns
	}
	if maxFailures != nil {
		failures = *maxFailures
	}
	if runs < 0 || failures < 0 {
		return "", 0, 0, fmt.Errorf("max_runs and max_failures must not be negative")
	}
	return overlap, runs, failures, nil
}

// storedPrecheck decodes a schedule's pre-run check for a view; a row whose declaration
// cannot be decoded shows none (the sweep reports it as a failed run).
func storedPrecheck(rec jobstore.ScheduleRecord) *job.SchedulePrecheck {
	pc, _ := job.DecodeSchedulePrecheck(rec.PrecheckJSON)
	return pc
}

// scheduleContextInput validates the context field of a create request; omitted = on (the
// new-schedule default).
func scheduleContextInput(v string) (string, error) {
	switch v = strings.TrimSpace(v); v {
	case "":
		return jobstore.ScheduleContextOn, nil
	case jobstore.ScheduleContextOn, jobstore.ScheduleContextOff:
		return v, nil
	}
	return "", fmt.Errorf("context must be on or off")
}

func contextOrDefault(v string) string {
	if v == "" {
		return jobstore.ScheduleContextOff
	}
	return v
}

func overlapOrDefault(o string) string {
	if o == "" {
		return jobstore.ScheduleOverlapAllow
	}
	return o
}

// triggerRateWindow is the per-schedule minimum spacing between webhook triggers
// (AUTO-02b). It is deliberately in-memory and per-process: the endpoint's job is to
// blunt a retry storm, not to meter a billing-grade quota, and losing the state on a
// restart only means one extra run.
const triggerRateWindow = 10 * time.Second

// allowScheduleTrigger reports whether a schedule may be triggered now, recording the
// moment when it may. A schedule's first trigger is always allowed.
func (s *Server) allowScheduleTrigger(id string, now time.Time) bool {
	s.scheduleTriggerMu.Lock()
	defer s.scheduleTriggerMu.Unlock()
	if s.scheduleTriggerAt == nil {
		s.scheduleTriggerAt = make(map[string]time.Time)
	}
	if last, ok := s.scheduleTriggerAt[id]; ok && now.Sub(last) < triggerRateWindow {
		return false
	}
	s.scheduleTriggerAt[id] = now
	return true
}

func (s *Server) validateScheduleRequest(req job.JobRequest) error {
	cfg := s.jobs.Config()
	remote := job.IsRemoteRunner(cfg, req.Runner)
	_, err := s.jobs.Validate(cfg, req, remote)
	return err
}

func scheduleToView(rec jobstore.ScheduleRecord) scheduleView {
	var req job.JobRequest
	_ = json.Unmarshal([]byte(rec.RequestJSON), &req)
	// A row whose params_json cannot be decoded renders as "no params" rather than
	// failing the read: the declaration is advisory metadata next to the request.
	params, _ := job.DecodeScheduleParams(rec.ParamsJSON)
	return scheduleView{
		ID:         rec.ID,
		Name:       rec.Name,
		Type:       scheduleTypeOrDefault(rec.ScheduleType),
		Cron:       rec.CronExpr,
		Enabled:    rec.Enabled,
		CatchUp:    rec.CatchUp,
		NextRunAt:  rec.NextRunAt,
		LastRunAt:  rec.LastRunAt,
		LastJobID:  rec.LastJobID,
		ProjectKey: rec.ProjectKey,
		Request:    req,
		// AUTO-02b: the webhook secret is part of the schedule an operator manages.
		// handleListSchedules / handleGetSchedule project it through scheduleToViewFor,
		// which masks it for a caller that neither owns the schedule nor administers the
		// deployment (gofer-hxld).
		TriggerToken:        rec.TriggerToken,
		Params:              params,
		Overlap:             overlapOrDefault(rec.Overlap),
		MaxRuns:             rec.MaxRuns,
		RunCount:            rec.RunCount,
		MaxFailures:         rec.MaxFailures,
		ConsecutiveFailures: rec.ConsecutiveFailures,
		PausedReason:        rec.PausedReason,
		MissingReceiptAlert: rec.MissingReceiptAlert,
		MissingReceipts:     rec.MissingReceipts,
		ReceiptAlertAt:      rec.ReceiptAlertAt,
		Precheck:            storedPrecheck(rec),
		Context:             contextOrDefault(rec.Context),
		Target:              rec.Target,
		LastResult:          rec.LastResult,
		DeliveryState:       delivery.FromScheduleResult(rec.LastResult),
	}
}

// cronPreviewReq is the POST /v1/schedules/cron-preview body.
type cronPreviewReq struct {
	Cron  string `json:"cron"`
	Count int    `json:"count,omitempty"`
}

// Defaults / ceiling of the number of upcoming runs a cron preview returns.
const (
	cronPreviewDefault = 5
	cronPreviewMax     = 10
)

// handleCronPreview is the editor's trial run (POST /v1/schedules/cron-preview): it
// parses the expression exactly as a schedule would (jobstore.NextCronRun, the same
// parser the sweeper uses) and answers the next few run times, so the web can show them
// while a cron is being typed. Nothing is stored; a bad expression is a 400 whose
// message is the parser's.
func (s *Server) handleCronPreview(c *rux.Context) {
	var req cronPreviewReq
	if err := c.BindJSON(&req); err != nil {
		writeError(c, http.StatusBadRequest, "invalid request body", err.Error())
		return
	}
	expr := strings.TrimSpace(req.Cron)
	if expr == "" {
		writeError(c, http.StatusBadRequest, "invalid cron", "cron is required")
		return
	}
	count := req.Count
	if count <= 0 {
		count = cronPreviewDefault
	}
	if count > cronPreviewMax {
		count = cronPreviewMax
	}
	runs := make([]int64, 0, count)
	after := s.jobs.Now()
	for len(runs) < count {
		next, err := jobstore.NextCronRun(expr, after)
		if err != nil {
			writeError(c, http.StatusBadRequest, "invalid cron", err.Error())
			return
		}
		if next <= 0 { // the expression can never fire again (e.g. 31 Feb)
			break
		}
		runs = append(runs, next)
		after = time.Unix(next, 0).In(after.Location())
	}
	if len(runs) == 0 {
		writeError(c, http.StatusBadRequest, "invalid cron", "the expression never fires")
		return
	}
	c.JSON(http.StatusOK, map[string]any{"cron": expr, "next_runs": runs})
}

func nextScheduleRun(scheduleType, cronExpr string, delaySec, runAt int64, now time.Time) (int64, error) {
	switch scheduleType {
	case "cron":
		if cronExpr == "" {
			return 0, fmt.Errorf("cron is required")
		}
		return jobstore.NextCronRun(cronExpr, now)
	case "once":
		if cronExpr != "" {
			return 0, fmt.Errorf("once schedule must not set cron")
		}
		target := runAt
		if target <= 0 && delaySec > 0 {
			target = now.Unix() + delaySec
		}
		if target <= 0 {
			return 0, fmt.Errorf("once schedule requires run_at or delay_sec")
		}
		min := now.Unix() + 3
		if target < min {
			return 0, fmt.Errorf("once run time must be at least 3 seconds in the future")
		}
		return target, nil
	default:
		return 0, fmt.Errorf("type must be cron or once")
	}
}

func scheduleTypeOrDefault(t string) string {
	if t == "" {
		return "cron"
	}
	return t
}

// newScheduleID returns sch-<yymmddHHMM>-<6 hex>: short enough for a list column to show
// whole (the old nanosecond form was cut off by the CLI table), readable as a creation time.
// Plans, todos, workflows and decisions mint the same shape through util.ShortID.
func newScheduleID(now time.Time) string {
	return util.ShortID("sch-", now)
}

func scheduleStatus(err error) int {
	return http.StatusBadRequest
}
