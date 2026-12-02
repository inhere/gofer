package stage

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inhere/gofer/internal/jobstore"
)

// docCacheExpire moves the fixture clock past autoLinkTTL, so the next gate evaluation runs the
// document scan again (the answer is cached for a while: a view of a flow must not run git).
func (f *fix) docCacheExpire() {
	for i := 0; i < 4; i++ {
		f.tick()
	}
}

// docLinks is the flow's doc links of one role, as the store holds them.
func (f *fix) docLinks(id, role string) []string {
	f.t.Helper()
	links, err := f.store.ListWorkLinksRole(id, jobstore.WorkLinkDoc)
	if err != nil {
		f.t.Fatal(err)
	}
	var out []string
	for _, l := range links {
		if l.Role == role {
			out = append(out, l.Ref)
		}
	}
	return out
}

// autoLinkJournal reports whether the flow's journal holds the auto link of doc (/ system:stage).
func (f *fix) autoLinkJournal(id, doc string) bool {
	f.t.Helper()
	lines, err := f.store.ListWorkJournal(id, 100, 0)
	if err != nil {
		f.t.Fatal(err)
	}
	for _, l := range lines {
		if l.By == AutoLinkBy && strings.Contains(l.Text, doc) {
			return true
		}
	}
	return false
}

// A flow at its design step with no design doc linked finds the committed design doc that names
// its issue in the header, links it itself and records who did it; the gate then passes.
func TestDesignGateAutoLinksTheCommittedDesignDoc(t *testing.T) {
	f := newFix(t)
	f.commit("README.md", "readme\n")
	f.commit("docs/design/2026-01-01-x-design.md", "# x\n> issue: gofer-1\n\nthe design\n")
	id := f.item(TemplateFeature)

	g := f.gate(id)
	if !g.OK || g.NeedsHuman || len(g.Missing) != 0 {
		t.Fatalf("the committed design doc must pass the gate: %+v", g)
	}
	if got := f.docLinks(id, jobstore.WorkDocRoleDesign); len(got) != 1 || got[0] != "docs/design/2026-01-01-x-design.md" {
		t.Fatalf("design links = %v", got)
	}
	if !f.autoLinkJournal(id, "docs/design/2026-01-01-x-design.md") {
		t.Fatal("the auto link must be recorded in the journal by system:stage")
	}
}

// Only a COMMITTED document counts: a draft in the working tree is not a link (the gate's own
// rule), and the flow's gate then says what is missing — exactly as before.
func TestDesignGateDoesNotAutoLinkAnUncommittedDoc(t *testing.T) {
	f := newFix(t)
	f.commit("README.md", "readme\n")
	id := f.item(TemplateFeature)
	p := filepath.Join(f.repo, "docs", "design", "draft.md")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("# draft\n> issue: gofer-1\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	g := f.gate(id)
	if g.OK || !missingHas(g, "design doc") {
		t.Fatalf("an uncommitted draft must not be linked: %+v", g)
	}
	if got := f.docLinks(id, jobstore.WorkDocRoleDesign); len(got) != 0 {
		t.Fatalf("design links = %v", got)
	}
}

// An existing doc link of the role is never replaced, whatever the repository holds (the gate
// reports about the linked document, as it did before the scan existed).
func TestDesignGateKeepsAnExistingDocLink(t *testing.T) {
	f := newFix(t)
	f.commit("README.md", "readme\n")
	id := f.item(TemplateFeature)
	// The flow starts before the other document exists: only the one linked here is its doc.
	f.commit("docs/design/other.md", "# other\n> issue: gofer-1\n")
	f.link(id, jobstore.WorkLinkDoc, "docs/design/mine.md", jobstore.WorkDocRoleDesign)

	g := f.gate(id)
	if g.OK || !missingHas(g, "docs/design/mine.md", "not committed") {
		t.Fatalf("the gate must judge the linked doc: %+v", g)
	}
	if got := f.docLinks(id, jobstore.WorkDocRoleDesign); len(got) != 1 || got[0] != "docs/design/mine.md" {
		t.Fatalf("design links = %v", got)
	}
}

// The plan step's plan doc is found the same way (docs/plans), and with the plan plus its todo
// linked the gate passes.
func TestPlanGateAutoLinksTheCommittedPlanDoc(t *testing.T) {
	f := newFix(t)
	f.commit("README.md", "readme\n")
	f.commit("docs/plans/2026-01-01-x-plan.md", "# plan\n> issue: gofer-1\n")
	f.commit("docs/design/2026-01-02-x-design.md", "# x\n> issue: gofer-1\n")
	id := f.item(TemplateFeature)
	f.stageAt(id, StepDesign)
	if _, err := f.svc.Done(id, "session:s-1"); err != nil { // design -> review, the doc was linked
		t.Fatal(err)
	}
	f.stageAt(id, StepPlan)
	if err := f.store.InsertPlan(jobstore.Plan{PlanID: "plan-00001", Title: "t", ProjectKey: "p"}); err != nil {
		t.Fatal(err)
	}
	f.link(id, jobstore.WorkLinkPlan, "plan-00001", "")
	if err := f.store.InsertTodo(jobstore.PlanTodo{TodoID: "todo-0001", PlanID: "plan-00001", Title: "a", Status: jobstore.TodoPending}); err != nil {
		t.Fatal(err)
	}

	g := f.gate(id)
	if !g.OK {
		t.Fatalf("the committed plan doc must pass the gate: %+v", g)
	}
	if got := f.docLinks(id, jobstore.WorkDocRolePlan); len(got) != 1 || got[0] != "docs/plans/2026-01-01-x-plan.md" {
		t.Fatalf("plan links = %v", got)
	}
	if !f.autoLinkJournal(id, "docs/plans/2026-01-01-x-plan.md") {
		t.Fatal("the plan link must be recorded in the journal")
	}
}

// Of several candidates the most recently committed one wins, and a document that names another
// issue is not a candidate at all.
func TestAutoLinkPicksTheNewestMatchingDoc(t *testing.T) {
	f := newFix(t)
	f.commit("docs/design/old.md", "# old\n> issue: gofer-1\n")
	f.commit("docs/design/other.md", "# other\n> issue: gofer-999\n")
	f.commit("docs/design/new.md", "# new\n> issue: gofer-1\n")
	id := f.item(TemplateFeature)

	if g := f.gate(id); !g.OK {
		t.Fatalf("gate: %+v", g)
	}
	if got := f.docLinks(id, jobstore.WorkDocRoleDesign); len(got) != 1 || got[0] != "docs/design/new.md" {
		t.Fatalf("design links = %v", got)
	}
}

// In a nested repository of the project (the flow names none) the document is found too, and the
// link carries the project-root-relative path the gate expects.
func TestAutoLinkFindsANestedRepositoryDoc(t *testing.T) {
	f := newFix(t)
	f.commit("README.md", "readme\n")
	sub := filepath.Join(f.repo, "nested")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	gitIn(t, sub, "init", "-q", "-b", "main")
	gitIn(t, sub, "add", "-A")
	if err := os.MkdirAll(filepath.Join(sub, "docs", "design"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "docs", "design", "n.md"), []byte("# n\n> issue: gofer-1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, sub, "add", "-A")
	gitIn(t, sub, "commit", "-q", "-m", "n")

	id := f.item(TemplateFeature)
	if g := f.gate(id); !g.OK {
		t.Fatalf("gate: %+v", g)
	}
	if got := f.docLinks(id, jobstore.WorkDocRoleDesign); len(got) != 1 || got[0] != "nested/docs/design/n.md" {
		t.Fatalf("design links = %v", got)
	}
}
