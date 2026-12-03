package httpapi

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/inhere/gofer/internal/agent"
	"github.com/inhere/gofer/internal/authz"
	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/job"
	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/stage"
	"github.com/inhere/gofer/internal/testutil/testcmd"
	"github.com/inhere/gofer/internal/testutil/wait"
)

// stageDispatchAgent is the cli-agent the dispatch tests submit prompts to: it only echoes its
// argv, so a dispatched job ends at once.
const stageDispatchAgent = "dispatch-ok"

// stageDispatchBody is the answer of POST /v1/work-items/{id}/stage/dispatch.
type stageDispatchBody struct {
	Step      string `json:"step"`
	To        string `json:"to"`
	JobID     string `json:"job_id"`
	SessionID string `json:"session_id"`
	Delivery  string `json:"delivery"`
}

// dispatchServer is a test server whose project "self" takes the echo cli-agent.
func dispatchServer(t *testing.T, sc config.ServerConfig) *Server {
	t.Helper()
	if sc.Token == "" && len(sc.Callers) == 0 {
		sc.Token = testToken
	}
	return newTestServerCfgWith(t, sc, func(cfg *config.Config) {
		p := cfg.Projects["self"]
		p.AllowedAgents = append(p.AllowedAgents, stageDispatchAgent)
		cfg.Projects["self"] = p
		cfg.Agents = map[string]config.AgentConfig{
			stageDispatchAgent: {Type: agent.TypeCLIAgent, Command: testcmd.Path(t), Args: []string{"argv", "{{prompt}}"}},
		}
	})
}

// startDispatchFlow opens a flow of the given template on project self and returns its work
// item id.
func startDispatchFlow(t *testing.T, s *Server, template string) string {
	t.Helper()
	var v stageViewBody
	stageCall(t, s, http.MethodPost, "/v1/work-items/stage",
		map[string]any{"issue": "gofer-d1", "template": template, "project": "self", "title": "dispatch"}, http.StatusCreated, &v)
	return v.WorkItemID
}

func dispatchBody(step, expect string) map[string]any {
	return map[string]any{
		"step": step, "expect": expect, "text": "do the step", "to": "job",
		"job": map[string]any{"agent": stageDispatchAgent, "runner": "local", "timeout_sec": 60},
	}
}

func briefExpect(t *testing.T, s *Server, id string) string {
	t.Helper()
	var b stageBriefBody
	stageCall(t, s, http.MethodGet, "/v1/work-items/"+id+"/stage/brief", nil, http.StatusOK, &b)
	return b.Expect
}

// TestStageDispatchToJob: a design step is handed to a job that runs as the caller, in the flow's
// project; the job is linked under the step's name, the journal and the history say so, and a
// second dispatch is refused only while the first job is unfinished.
func TestStageDispatchToJob(t *testing.T) {
	s := dispatchServer(t, config.ServerConfig{})
	id := startDispatchFlow(t, s, "feature")
	path := "/v1/work-items/" + id + "/stage/dispatch"

	var out stageDispatchBody
	stageCall(t, s, http.MethodPost, path, dispatchBody("design", briefExpect(t, s, id)), http.StatusOK, &out)
	if out.Step != "design" || out.To != "job" || out.JobID == "" {
		t.Fatalf("dispatch = %+v", out)
	}
	res, ok := s.jobs.Get(out.JobID)
	if !ok || res.ProjectKey != "self" || res.Agent != stageDispatchAgent {
		t.Fatalf("job = %+v (%v)", res, ok)
	}

	links, err := s.jobs.Meta().ListWorkLinksRole(id, jobstore.WorkLinkJob)
	if err != nil || len(links) != 1 || links[0].Ref != out.JobID || links[0].Role != "design" {
		t.Fatalf("links = %+v (%v), want one job link with role design", links, err)
	}
	var h struct {
		Events []stage.HistoryEvent `json:"events"`
	}
	stageCall(t, s, http.MethodGet, "/v1/work-items/"+id+"/stage/history", nil, http.StatusOK, &h)
	var got *stage.HistoryEvent
	for i := range h.Events {
		if h.Events[i].Kind == stage.HistDispatch {
			got = &h.Events[i]
		}
	}
	if got == nil || got.Step != "design" || got.Job != out.JobID || got.By == "" {
		t.Fatalf("history lacks the dispatch event: %+v", h.Events)
	}

	// Once the job has ended the step may be handed out again without again=true.
	s.jobs.Wait(out.JobID)
	wait.Until(t, 10*time.Second, "the first dispatch job to end", func() bool {
		r, _ := s.jobs.Get(out.JobID)
		return job.IsTerminal(r.Status)
	})
	stageCall(t, s, http.MethodPost, path, dispatchBody("design", ""), http.StatusOK, &out)
}

// TestStageDispatchUnfinishedNeedsAgain: an unfinished dispatch job of the step is 409 naming
// the job; again=true hands the step out anyway.
func TestStageDispatchUnfinishedNeedsAgain(t *testing.T) {
	s := dispatchServer(t, config.ServerConfig{})
	id := startDispatchFlow(t, s, "small")
	now := time.Now().Unix()
	if err := s.jobs.Meta().UpsertJob(jobstore.JobRecord{
		ID: "job-running-1", ProjectKey: "self", Agent: "exec", Runner: "local", Status: job.StatusRunning, Cwd: ".", StartedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Stages().RecordDispatchJob(id, "doing", "job-running-1", "human:test"); err != nil {
		t.Fatal(err)
	}
	path := "/v1/work-items/" + id + "/stage/dispatch"

	resp := do(t, s, http.MethodPost, path, testToken, dispatchBody("doing", ""))
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("second dispatch = %d, want 409", resp.StatusCode)
	}
	var busy struct {
		JobID string `json:"job_id"`
	}
	decode(t, resp, &busy)
	if busy.JobID != "job-running-1" {
		t.Fatalf("the 409 names job %q, want job-running-1", busy.JobID)
	}

	body := dispatchBody("doing", "")
	body["again"] = true
	var out stageDispatchBody
	stageCall(t, s, http.MethodPost, path, body, http.StatusOK, &out)
	if out.JobID == "" || out.JobID == "job-running-1" {
		t.Fatalf("again dispatch = %+v", out)
	}
}

// TestStageDispatchRefusals: a stale fingerprint, another step, an ended flow, verify / done
// and a review step handed to a session are all refused before anything is submitted.
func TestStageDispatchRefusals(t *testing.T) {
	s := dispatchServer(t, config.ServerConfig{})
	id := startDispatchFlow(t, s, "small")
	path := "/v1/work-items/" + id + "/stage/dispatch"
	jobsBefore := func() int { return countJobs(t, s) }
	n := jobsBefore()

	stageCall(t, s, http.MethodPost, path, dispatchBody("doing", "s9.r99"), http.StatusConflict, nil) // stale fingerprint
	stageCall(t, s, http.MethodPost, path, dispatchBody("design", ""), http.StatusConflict, nil)      // not the current step
	stageCall(t, s, http.MethodPost, path, map[string]any{"step": "doing", "to": "job"}, http.StatusBadRequest, nil)
	bad := dispatchBody("doing", "")
	bad["to"] = "nowhere"
	stageCall(t, s, http.MethodPost, path, bad, http.StatusBadRequest, nil)
	sess := dispatchBody("doing", "")
	sess["to"] = "session"
	stageCall(t, s, http.MethodPost, path, sess, http.StatusBadRequest, nil) // no session id

	// verify is run by a workflow, not an agent.
	stageCall(t, s, http.MethodPost, "/v1/work-items/"+id+"/stage/done", nil, http.StatusOK, nil)
	stageCall(t, s, http.MethodPost, path, dispatchBody("verify", ""), http.StatusBadRequest, nil)

	if got := jobsBefore(); got != n {
		t.Fatalf("%d job(s) were submitted by refused dispatches", got-n)
	}

	stageCall(t, s, http.MethodPost, "/v1/work-items/"+id+"/stage/drop", map[string]any{}, http.StatusOK, nil)
	stageCall(t, s, http.MethodPost, path, dispatchBody("verify", ""), http.StatusConflict, nil) // flow ended
}

// TestStageDispatchReview: the review step goes to a job only, and the job is linked as a
// review round (the role the review gate reads).
func TestStageDispatchReview(t *testing.T) {
	s := dispatchServer(t, config.ServerConfig{})
	id := startDispatchFlow(t, s, "feature")
	// Put the flow on its review step (the design gate needs a document this fixture lacks).
	if _, err := s.jobs.Meta().TransitionWorkStage(jobstore.StageTransition{
		WorkItemID: id, FromStep: 0, ToStep: 1, ToStatus: jobstore.StageActive, Journal: "stage step: design > review (test)", By: "test",
	}); err != nil {
		t.Fatal(err)
	}
	var v stageViewBody
	stageCall(t, s, http.MethodGet, "/v1/work-items/"+id+"/stage", nil, http.StatusOK, &v)
	if v.Step != "review" {
		t.Fatalf("the flow is at %s, want review", v.Step)
	}
	path := "/v1/work-items/" + id + "/stage/dispatch"
	sess := dispatchBody("review", "")
	sess["to"] = "session"
	sess["session_id"] = "whatever"
	stageCall(t, s, http.MethodPost, path, sess, http.StatusBadRequest, nil)

	var out stageDispatchBody
	stageCall(t, s, http.MethodPost, path, dispatchBody("review", ""), http.StatusOK, &out)
	links, err := s.jobs.Meta().ListWorkLinksRole(id, jobstore.WorkLinkJob)
	if err != nil || len(links) != 1 || links[0].Role != jobstore.WorkJobRoleReview {
		t.Fatalf("links = %+v (%v), want one review link", links, err)
	}
}

// TestStageDispatchWorktreeOnlyOnDoing: worktree is honoured on the doing step and forced off
// on the document steps.
func TestStageDispatchWorktreeOnlyOnDoing(t *testing.T) {
	s := dispatchServer(t, config.ServerConfig{})
	feat := startDispatchFlow(t, s, "feature")
	body := dispatchBody("design", "")
	body["job"].(map[string]any)["worktree"] = true
	var out stageDispatchBody
	stageCall(t, s, http.MethodPost, "/v1/work-items/"+feat+"/stage/dispatch", body, http.StatusOK, &out)
	if res, _ := s.jobs.Get(out.JobID); res.WorktreePath != "" {
		t.Fatalf("a design job was given a worktree: %+v", res)
	}
}

// TestStageDispatchRunsThroughAdmission: the job goes through the same admission as POST /v1/jobs:
// a runner the project does not allow is refused and nothing is linked.
func TestStageDispatchRunsThroughAdmission(t *testing.T) {
	s := dispatchServer(t, config.ServerConfig{})
	id := startDispatchFlow(t, s, "small")
	body := dispatchBody("doing", "")
	body["job"].(map[string]any)["runner"] = "not-allowed-runner"
	resp := do(t, s, http.MethodPost, "/v1/work-items/"+id+"/stage/dispatch", testToken, body)
	if resp.StatusCode < 400 || resp.StatusCode == http.StatusConflict {
		t.Fatalf("a runner outside allowed_runners answered %d: %s", resp.StatusCode, readBody(t, resp))
	}
	resp.Body.Close()
	if links, _ := s.jobs.Meta().ListWorkLinksRole(id, jobstore.WorkLinkJob); len(links) != 0 {
		t.Fatalf("a refused submit left links: %+v", links)
	}
	// An agent the project does not allow is refused the same way.
	body = dispatchBody("doing", "")
	body["job"].(map[string]any)["agent"] = "claude"
	resp = do(t, s, http.MethodPost, "/v1/work-items/"+id+"/stage/dispatch", testToken, body)
	if resp.StatusCode < 400 {
		t.Fatalf("an agent outside allowed_agents answered %d", resp.StatusCode)
	}
	resp.Body.Close()
}

// TestStageDispatchNeedsJobSubmit: a caller without job.submit is 403 and, holding it, submits
// as itself (the job's caller is the person, not the server).
func TestStageDispatchNeedsJobSubmit(t *testing.T) {
	s := dispatchServer(t, config.ServerConfig{
		Callers: []config.CallerConfig{{ID: "alice", Token: "tok-alice"}},
		Governance: config.GovernanceConfig{
			RequireAnswerCapability: true, RequireAdminCapability: true,
			RequireAttachCapability: true, RequireTunnelCapability: true,
		},
	})
	var v stage.View
	v, err := s.Stages().Start(stage.StartInput{Issue: "gofer-d2", Template: "small", ProjectKey: "self", Title: "t", By: "test"})
	if err != nil {
		t.Fatal(err)
	}
	path := "/v1/work-items/" + v.WorkItemID + "/stage/dispatch"

	s.setDBGrants(nil)
	resp := do(t, s, http.MethodPost, path, "tok-alice", dispatchBody("doing", ""))
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("no job.submit = %d, want 403: %s", resp.StatusCode, readBody(t, resp))
	}
	resp.Body.Close()

	s.setDBGrants(grantsFor([]string{authz.PermJobSubmit}))
	resp = do(t, s, http.MethodPost, path, "tok-alice", dispatchBody("doing", ""))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("with job.submit = %d: %s", resp.StatusCode, readBody(t, resp))
	}
	var out stageDispatchBody
	decode(t, resp, &out)
	if res, _ := s.jobs.Get(out.JobID); res.CallerID != "alice" {
		t.Fatalf("the job's caller is %q, want alice", res.CallerID)
	}
}

// TestStageDispatchToSession: the text goes to the session as a letter, the session is attached to
// the work item and the journal names it; an unknown session is 404 and nothing is recorded.
func TestStageDispatchToSession(t *testing.T) {
	s := newTestServer(t, testToken, false)
	startSession(t, s, testToken, "stage-disp")
	id := startDispatchFlow(t, s, "small")
	path := "/v1/work-items/" + id + "/stage/dispatch"

	stageCall(t, s, http.MethodPost, path,
		map[string]any{"step": "doing", "text": "x", "to": "session", "session_id": "nope"}, http.StatusNotFound, nil)

	var out stageDispatchBody
	stageCall(t, s, http.MethodPost, path,
		map[string]any{"step": "doing", "text": "implement it", "to": "session", "session_id": "stage-disp"}, http.StatusOK, &out)
	if out.To != "session" || out.SessionID != "stage-disp" || out.Delivery == "" || out.JobID != "" {
		t.Fatalf("dispatch = %+v", out)
	}
	rows, err := s.jobs.Meta().ListMail(jobstore.ListMailOpts{})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, m := range rows {
		if m.ToKind == jobstore.MailKindSession && m.ToID == "stage-disp" && strings.Contains(m.Body, "implement it") {
			found = true
		}
	}
	if !found {
		t.Fatalf("no letter to the session carries the text: %+v", rows)
	}
	if txt := journalText(t, s, id); !strings.Contains(txt, "stage dispatch: doing session stage-disp") {
		t.Fatalf("journal lacks the dispatch line:\n%s", txt)
	}
	var h struct {
		Events []stage.HistoryEvent `json:"events"`
	}
	stageCall(t, s, http.MethodGet, "/v1/work-items/"+id+"/stage/history", nil, http.StatusOK, &h)
	last := h.Events[len(h.Events)-1]
	if last.Kind != stage.HistDispatch || last.Session != "stage-disp" || last.Step != "doing" {
		t.Fatalf("last history event = %+v", last)
	}
}

// TestStageDispatchHistoryLine: the journal line parses back into a dispatch event.
func TestStageDispatchHistoryLine(t *testing.T) {
	e := stage.ParseHistoryLine(jobstore.StageJournalLine{Text: "stage dispatch: plan job j-1", By: "human:a"})
	if e.Kind != stage.HistDispatch || e.Step != "plan" || e.Job != "j-1" || e.By != "human:a" {
		t.Fatalf("event = %+v", e)
	}
}

// flowItem is e.workItem() with a small flow on it (started once).
func (e *authzCaseEnv) flowItem() string {
	id := e.workItem()
	if _, err := e.s.Stages().Start(stage.StartInput{WorkItemID: id, Template: "small", ProjectKey: "self", By: e.owner}); err != nil &&
		!errors.Is(err, jobstore.ErrStageActive) {
		e.t.Fatalf("start the flow on %s: %v", id, err)
	}
	return id
}

func (e *authzCaseEnv) dispatchToJobBody() map[string]any {
	return map[string]any{
		"step": "doing", "text": "do the step", "to": "job",
		"job": map[string]any{"agent": authzCaseMentionAgent, "runner": "local", "timeout_sec": 60},
	}
}

// dispatchToStrangerSessionBody sends the step to a live session of somebody else.
func (e *authzCaseEnv) dispatchToStrangerSessionBody() map[string]any {
	sid := "sess-stranger-" + e.job.ID
	now := time.Now().Unix()
	if _, err := e.s.jobs.Meta().UpsertAgentSession(jobstore.AgentSession{
		SessionID: sid, Agent: "claude", ProjectKey: "self", Runner: "local",
		Cwd: ".", CallerID: "stranger", State: jobstore.SessionIdle, StartedAt: now, LastSeenAt: now,
	}); err != nil {
		e.t.Fatalf("upsert the stranger session: %v", err)
	}
	return map[string]any{"step": "doing", "text": "do the step", "to": "session", "session_id": sid, "again": true}
}
