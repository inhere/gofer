package httpapi

import (
	"errors"
	"io"
	"net/http"
	"testing"

	"github.com/inhere/gofer/internal/job"
	"github.com/inhere/gofer/internal/jobstore"
)

// mustStale is the 409 stale_card every card action answers when the row moved on.
func mustStale(t *testing.T, s *Server, token, method, path string, body map[string]any) staleBody {
	t.Helper()
	resp := do(t, s, method, path, token, body)
	if resp.StatusCode != http.StatusConflict {
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		t.Fatalf("%s %s = %d %s, want 409", method, path, resp.StatusCode, b)
	}
	var out staleBody
	decode(t, resp, &out)
	if out.Code != "stale_card" {
		t.Fatalf("code = %q, want stale_card", out.Code)
	}
	return out
}

// A held job's approval and rejection take the card's fingerprint: a card that was read before
// the row moved on writes nothing, and the CLI's plain call keeps working.
func TestHeldJobActionsCheckTheCardFingerprint(t *testing.T) {
	t.Parallel()
	s := newHoldHTTPServer(t)
	held := submitHeld(t, s, "tok-alice")
	rec, ok, err := s.jobs.Meta().GetJob(held.ID)
	if err != nil || !ok {
		t.Fatalf("get held job: ok=%v err=%v", ok, err)
	}
	fp := jobstore.JobFingerprint(rec)

	// The card does not match the row (another tab decided something): nothing is written.
	for _, act := range []string{"approve", "reject"} {
		mustStale(t, s, "tok-alice", http.MethodPost, "/v1/jobs/"+held.ID+"/"+act,
			map[string]any{"expect": "awaiting_approval|1", "note": "r"})
	}
	if after, _, _ := s.jobs.Meta().GetJob(held.ID); after.Status != job.StatusAwaitingApproval || after.UpdatedAt != rec.UpdatedAt {
		t.Fatalf("a refused action wrote: %+v", after)
	}

	// The card as it is now: the approval lands and the job runs under the same id.
	if code := statusOf(t, s, http.MethodPost, "/v1/jobs/"+held.ID+"/approve", "tok-alice",
		map[string]any{"expect": fp}); code != http.StatusOK {
		t.Fatalf("approve with the current fingerprint = %d", code)
	}

	// No expect: the CLI path is unchanged.
	another := submitHeld(t, s, "tok-alice")
	if code := statusOf(t, s, http.MethodPost, "/v1/jobs/"+another.ID+"/reject", "tok-alice",
		map[string]any{"note": "no"}); code != http.StatusOK {
		t.Fatalf("reject without expect = %d", code)
	}
}

// A plan's resume / pause / PATCH carry the card's fingerprint: a plan that moved on since the
// card was read is refused and left alone.
func TestPlanActionsCheckTheCardFingerprint(t *testing.T) {
	t.Parallel()
	s := newTestServer(t, testToken, false)
	meta := s.jobs.Meta()
	if err := meta.InsertPlan(jobstorePlan("plan-fp")); err != nil {
		t.Fatal(err)
	}
	p, _, _ := meta.GetPlan("plan-fp")
	old := jobstore.PlanFingerprint(p)

	// A writer pauses the plan in between (a newer card would show the pause).
	if err := meta.SetPlanPaused("plan-fp", true); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		method, path string
		body         map[string]any
	}{
		{http.MethodPost, "/v1/plans/plan-fp/resume", map[string]any{"expect": old}},
		{http.MethodPost, "/v1/plans/plan-fp/pause", map[string]any{"days": 3, "expect": old}},
		{http.MethodPatch, "/v1/plans/plan-fp", map[string]any{"status": "done", "expect": old}},
	} {
		mustStale(t, s, testToken, tc.method, tc.path, tc.body)
	}
	after, _, _ := meta.GetPlan("plan-fp")
	if !after.Paused || after.Status != jobstore.PlanOpen {
		t.Fatalf("a refused action wrote: %+v", after)
	}

	// The fingerprint as it is now: the resume lands (and releases the pause).
	cur := jobstore.PlanFingerprint(after)
	if code := statusOf(t, s, http.MethodPost, "/v1/plans/plan-fp/resume", testToken, map[string]any{"expect": cur}); code != http.StatusOK {
		t.Fatalf("resume with the current fingerprint = %d", code)
	}
	if resumed, _, _ := meta.GetPlan("plan-fp"); resumed.Paused {
		t.Fatalf("resume kept the pause: %+v", resumed)
	}
	// No expect: unchanged behaviour.
	if code := statusOf(t, s, http.MethodPatch, "/v1/plans/plan-fp", testToken, map[string]any{"status": "done"}); code != http.StatusOK {
		t.Fatalf("PATCH without expect = %d", code)
	}
}

// A schedule a person re-enables from its 「等我」 card takes the card's fingerprint: a
// schedule that moved on since is refused and stays disabled.
func TestScheduleEnableChecksTheCardFingerprint(t *testing.T) {
	t.Parallel()
	s := newTestServer(t, testToken, false)
	meta := s.jobs.Meta()
	rec := jobstore.ScheduleRecord{
		ID: "sch-fp", Name: "nightly", ScheduleType: "cron", CronExpr: "0 3 * * *",
		Enabled: 0, PausedReason: jobstore.SchedulePausedFailures, ConsecutiveFailures: 3, ProjectKey: "self",
	}
	if err := meta.InsertSchedule(rec); err != nil {
		t.Fatal(err)
	}
	cur, _, _ := meta.GetSchedule("sch-fp")
	old := jobstore.ScheduleFingerprint(cur)

	// Somebody re-pauses it with another reason in between.
	if err := meta.SetScheduleEnabled("sch-fp", 0); err != nil {
		t.Fatal(err)
	}
	if _, err := meta.PauseSchedule("sch-fp", jobstore.SchedulePausedMaxRuns); err != nil {
		t.Fatalf("pause schedule: %v", err)
	}
	mustStale(t, s, testToken, http.MethodPost, "/v1/schedules/sch-fp/enable", map[string]any{"expect": old})
	if got, _, _ := meta.GetSchedule("sch-fp"); got.Enabled != 0 {
		t.Fatalf("a refused enable wrote: %+v", got)
	}

	// The fingerprint as it is now: the enable lands and clears the pause bookkeeping.
	got, _, _ := meta.GetSchedule("sch-fp")
	if code := statusOf(t, s, http.MethodPost, "/v1/schedules/sch-fp/enable", testToken,
		map[string]any{"expect": jobstore.ScheduleFingerprint(got)}); code != http.StatusOK {
		t.Fatalf("enable with the current fingerprint = %d", code)
	}
	if now, _, _ := meta.GetSchedule("sch-fp"); now.Enabled != 1 || now.PausedReason != "" {
		t.Fatalf("enable did not clear the pause: %+v", now)
	}
	// No expect: the CLI path is unchanged.
	if code := statusOf(t, s, http.MethodPost, "/v1/schedules/sch-fp/disable", testToken, nil); code != http.StatusOK {
		t.Fatalf("disable without expect = %d", code)
	}
}

// A plan question (a plain gofer_ask_human decision) takes the card's fingerprint: an answer
// from a card that was read before the decision was answered elsewhere is refused.
func TestDecisionAnswerChecksTheCardFingerprint(t *testing.T) {
	t.Parallel()
	s := newTestServer(t, testToken, false)
	meta := s.jobs.Meta()
	now := meta.UnixNow()
	d := &jobstore.PlanDecision{ID: "dec-fp", Title: "p", Question: "which?", State: jobstore.DecisionOpen, AskedAt: now}
	if err := meta.InsertDecision(d); err != nil {
		t.Fatal(err)
	}
	cur, _, _ := meta.GetDecision("dec-fp")
	old := jobstore.DecisionFingerprint(cur)

	// Answered in another tab first.
	if ok, err := meta.AnswerDecision("dec-fp", "A", "alice"); err != nil || !ok {
		t.Fatalf("first answer: ok=%v err=%v", ok, err)
	}
	mustStale(t, s, testToken, http.MethodPost, "/v1/decisions/dec-fp/answer", map[string]any{"answer": "B", "expect": old})
	if got, _, _ := meta.GetDecision("dec-fp"); got.Answer != "A" {
		t.Fatalf("a refused answer wrote: %+v", got)
	}

	// A second decision: the matching fingerprint answers it, and none stays unchanged.
	if err := meta.InsertDecision(&jobstore.PlanDecision{ID: "dec-fp2", Title: "p", Question: "which?", State: jobstore.DecisionOpen, AskedAt: now}); err != nil {
		t.Fatal(err)
	}
	d2, _, _ := meta.GetDecision("dec-fp2")
	if code := statusOf(t, s, http.MethodPost, "/v1/decisions/dec-fp2/answer", testToken,
		map[string]any{"answer": "B", "expect": jobstore.DecisionFingerprint(d2)}); code != http.StatusOK {
		t.Fatalf("answer with the current fingerprint = %d", code)
	}
	if err := meta.InsertDecision(&jobstore.PlanDecision{ID: "dec-fp3", Title: "p", Question: "which?", State: jobstore.DecisionOpen, AskedAt: now}); err != nil {
		t.Fatal(err)
	}
	if code := statusOf(t, s, http.MethodPost, "/v1/decisions/dec-fp3/answer", testToken, map[string]any{"answer": "C"}); code != http.StatusOK {
		t.Fatalf("answer without expect = %d", code)
	}
}

// A terminal permission prompt takes the card's fingerprint.
func TestPermissionAnswerChecksTheCardFingerprint(t *testing.T) {
	t.Parallel()
	s := newTestServer(t, testToken, false)
	if code := statusOf(t, s, http.MethodPost, "/v1/sessions", testToken,
		map[string]any{"session_id": "sid-fp", "agent": "claude"}); code != http.StatusOK {
		t.Fatalf("register session = %d", code)
	}
	if code := statusOf(t, s, http.MethodPost, "/v1/sessions/sid-fp/relay", testToken,
		map[string]any{"mode": "on"}); code != http.StatusOK {
		t.Fatalf("relay on = %d", code)
	}
	v := openPermissionHTTP(t, s, testToken, "sid-fp")
	cur, _, _ := s.jobs.Meta().GetDecision(v.ID)
	fp := jobstore.DecisionFingerprint(cur)
	answer := "/v1/sessions/sid-fp/permissions/" + v.ID + "/answer"

	mustStale(t, s, testToken, http.MethodPost, answer, map[string]any{"answer": "allow", "expect": "stale|0|0"})
	if got, _, _ := s.jobs.Meta().GetDecision(v.ID); got.State != jobstore.DecisionOpen {
		t.Fatalf("a refused answer wrote: %+v", got)
	}
	if code := statusOf(t, s, http.MethodPost, answer, testToken, map[string]any{"answer": "allow", "expect": fp}); code != http.StatusOK {
		t.Fatalf("answer with the current fingerprint = %d", code)
	}

	// Once answered by a hook, a stale card reports status and answered_by in params.
	d2 := &jobstore.PlanDecision{
		Title: "perm", Question: "Bash", SessionID: "sid-fp",
		Kind: jobstore.DecisionKindPermission, Detail: `{"tool_name":"Bash","summary":"Bash"}`,
		Answer: "allow", AnsweredBy: "hook:auto-perm",
	}
	if err := s.jobs.Meta().InsertAnsweredDecision(d2); err != nil {
		t.Fatal(err)
	}
	stale := mustStale(t, s, testToken, http.MethodPost, "/v1/sessions/sid-fp/permissions/"+d2.ID+"/answer",
		map[string]any{"answer": "deny", "expect": "OPEN|0|0"})
	if stale.Params["status"] != jobstore.DecisionAnswered || stale.Params["answered_by"] != "hook:auto-perm" ||
		stale.Params["fingerprint"] != jobstore.DecisionFingerprint(*d2) {
		t.Fatalf("permission stale params = %v", stale.Params)
	}
}

// A relay card's 「已读」 takes the turns' fingerprint: a turn the card no longer stands for
// (answered elsewhere) is refused, and no expect keeps the old call.
func TestRelayAckChecksTheCardFingerprint(t *testing.T) {
	t.Parallel()
	s := newTestServer(t, testToken, false)
	if code := statusOf(t, s, http.MethodPost, "/v1/sessions", testToken,
		map[string]any{"session_id": "sid-ack", "agent": "claude"}); code != http.StatusOK {
		t.Fatalf("register session = %d", code)
	}
	if code := statusOf(t, s, http.MethodPost, "/v1/sessions/sid-ack/relay", testToken,
		map[string]any{"mode": "on"}); code != http.StatusOK {
		t.Fatalf("relay on = %d", code)
	}
	d1, err := s.relay.OpenTurn("sid-ack", "first", 0, true)
	if err != nil {
		t.Fatalf("open turn: %v", err)
	}
	ack := "/v1/sessions/sid-ack/turns/" + d1.ID + "/ack"

	// The person's card folded this turn in; a newer turn arrives in between, so the card no
	// longer stands for what the session shows (OpenTurn expires the older turn).
	fp := jobstore.RelayFingerprint([]*jobstore.PlanDecision{&d1})
	if _, err := s.relay.OpenTurn("sid-ack", "second", 0, true); err != nil {
		t.Fatalf("open second turn: %v", err)
	}
	mustStale(t, s, testToken, http.MethodPost, ack, map[string]any{"expect": fp})
	if got, _, _ := s.jobs.Meta().GetDecision(d1.ID); got.AskedAt != d1.AskedAt {
		t.Fatalf("a refused ack wrote: %+v", got)
	}

	// Without expect the ack reaches the turn (the bell / CLI path); the newest turn is the one
	// a card stands for, and acking it with its own mark lands.
	open, err := s.jobs.Meta().ListOpenSessionTurns("sid-ack", 20)
	if err != nil || len(open) == 0 {
		t.Fatalf("open turns: %v %v", open, err)
	}
	cur := jobstore.RelayFingerprint(open)
	ackNow := "/v1/sessions/sid-ack/turns/" + open[0].ID + "/ack"
	if code := statusOf(t, s, http.MethodPost, ackNow, testToken, map[string]any{"expect": cur}); code != http.StatusOK {
		t.Fatalf("ack with the current fingerprint = %d", code)
	}
	// No expect: unchanged behaviour.
	if code := statusOf(t, s, http.MethodPost, ackNow, testToken, nil); code != http.StatusOK {
		t.Fatalf("ack without expect = %d", code)
	}
}

// A relay card's reply answers the session's newest open turn, so it takes the same mark: a
// card a newer turn moved past writes nothing.
func TestRelaySayChecksTheCardFingerprint(t *testing.T) {
	t.Parallel()
	s := newTestServer(t, testToken, false)
	if code := statusOf(t, s, http.MethodPost, "/v1/sessions", testToken,
		map[string]any{"session_id": "sid-say", "agent": "claude"}); code != http.StatusOK {
		t.Fatalf("register session = %d", code)
	}
	if code := statusOf(t, s, http.MethodPost, "/v1/sessions/sid-say/relay", testToken,
		map[string]any{"mode": "on"}); code != http.StatusOK {
		t.Fatalf("relay on = %d", code)
	}
	d1, err := s.relay.OpenTurn("sid-say", "first", 0, true)
	if err != nil {
		t.Fatalf("open turn: %v", err)
	}
	fp := jobstore.RelayFingerprint([]*jobstore.PlanDecision{&d1})
	if _, err := s.relay.OpenTurn("sid-say", "second", 0, true); err != nil {
		t.Fatalf("open second turn: %v", err)
	}
	mustStale(t, s, testToken, http.MethodPost, "/v1/sessions/sid-say/say",
		map[string]any{"answer": "look at", "expect": fp})
	// The card as it is now replies.
	open, err := s.jobs.Meta().ListOpenSessionTurns("sid-say", 20)
	if err != nil || len(open) == 0 {
		t.Fatalf("open turns: %v %v", open, err)
	}
	if code := statusOf(t, s, http.MethodPost, "/v1/sessions/sid-say/say", testToken,
		map[string]any{"answer": "look at", "expect": jobstore.RelayFingerprint(open)}); code != http.StatusOK {
		t.Fatalf("reply with the current fingerprint = %d", code)
	}
	// No expect: unchanged behaviour (a fresh turn, since the reply above answered the last one).
	if _, err := s.relay.OpenTurn("sid-say", "third", 0, true); err != nil {
		t.Fatalf("open third turn: %v", err)
	}
	if code := statusOf(t, s, http.MethodPost, "/v1/sessions/sid-say/say", testToken,
		map[string]any{"answer": "one more"}); code != http.StatusOK {
		t.Fatalf("reply without expect = %d", code)
	}
}

// The interaction answer takes the card's fingerprint.
func TestInteractionAnswerChecksTheCardFingerprint(t *testing.T) {
	t.Parallel()
	s := newTestServer(t, testToken, false)
	meta := s.jobs.Meta()
	if err := meta.UpsertInteraction(jobstore.InteractionRecord{
		ID: "it-fp", JobID: "job-it", Type: job.InteractionTypeConfirmation, Prompt: "ok?",
		Status: job.InteractionPending, CreatedAt: 10,
	}); err != nil {
		t.Fatal(err)
	}
	old := jobstore.InteractionFingerprint(jobstore.InteractionRecord{Status: job.InteractionPending, CreatedAt: 10})
	// Somebody cancelled it in between.
	if err := meta.UpsertInteraction(jobstore.InteractionRecord{
		ID: "it-fp", JobID: "job-it", Type: job.InteractionTypeConfirmation, Prompt: "ok?",
		Status: job.InteractionCancelled, CreatedAt: 10,
	}); err != nil {
		t.Fatal(err)
	}
	path := "/v1/jobs/job-it/interactions/it-fp/answer"
	got := mustStale(t, s, testToken, http.MethodPost, path, map[string]any{"answer": "yes", "expect": old})
	curFP := jobstore.InteractionFingerprint(jobstore.InteractionRecord{Status: job.InteractionCancelled, CreatedAt: 10})
	if got.Params["fingerprint"] != curFP || got.Params["status"] != job.InteractionCancelled {
		t.Fatalf("interaction stale params = %v", got.Params)
	}

	// Answered by a hook: stale_card params carry status and answered_by.
	if err := meta.UpsertInteraction(jobstore.InteractionRecord{
		ID: "it-fp-hook", JobID: "job-it", Type: job.InteractionTypeConfirmation, Prompt: "ok?",
		Status: job.InteractionAnswered, AnsweredBy: "hook:auto-ro", CreatedAt: 12,
	}); err != nil {
		t.Fatal(err)
	}
	hookFP := jobstore.InteractionFingerprint(jobstore.InteractionRecord{Status: job.InteractionAnswered, CreatedAt: 12})
	staleHook := mustStale(t, s, testToken, http.MethodPost, "/v1/jobs/job-it/interactions/it-fp-hook/answer",
		map[string]any{"answer": "no", "expect": jobstore.InteractionFingerprint(jobstore.InteractionRecord{Status: job.InteractionPending, CreatedAt: 12})})
	if staleHook.Params["fingerprint"] != hookFP || staleHook.Params["status"] != job.InteractionAnswered ||
		staleHook.Params["answered_by"] != "hook:auto-ro" {
		t.Fatalf("interaction hook stale params = %v", staleHook.Params)
	}
}

// GuardPlanFingerprint and ErrStaleCard are the shared pieces the handlers rely on: an empty
// expect is never a condition and an unknown row is left to the write itself.
func TestPlanFingerprintGuardIsOptOut(t *testing.T) {
	t.Parallel()
	s := newTestServer(t, testToken, false)
	meta := s.jobs.Meta()
	if err := meta.InsertPlan(jobstorePlan("plan-guard")); err != nil {
		t.Fatal(err)
	}
	if err := meta.GuardPlanFingerprint("plan-guard", ""); err != nil {
		t.Fatalf("empty expect = %v", err)
	}
	if err := meta.GuardPlanFingerprint("plan-guard", "open|0|0|0"); !errors.Is(err, jobstore.ErrStaleCard) {
		t.Fatalf("wrong expect = %v, want ErrStaleCard", err)
	}
	if err := meta.GuardPlanFingerprint("no-such-plan", "open|0|0|0"); err != nil {
		t.Fatalf("unknown plan must be left to the write: %v", err)
	}
}
