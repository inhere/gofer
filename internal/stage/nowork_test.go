package stage

import (
	"strings"
	"testing"

	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/stage/note"
)

// A session whose work item just ended is told once that it is on no work item now; the marker the
// item's final write left is consumed by the first turn that reads it, and nothing is created.
func TestTheNoWorkHintIsSaidOnceAndCreatesNothing(t *testing.T) {
	f := newFix(t)
	if _, err := f.store.UpsertAgentSession(jobstore.AgentSession{SessionID: "s-1", Agent: "claude", ProjectKey: "p", Cwd: f.repo}); err != nil {
		t.Fatal(err)
	}
	// An item that ends leaves the marker (the detach itself is the store's, see jobstore).
	if err := f.store.SetWorkKV(jobstore.WorkNoWorkHintKey("s-1"), "w-old"); err != nil {
		t.Fatal(err)
	}
	b := f.svc.BriefForTurn("s-1", "p", f.repo)
	if b == nil || !b.NoWork || b.InFlow() {
		t.Fatalf("brief = %+v", b)
	}
	line := f.svc.TurnNote(i18n.ZhCN, "s-1")
	if line != "" {
		t.Fatalf("a session on no work item has no flow line: %q", line)
	}
	if got := stagenote.NoWorkLine(i18n.ZhCN); !strings.Contains(got, "当前没有工作项") || !strings.Contains(got, "gofer stage start") {
		t.Fatalf("the line = %q", got)
	}
	// The line the hook injects says it, and says how new work starts.
	if b := f.svc.BriefForTurn("s-1", "p", f.repo); b == nil || b.NoWork {
		t.Fatalf("the hint must be said once: %+v", b)
	}
	if n, err := f.store.GetWorkKV(jobstore.WorkNoWorkHintKey("s-1")); err != nil || n != "" {
		t.Fatalf("marker = %q %v", n, err)
	}
	items, err := f.store.ListWorkItems(jobstore.WorkListOpts{})
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 0 {
		t.Fatalf("the hint must not create a work item: %+v", items)
	}
}

// The web reading a session must not use the hint up: only the answer a hook reads consumes it.
func TestReadingASessionDoesNotUseTheNoWorkHint(t *testing.T) {
	f := newFix(t)
	if _, err := f.store.UpsertAgentSession(jobstore.AgentSession{SessionID: "s-2", Agent: "claude", ProjectKey: "p", Cwd: f.repo}); err != nil {
		t.Fatal(err)
	}
	if err := f.store.SetWorkKV(jobstore.WorkNoWorkHintKey("s-2"), "w-old"); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		b := f.svc.BriefForSession("s-2", "p")
		if b == nil || b.NoWork || !b.Enabled {
			t.Fatalf("a session view carries no hint: %+v", b)
		}
	}
	if b := f.svc.BriefForTurn("s-2", "p", f.repo); b == nil || !b.NoWork {
		t.Fatalf("the turn answer still carries it: %+v", b)
	}
}

// A session that flows again before reading the hint gets its step instead: the stale marker is
// consumed rather than sitting there to surprise it later.
func TestAFlowOutranksTheNoWorkHint(t *testing.T) {
	f := newFix(t)
	if _, err := f.store.UpsertAgentSession(jobstore.AgentSession{SessionID: "s-3", Agent: "claude", ProjectKey: "p", Cwd: f.repo}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Start(StartInput{Issue: "gofer-9", Template: TemplateSmall, ProjectKey: "p", SessionID: "s-3", By: "session:s-3"}); err != nil {
		t.Fatal(err)
	}
	b := f.svc.BriefForTurn("s-3", "p", f.repo)
	if b == nil || !b.InFlow() || b.NoWork {
		t.Fatalf("brief = %+v", b)
	}
	if line := f.svc.TurnNote(i18n.ZhCN, "s-3"); !strings.Contains(line, "gofer stage done") {
		t.Fatalf("turn note = %q", line)
	}
}
