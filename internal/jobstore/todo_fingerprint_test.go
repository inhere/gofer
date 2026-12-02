package jobstore

import (
	"errors"
	"sync"
	"testing"
)

func TestUpdateTodoStatusIfChecksTheFingerprint(t *testing.T) {
	st := openTest(t)
	if err := st.InsertPlan(Plan{PlanID: "p1", Status: PlanOpen}); err != nil {
		t.Fatal(err)
	}
	if err := st.InsertTodo(PlanTodo{TodoID: "t1", PlanID: "p1", Title: "x", Status: TodoDoing, JobID: "j1"}); err != nil {
		t.Fatal(err)
	}
	cur, _, _ := st.GetTodo("t1")
	fp := TodoFingerprint(cur)

	if _, err := st.UpdateTodoStatusIf("t1", TodoDone, nil, "doing|other|1"); !errors.Is(err, ErrTodoStale) {
		t.Fatalf("stale fingerprint: %v, want ErrTodoStale", err)
	}
	if got, _, _ := st.GetTodo("t1"); got.Status != TodoDoing {
		t.Fatalf("a refused write changed the todo: %+v", got)
	}

	// Two writers holding the same view: exactly one lands.
	var wg sync.WaitGroup
	errs := make([]error, 2)
	targets := []string{TodoDone, TodoSkipped}
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = st.UpdateTodoStatusIf("t1", targets[i], nil, fp)
		}()
	}
	wg.Wait()
	// The update time has second granularity: the loser is refused because the status moved
	// off `doing`, which the fingerprint carries.
	ok := 0
	for _, e := range errs {
		if e == nil {
			ok++
		} else if !errors.Is(e, ErrTodoStale) {
			t.Fatalf("unexpected: %v", e)
		}
	}
	if ok != 1 {
		t.Fatalf("%d writers succeeded (%v), want 1", ok, errs)
	}

	// No expect: unconditional, as before.
	if _, err := st.UpdateTodoStatusIf("t1", TodoReady, nil, ""); err != nil {
		t.Fatal(err)
	}
}
