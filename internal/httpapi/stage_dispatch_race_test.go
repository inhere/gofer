package httpapi

import (
	"net/http"
	"strings"
	"testing"

	"github.com/inhere/gofer/internal/agent"
	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/job"
	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/testutil/testcmd"
)

// stageDispatchSleepAgent runs for as long as its prompt says ("30s"), so a job it is given
// is still alive when the dispatch decides to take it back.
const stageDispatchSleepAgent = "dispatch-sleep"

func sleepDispatchServer(t *testing.T) *Server {
	t.Helper()
	return newTestServerCfgWith(t, config.ServerConfig{Token: testToken}, func(cfg *config.Config) {
		p := cfg.Projects["self"]
		p.AllowedAgents = append(p.AllowedAgents, stageDispatchSleepAgent)
		cfg.Projects["self"] = p
		cfg.Agents = map[string]config.AgentConfig{
			stageDispatchSleepAgent: {Type: agent.TypeCLIAgent, Command: testcmd.Path(t), Args: []string{"sleep", "60s"}},
		}
	})
}

func sleepDispatchBody(step, expect string) map[string]any {
	return map[string]any{
		"step": step, "expect": expect, "text": "30s", "to": "job",
		"job": map[string]any{"agent": stageDispatchSleepAgent, "runner": "local", "timeout_sec": 60},
	}
}

// onlyDispatchedJob is the one job the project has after a refused dispatch.
func onlyDispatchedJob(t *testing.T, s *Server) string {
	t.Helper()
	recs, err := s.jobs.Meta().ListJobs(jobstore.ListQuery{Limit: 10})
	if err != nil || len(recs) != 1 {
		t.Fatalf("jobs = %d (%v), want exactly the one the dispatch submitted", len(recs), err)
	}
	return recs[0].ID
}

func waitJobCancelled(t *testing.T, s *Server, id string) {
	t.Helper()
	// Wait returns the terminal snapshot, which never changes afterwards: assert it directly
	// and say what it was, so a failure under load shows how the job really ended.
	final, ok := s.jobs.Wait(id)
	if !ok || final.Status != job.StatusCancelled {
		t.Fatalf("refused dispatch job %s ended %s (error %q, exit %v, found %v), want cancelled", id, final.Status, final.Error, final.ExitCode, ok)
	}
}

// TestStageDispatchStaleAfterSubmitCancelsTheJob: the flow moves on between the dispatch's
// fingerprint check and the link write (here: a level change advances the revision). The link
// write re-checks, the answer is 409 stale, nothing is linked and the submitted job is cancelled.
func TestStageDispatchStaleAfterSubmitCancelsTheJob(t *testing.T) {
	t.Parallel()
	s := sleepDispatchServer(t)
	id := startDispatchFlow(t, s, "feature")
	expect := briefExpect(t, s, id)
	s.afterStageDispatchSubmit = func(workItemID string) {
		if _, err := s.Stages().SetLevel(workItemID, jobstore.StageLevelRemind, "human:test"); err != nil {
			t.Errorf("move the flow: %v", err)
		}
	}

	resp := do(t, s, http.MethodPost, "/v1/work-items/"+id+"/stage/dispatch", testToken, sleepDispatchBody("design", expect))
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("status = %d, want 409 stale", resp.StatusCode)
	}
	resp.Body.Close()
	links, err := s.jobs.Meta().ListWorkLinksRole(id, jobstore.WorkLinkJob)
	if err != nil || len(links) != 0 {
		t.Fatalf("links = %+v (%v), want none", links, err)
	}
	waitJobCancelled(t, s, onlyDispatchedJob(t, s))
}

// TestStageDispatchLinkFailureCancelsTheJob: the job is submitted but the link cannot be
// written (the work item is gone): the job is cancelled rather than left running unlinked, and
// the error says so.
func TestStageDispatchLinkFailureCancelsTheJob(t *testing.T) {
	t.Parallel()
	s := sleepDispatchServer(t)
	id := startDispatchFlow(t, s, "feature")
	s.afterStageDispatchSubmit = func(workItemID string) {
		st, src := jobstore.WorkDropped, jobstore.WorkSourceHuman
		if _, _, err := s.jobs.Meta().UpdateWorkItem(workItemID, jobstore.WorkItemPatch{Status: &st, StatusSource: &src}, 0, "human:test"); err != nil {
			t.Errorf("drop the item: %v", err)
		}
		if err := s.jobs.Meta().DeleteWorkItem(workItemID, "human:test"); err != nil {
			t.Errorf("delete the item: %v", err)
		}
	}

	resp := do(t, s, http.MethodPost, "/v1/work-items/"+id+"/stage/dispatch", testToken, sleepDispatchBody("design", ""))
	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", resp.StatusCode)
	}
	var body struct {
		Detail string `json:"detail"`
	}
	decode(t, resp, &body)
	if !strings.Contains(body.Detail, "cancelled") {
		t.Fatalf("detail = %q, want it to say the job was cancelled", body.Detail)
	}
	waitJobCancelled(t, s, onlyDispatchedJob(t, s))
}
