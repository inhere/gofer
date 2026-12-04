package job

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/inhere/gofer/internal/jobstore"
)

// seedAskPlan makes a plan with one running todo and two jobs attached to it (the
// original run and a resumed one), the shape the repeated-ask count must span.
func seedAskPlan(t *testing.T, s *Service) {
	t.Helper()
	seedChain(t, s, "plan-ask", jobstore.PlanTodo{
		TodoID: "todo-ask", Title: "t", Status: jobstore.TodoDoing, CreatedAt: 1, UpdatedAt: 1,
	})
	for _, id := range []string{"job-ask-1", "job-ask-2"} {
		rec := jobstore.JobRecord{
			ID: id, ProjectKey: "self", Agent: "exec", Runner: builtinLocalRunner, Status: StatusRunning,
			Cwd: ".", ResultDir: filepath.Join(t.TempDir(), id), RequestJSON: `{}`,
			StartedAt: 1, UpdatedAt: 1, TodoID: "todo-ask",
		}
		if err := s.Meta().UpsertJob(rec); err != nil {
			t.Fatalf("seed %s: %v", id, err)
		}
	}
}

func askIn(jobID, key string) AskDecisionInput {
	return AskDecisionInput{PlanID: "plan-ask", Title: "t", Question: "which window?", Key: key, JobID: jobID}
}

// R5: the same key asked three times (across a resumed job) is one card with
// repeat_count 3, the plan is parked once, and a human answer releases it.
func TestRepeatedAskThreeTimesBlocksPlanAndAnswerReleases(t *testing.T) {
	t.Parallel()
	s := newTestService(t, t.TempDir())
	seedAskPlan(t, s)

	first, err := s.AskDecision(askIn("job-ask-1", "deploy-window"))
	if err != nil || first.RepeatCount != 1 {
		t.Fatalf("first ask = %+v, %v; want repeat_count 1", first, err)
	}
	second, err := s.AskDecision(askIn("job-ask-2", "deploy-window"))
	if err != nil || second.ID != first.ID || second.RepeatCount != 2 {
		t.Fatalf("second ask = %+v, %v; want the first card with repeat_count 2", second, err)
	}
	if p, _, _ := s.Meta().GetPlan("plan-ask"); p.Status == jobstore.PlanBlocked {
		t.Fatalf("plan blocked after 2 asks")
	}
	third, err := s.AskDecision(askIn("job-ask-2", "deploy-window"))
	if err != nil || third.ID != first.ID || third.RepeatCount != 3 {
		t.Fatalf("third ask = %+v, %v; want the first card with repeat_count 3", third, err)
	}
	list, _ := s.Meta().ListDecisions("", "plan-ask")
	if len(list) != 1 {
		t.Fatalf("decisions = %d, want 1 card", len(list))
	}
	p, _, _ := s.Meta().GetPlan("plan-ask")
	if p.Status != jobstore.PlanBlocked || p.BlockedTodo != "todo-ask" {
		t.Fatalf("plan = %s/%s, want blocked on todo-ask", p.Status, p.BlockedTodo)
	}
	if td, _, _ := s.Meta().GetTodo("todo-ask"); td.Note == "" {
		t.Fatalf("the todo note carries no reason")
	}
	waitPlanEventCount(t, s, "plan-ask", EventPlanBlocked, 1, 10*time.Second)

	if ok, err := s.Meta().AnswerDecision(first.ID, "tonight", "alice"); err != nil || !ok {
		t.Fatalf("answer = %v, %v", ok, err)
	}
	p, _, _ = s.Meta().GetPlan("plan-ask")
	if p.Status != jobstore.PlanOpen || p.BlockedTodo != "" {
		t.Fatalf("plan after answer = %s/%s, want open", p.Status, p.BlockedTodo)
	}
}

// plan resume is the other way out of the repeated-ask block.
func TestRepeatedAskBlockReleasedByPlanResume(t *testing.T) {
	t.Parallel()
	s := newTestService(t, t.TempDir())
	seedAskPlan(t, s)
	for i := 0; i < 3; i++ {
		if _, err := s.AskDecision(askIn("job-ask-1", "k")); err != nil {
			t.Fatal(err)
		}
	}
	if p, _, _ := s.Meta().GetPlan("plan-ask"); p.Status != jobstore.PlanBlocked {
		t.Fatalf("plan not blocked: %s", p.Status)
	}
	if _, err := s.ResumePlan("plan-ask", "alice"); err != nil {
		t.Fatal(err)
	}
	if p, _, _ := s.Meta().GetPlan("plan-ask"); p.Status != jobstore.PlanOpen {
		t.Fatalf("plan after resume = %s, want open", p.Status)
	}
}

// HR-07: different keys never share a card or a count.
func TestRepeatedAskDifferentKeysNeverMerge(t *testing.T) {
	t.Parallel()
	s := newTestService(t, t.TempDir())
	seedAskPlan(t, s)
	a1, _ := s.AskDecision(askIn("job-ask-1", "key-a"))
	b1, _ := s.AskDecision(askIn("job-ask-1", "key-b"))
	a2, _ := s.AskDecision(askIn("job-ask-1", "key-a"))
	b2, _ := s.AskDecision(askIn("job-ask-1", "key-b"))
	if a1.ID == b1.ID {
		t.Fatalf("different keys share a card %s", a1.ID)
	}
	if a2.ID != a1.ID || b2.ID != b1.ID || a2.RepeatCount != 2 || b2.RepeatCount != 2 {
		t.Fatalf("a2=%+v b2=%+v; want each key counted on its own card", a2, b2)
	}
	if list, _ := s.Meta().ListDecisions("", "plan-ask"); len(list) != 2 {
		t.Fatalf("decisions = %d, want 2", len(list))
	}
	// 3 asks spread over two keys must not park the plan.
	if p, _, _ := s.Meta().GetPlan("plan-ask"); p.Status == jobstore.PlanBlocked {
		t.Fatalf("plan blocked by mixed keys")
	}
}

// No key: every ask is its own card, as before.
func TestAskWithoutKeyUnchanged(t *testing.T) {
	t.Parallel()
	s := newTestService(t, t.TempDir())
	seedAskPlan(t, s)
	x, _ := s.AskDecision(askIn("job-ask-1", ""))
	y, _ := s.AskDecision(askIn("job-ask-1", ""))
	if x.ID == y.ID || x.RepeatCount != 0 || y.RepeatCount != 0 {
		t.Fatalf("keyless asks folded: %+v %+v", x, y)
	}
}

// A repeat shortly after the answer folds into the answered card; the agent reads
// the same answer instead of raising a new card.
func TestRepeatedAskAfterAnswerFoldsIntoAnsweredCard(t *testing.T) {
	t.Parallel()
	s := newTestService(t, t.TempDir())
	seedAskPlan(t, s)
	first, _ := s.AskDecision(askIn("job-ask-1", "k"))
	if ok, err := s.Meta().AnswerDecision(first.ID, "yes", "alice"); err != nil || !ok {
		t.Fatal(ok, err)
	}
	again, err := s.AskDecision(askIn("job-ask-2", "k"))
	if err != nil || again.ID != first.ID || again.State != jobstore.DecisionAnswered || again.RepeatCount != 2 {
		t.Fatalf("again = %+v, %v", again, err)
	}
}
