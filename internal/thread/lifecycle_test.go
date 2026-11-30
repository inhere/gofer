package thread

import (
	"strings"
	"testing"
	"time"

	"github.com/inhere/gofer/internal/jobstore"
)

func (r *rig) journalText(workItem string) string {
	r.t.Helper()
	j, err := r.store.ListWorkJournal(workItem, 100, 0)
	if err != nil {
		r.t.Fatal(err)
	}
	var b strings.Builder
	for _, e := range j {
		b.WriteString(e.Text + "\n")
	}
	return b.String()
}

func (r *rig) threadWithItem() jobstore.Thread {
	r.t.Helper()
	th := r.thread(jobstore.ThreadOwnerJob)
	w, err := r.store.CreateWorkItem(jobstore.WorkItemInput{Title: "t", ProjectKey: "demo", Source: jobstore.WorkOriginAuto})
	if err != nil {
		r.t.Fatal(err)
	}
	if err := r.store.UpdateThreadWorkItem(th.ID, w.ID); err != nil {
		r.t.Fatal(err)
	}
	th.WorkItemID = w.ID
	return th
}

func (r *rig) state(id string) string {
	r.t.Helper()
	th, _, _ := r.store.GetThread(id)
	return th.State
}

func TestThreadGoesIdleThenClosedAndReopens(t *testing.T) {
	r := newRig(t, Params{MergeWindowSec: -1, IdleCloseHours: 24})
	th := r.threadWithItem()
	r.enqueue(th, "first")
	if r.host.submitCount() != 1 {
		t.Fatal("first event not dispatched")
	}
	r.finish("j1")
	r.sch.SweepIdle()
	if got := r.state(th.ID); got != jobstore.ThreadOpen {
		t.Fatalf("fresh thread state = %s", got)
	}
	r.clock.Advance(23 * time.Hour)
	r.sch.SweepIdle()
	if got := r.state(th.ID); got != jobstore.ThreadOpen {
		t.Fatalf("23h: state = %s", got)
	}
	r.clock.Advance(2 * time.Hour)
	r.sch.SweepIdle()
	if got := r.state(th.ID); got != jobstore.ThreadIdle {
		t.Fatalf("25h: state = %s", got)
	}
	r.clock.Advance(24 * time.Hour)
	r.sch.SweepIdle()
	if got := r.state(th.ID); got != jobstore.ThreadClosed {
		t.Fatalf("49h: state = %s", got)
	}
	if !strings.Contains(r.journalText(th.WorkItemID), "关闭") {
		t.Fatalf("journal lacks the close note:\n%s", r.journalText(th.WorkItemID))
	}
	// A new event reopens the closed thread, leaves a journal line and dispatches again.
	r.enqueue(th, "again")
	if got := r.state(th.ID); got != jobstore.ThreadOpen {
		t.Fatalf("after event: state = %s", got)
	}
	if !strings.Contains(r.journalText(th.WorkItemID), "重新打开") {
		t.Fatalf("journal lacks the reopen note:\n%s", r.journalText(th.WorkItemID))
	}
	if r.host.submitCount() != 2 {
		t.Fatalf("reopened thread did not dispatch: %d", r.host.submitCount())
	}
}

func TestThreadWithInflightWorkIsNotIdled(t *testing.T) {
	r := newRig(t, Params{MergeWindowSec: -1, IdleCloseHours: 24})
	th := r.thread(jobstore.ThreadOwnerJob)
	r.enqueue(th, "running")
	if r.host.submitCount() != 1 {
		t.Fatal("not dispatched")
	}
	r.clock.Advance(100 * time.Hour)
	r.sch.SweepIdle()
	if got := r.state(th.ID); got != jobstore.ThreadOpen {
		t.Fatalf("state = %s, want open while a batch is in flight", got)
	}
}
