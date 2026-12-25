package job

import (
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/jobstore"
)

// revisionFixture seeds p (done) <- t (done) <- s (pending, assigned "ok", so a premature
// release would start a job). Only s is assigned: the replacements inherit t's empty
// assignee, so nothing in these tests runs.
func revisionFixture(t *testing.T) *Service {
	t.Helper()
	s := newChainService(t, t.TempDir())
	p := chainTodo("rv-p", "P", "")
	p.Status = jobstore.TodoDone
	tt := chainTodo("rv-t", "T", "", "rv-p")
	tt.Status = jobstore.TodoDone
	tt.JobID = "job-rv-t"
	seedChain(t, s, "plan-rv", p, tt, chainTodo("rv-s", "S", "ok", "rv-t"))
	return s
}

func revTodoOf(t *testing.T, s *Service, id string) jobstore.PlanTodo {
	t.Helper()
	td, ok, err := s.Meta().GetTodo(id)
	if err != nil || !ok {
		t.Fatalf("get todo %s: ok=%v err=%v", id, ok, err)
	}
	return td
}

// R1: a done todo sent back with two replacements becomes revision and the chain reads
// T -> a -> b -> its old successor.
func TestRejectTodoWithTwoReplacesChainsThemInPlace(t *testing.T) {
	t.Parallel()
	s := revisionFixture(t)
	res, err := s.RejectTodo("rv-t", "  tests missing  ", []TodoSpec{{Title: "fix a"}, {Title: "fix b", Model: "m2"}}, "tester")
	if err != nil {
		t.Fatalf("RejectTodo: %v", err)
	}
	if len(res.NewIDs) != 2 || len(res.Successors) != 1 || res.Successors[0] != "rv-s" {
		t.Fatalf("result = %+v", res)
	}
	// Replacements mint their ids on the shared short object shape (todo-<yymmddHHMM>-<6 hex>).
	shortTodoID := regexp.MustCompile(`^todo-[0-9]{10}-[0-9a-f]{6}$`)
	for _, id := range res.NewIDs {
		if !shortTodoID.MatchString(id) {
			t.Fatalf("replacement todo id = %q, want todo-<10 digits>-<6 hex> (short ids)", id)
		}
	}
	orig := revTodoOf(t, s, "rv-t")
	if orig.Status != jobstore.TodoRevision || orig.JobID != "job-rv-t" {
		t.Fatalf("original = %s job %q, want revision keeping its job", orig.Status, orig.JobID)
	}
	if !strings.Contains(orig.Note, "被打回：tests missing，由 "+res.NewIDs[0]+", "+res.NewIDs[1]+" 接替") {
		t.Errorf("original note lacks the audit line: %q", orig.Note)
	}
	a, b := revTodoOf(t, s, res.NewIDs[0]), revTodoOf(t, s, res.NewIDs[1])
	if strings.Join(a.After, ",") != "rv-p" || strings.Join(b.After, ",") != a.TodoID {
		t.Fatalf("chain deps: a=%v b=%v", a.After, b.After)
	}
	if b.Model != "m2" || a.Revises != "rv-t" || a.ReviseReason != "tests missing" {
		t.Errorf("replacement fields: a=%+v b=%+v", a, b)
	}
	succ := revTodoOf(t, s, "rv-s")
	if strings.Join(succ.After, ",") != b.TodoID {
		t.Fatalf("successor waits for %v, want the chain tail %s", succ.After, b.TodoID)
	}
	// The old successor was NOT released by the send-back (HR-02): it still waits.
	if succ.Status != jobstore.TodoPending {
		t.Fatalf("successor status = %s, want pending", succ.Status)
	}
}

// No replaces: one copy of the item takes its place, titled 「（返工）」, with the reason.
func TestRejectTodoWithoutReplacesCopiesTheItem(t *testing.T) {
	t.Parallel()
	s := revisionFixture(t)
	res, err := s.RejectTodo("rv-t", "redo it", nil, "tester")
	if err != nil {
		t.Fatalf("RejectTodo: %v", err)
	}
	if len(res.NewIDs) != 1 {
		t.Fatalf("new ids = %v", res.NewIDs)
	}
	n := revTodoOf(t, s, res.NewIDs[0])
	if n.Title != "T（返工）" || strings.Join(n.After, ",") != "rv-p" || !strings.Contains(n.Note, "redo it") {
		t.Fatalf("copy = %+v", n)
	}
	if got := revTodoOf(t, s, "rv-s").After; strings.Join(got, ",") != n.TodoID {
		t.Fatalf("successor waits for %v", got)
	}
}

func TestRejectTodoRequiresANote(t *testing.T) {
	t.Parallel()
	s := revisionFixture(t)
	if _, err := s.RejectTodo("rv-t", "  ", nil, "tester"); !errors.Is(err, ErrRejectTodoNoteRequired) {
		t.Fatalf("err = %v", err)
	}
	if _, err := s.RejectTodo("rv-nope", "x", nil, "tester"); !errors.Is(err, ErrRejectTodoNotFound) {
		t.Fatalf("unknown todo err = %v", err)
	}
	if revTodoOf(t, s, "rv-t").Status != jobstore.TodoDone {
		t.Fatal("a refused request wrote")
	}
}

// HR-01: a successor that already started stops the send-back; nothing is rewritten.
func TestRejectTodoRefusesWhenASuccessorStarted(t *testing.T) {
	t.Parallel()
	s := revisionFixture(t)
	if _, err := s.Meta().UpdateTodoStatus("rv-s", jobstore.TodoDoing, nil); err != nil {
		t.Fatal(err)
	}
	_, err := s.RejectTodo("rv-t", "late", []TodoSpec{{Title: "x"}}, "tester")
	if !errors.Is(err, jobstore.ErrTodoRevisionStarted) || !strings.Contains(err.Error(), "rv-s (doing)") {
		t.Fatalf("err = %v", err)
	}
	if revTodoOf(t, s, "rv-t").Status != jobstore.TodoDone {
		t.Fatal("original changed")
	}
	if got := revTodoOf(t, s, "rv-s").After; strings.Join(got, ",") != "rv-t" {
		t.Fatalf("successor rewritten: %v", got)
	}
	todos, _ := s.Meta().ListTodosByPlan("plan-rv")
	if len(todos) != 3 {
		t.Fatalf("todos = %d, want 3 (nothing inserted)", len(todos))
	}
}

// A doing item can be sent back; one already sent back cannot, and neither can a pending one.
func TestRejectTodoStatusRules(t *testing.T) {
	t.Parallel()
	s := revisionFixture(t)
	if _, err := s.Meta().UpdateTodoStatus("rv-t", jobstore.TodoDoing, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RejectTodo("rv-t", "wrong approach", nil, "tester"); err != nil {
		t.Fatalf("doing todo: %v", err)
	}
	if _, err := s.RejectTodo("rv-t", "again", nil, "tester"); !errors.Is(err, jobstore.ErrTodoRevisionTerminal) {
		t.Fatalf("second reject err = %v", err)
	}
	if _, err := s.RejectTodo("rv-s", "x", nil, "tester"); !errors.Is(err, jobstore.ErrTodoRevisionStatus) {
		t.Fatalf("pending todo err = %v", err)
	}
}

// A ROOT item (no predecessors) that was already running has to keep running: the chain
// never starts a root by itself, so the send-back starts the replacement itself. Without
// this the item would come back as an idle `pending` row nobody was told to run.
func TestRejectTodoStartsAReplacementRoot(t *testing.T) {
	t.Parallel()
	s := newChainService(t, t.TempDir())
	root := chainTodo("rv-root", "R", "ok")
	root.Status = jobstore.TodoDone
	seedChain(t, s, "plan-rv-root", root)

	res, err := s.RejectTodo("rv-root", "wrong base", nil, "tester")
	if err != nil {
		t.Fatalf("RejectTodo: %v", err)
	}
	if len(res.NewIDs) != 1 {
		t.Fatalf("new ids = %v", res.NewIDs)
	}
	waitTodoStatus(t, s, res.NewIDs[0], jobstore.TodoDone, 10*time.Second)
	if got := revTodoOf(t, s, res.NewIDs[0]).JobID; got == "" {
		t.Fatal("the replacement root ran no job")
	}
}

// A root WITHOUT an assignee stays parked: the send-back must not invent an assignee.
func TestRejectTodoLeavesAnUnassignedRootPending(t *testing.T) {
	t.Parallel()
	s := newChainService(t, t.TempDir())
	root := chainTodo("rv-root2", "R2", "")
	root.Status = jobstore.TodoDone
	seedChain(t, s, "plan-rv-root2", root)

	res, err := s.RejectTodo("rv-root2", "wrong base", nil, "tester")
	if err != nil {
		t.Fatalf("RejectTodo: %v", err)
	}
	if st := revTodoOf(t, s, res.NewIDs[0]).Status; st != jobstore.TodoPending {
		t.Fatalf("replacement status = %s, want pending", st)
	}
}

// A finished plan has work again once an item is sent back.
func TestRejectTodoReopensADonePlan(t *testing.T) {
	t.Parallel()
	s := revisionFixture(t)
	none := ""
	if _, err := s.Meta().UpdateTodoPatch("rv-s", jobstore.TodoPatch{Assignee: &none}); err != nil {
		t.Fatal(err) // unassigned: the replacement must not start a job in this test
	}
	if _, err := s.Meta().UpdateTodoStatus("rv-s", jobstore.TodoDone, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.Meta().SetPlanStatus("plan-rv", jobstore.PlanDone, -1); err != nil {
		t.Fatal(err)
	}
	// s is done, so t cannot be sent back (HR-01); make s the one that is sent back instead.
	if _, err := s.RejectTodo("rv-s", "no", []TodoSpec{{Title: "again"}}, "tester"); err != nil {
		t.Fatalf("RejectTodo: %v", err)
	}
	if p, _, _ := s.Meta().GetPlan("plan-rv"); p.Status != jobstore.PlanOpen {
		t.Fatalf("plan status = %s, want open", p.Status)
	}
}

// HR-02: a revision item never satisfies a dependency, and does not hold a plan open.
func TestRevisionIsNotDoneForDependenciesButDoesNotBlockCompletion(t *testing.T) {
	t.Parallel()
	rev := jobstore.PlanTodo{TodoID: "r", Status: jobstore.TodoRevision}
	done := jobstore.PlanTodo{TodoID: "d", Status: jobstore.TodoDone}
	succ := jobstore.PlanTodo{TodoID: "s", After: []string{"r"}}
	byID := todosByID([]jobstore.PlanTodo{rev, done, succ})
	if depsSatisfied(succ, byID) {
		t.Fatal("HR-02: a successor of a revision todo was released")
	}
	if !depsSatisfied(jobstore.PlanTodo{TodoID: "x", After: []string{"d"}}, byID) {
		t.Fatal("a done dependency must satisfy")
	}
	if !todosFinished([]jobstore.PlanTodo{rev, done}) {
		t.Error("a sent-back item must not hold the plan open")
	}
	if todosFinished([]jobstore.PlanTodo{rev, done, succ}) {
		t.Error("an unfinished item must still hold it open")
	}
}

// The replacement's task book says why it exists and where the previous result is.
func TestRevisedTodoHandoffNamesTheReasonAndTheOldJob(t *testing.T) {
	t.Parallel()
	s := revisionFixture(t)
	res, err := s.RejectTodo("rv-t", "missing tests", nil, "tester")
	if err != nil {
		t.Fatal(err)
	}
	n := revTodoOf(t, s, res.NewIDs[0])
	zh := s.todoHandoffSection(i18n.ZhCN, n)
	if !strings.Contains(zh, "上一版被打回：missing tests，结果见 job-rv-t") {
		t.Errorf("zh hand-off:\n%s", zh)
	}
	en := s.todoHandoffSection(i18n.EN, n)
	if !strings.Contains(en, "Previous version sent back: missing tests; its result is in job-rv-t") {
		t.Errorf("en hand-off:\n%s", en)
	}
}

// The review card's fingerprint goes stale when the job's result changes under it.
func TestReviewFingerprintGoesStaleWhenTheResultChanges(t *testing.T) {
	t.Parallel()
	s := newChainService(t, t.TempDir())
	rec := jobstore.JobRecord{ID: "job-fp", ProjectKey: "self", Agent: "ok", Runner: "local",
		Status: StatusNeedsReview, UpdatedAt: 7, WorktreeBranch: "gofer/job-fp",
		CommitsJSON: `[{"sha":"aaa111","subject":"one"}]`, ResultDecision: "pass", ResultReason: "ok"}
	if err := s.Meta().UpsertJob(rec); err != nil {
		t.Fatal(err)
	}
	stored, _, err := s.Meta().GetJob("job-fp") // the store stamps its own update time
	if err != nil {
		t.Fatal(err)
	}
	fp := jobstore.JobReviewFingerprint(stored)
	if err := s.checkJobFingerprint("job-fp", fp); err != nil {
		t.Fatalf("current fingerprint refused: %v", err)
	}
	// Someone pushed another commit; status and updated_at did not move.
	stored.CommitsJSON = `[{"sha":"bbb222","subject":"two"},{"sha":"aaa111","subject":"one"}]`
	if err := s.Meta().UpsertJob(stored); err != nil {
		t.Fatal(err)
	}
	if err := s.checkJobFingerprint("job-fp", fp); !errors.Is(err, jobstore.ErrStaleCard) {
		t.Fatalf("err = %v, want ErrStaleCard", err)
	}
}
