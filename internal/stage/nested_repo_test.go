package stage

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/inhere/gofer/internal/jobstore"
)

// nestedWorld is a project root that is a git repository whose sub-directory "inner/proj" is
// another, independent repository the outer one does not track.
type nestedWorld struct {
	*fix
	inner string
}

func newNestedWorld(t *testing.T) *nestedWorld {
	f := newFix(t)
	w := &nestedWorld{fix: f, inner: filepath.Join(f.repo, "inner", "proj")}
	f.commit(".gitignore", "inner/\n")
	if err := os.MkdirAll(w.inner, 0o755); err != nil {
		t.Fatal(err)
	}
	gitIn(t, w.inner, "init", "-q", "-b", "main")
	return w
}

func (w *nestedWorld) commitInner(rel, content string) string {
	w.t.Helper()
	p := filepath.Join(w.inner, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		w.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		w.t.Fatal(err)
	}
	gitIn(w.t, w.inner, "add", "-A")
	gitIn(w.t, w.inner, "commit", "-q", "-m", "c "+rel)
	return gitIn(w.t, w.inner, "rev-parse", "HEAD")
}

func TestDesignGateNestedRepo(t *testing.T) {
	w := newNestedWorld(t)
	id := w.item(TemplateFeature)
	const doc = "inner/proj/docs/design/x.md"
	w.link(id, jobstore.WorkLinkDoc, doc, jobstore.WorkDocRoleDesign)

	// Written but not committed in the inner repository: still a failure, not a needs_human.
	w.commitInner("README.md", "r\n") // gives the inner repo a HEAD
	p := filepath.Join(w.inner, "docs", "design", "x.md")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("# x\ngofer-1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	g := w.gate(id)
	if g.OK || g.NeedsHuman || !missingHas(g, doc, "not committed") {
		t.Fatalf("uncommitted nested doc: %+v", g)
	}

	// The issue id missing from the committed doc is reported like in the outer repository.
	w.commitInner("docs/design/x.md", lines(25, "gofer-1\n"))
	if g := w.gate(id); g.OK || !missingHas(g, "must name the issue") {
		t.Fatalf("issue id past line 20: %+v", g)
	}

	// Committed in the inner repository only: the gate passes.
	w.commitInner("docs/design/x.md", "# d\n> issue: gofer-1\n")
	if g := w.gate(id); !g.OK || g.NeedsHuman {
		t.Fatalf("committed in the inner repository: %+v", g)
	}
}

func TestPlanDocGateNestedRepo(t *testing.T) {
	w := newNestedWorld(t)
	id := w.item(TemplateFeature)
	if err := w.store.InsertPlan(jobstore.Plan{PlanID: "plan-00001", Title: "t", ProjectKey: "p"}); err != nil {
		t.Fatal(err)
	}
	if err := w.store.InsertTodo(jobstore.PlanTodo{TodoID: "todo-0001", PlanID: "plan-00001", Title: "a", Status: jobstore.TodoPending}); err != nil {
		t.Fatal(err)
	}
	w.link(id, jobstore.WorkLinkPlan, "plan-00001", "")
	w.link(id, jobstore.WorkLinkDoc, "inner/proj/docs/plans/p.md", jobstore.WorkDocRolePlan)
	w.stageAt(id, StepPlan)

	w.commitInner("README.md", "r\n")
	if g := w.gate(id); g.OK || g.NeedsHuman || !missingHas(g, "plan doc", "not committed") {
		t.Fatalf("uncommitted nested plan doc: %+v", g)
	}
	w.commitInner("docs/plans/p.md", "plan\n")
	if g := w.gate(id); !g.OK {
		t.Fatalf("committed nested plan doc: %+v", g)
	}
}

// The code repository of the flow: --repo wins, else the nested repository of the first doc,
// else the project root.
func TestCodeRepoExplicitAndInferred(t *testing.T) {
	w := newNestedWorld(t)

	v, err := w.svc.Start(StartInput{Issue: "gofer-1", Template: TemplateFeature, ProjectKey: "p", Title: "t", By: "human:a", Repo: "inner/proj"})
	if err != nil {
		t.Fatal(err)
	}
	if v.Repo != "inner/proj" {
		t.Fatalf("explicit repo not shown: %+v", v)
	}
	if _, err := w.svc.Start(StartInput{WorkItemID: v.WorkItemID, Template: TemplateFeature, Repo: "../escape"}); err == nil {
		t.Fatal("a repo outside the project root must be refused")
	}

	// Inferred: no --repo, the design doc sits in the nested repository.
	w2 := newNestedWorld(t)
	id := w2.item(TemplateFeature)
	st, err := w2.svc.Status(id)
	if err != nil || st.Repo != "" {
		t.Fatalf("no nested doc yet: %+v %v", st, err)
	}
	w2.link(id, jobstore.WorkLinkDoc, "inner/proj/docs/design/x.md", jobstore.WorkDocRoleDesign)
	if st, err := w2.svc.Status(id); err != nil || st.Repo != "inner/proj" {
		t.Fatalf("inferred repo: %+v %v", st, err)
	}
	// A doc in the outer repository does not make the flow nested.
	w3 := newNestedWorld(t)
	id3 := w3.item(TemplateFeature)
	w3.link(id3, jobstore.WorkLinkDoc, "docs/design/x.md", jobstore.WorkDocRoleDesign)
	if st, _ := w3.svc.Status(id3); st.Repo != "" {
		t.Fatalf("outer doc: %+v", st)
	}
}

// Doing finishes on the inner repository's HEAD and the verify gate compares commits there.
func TestVerifyGateNestedRepo(t *testing.T) {
	for _, mode := range []string{"explicit", "inferred"} {
		t.Run(mode, func(t *testing.T) {
			w := newNestedWorld(t)
			w.commit("a.txt", "outer\n")
			c0 := w.commitInner("a.txt", "0\n")
			in := StartInput{Issue: "gofer-1", Template: TemplateSmall, ProjectKey: "p", Title: "t", By: "human:a"}
			if mode == "explicit" {
				in.Repo = "inner/proj"
			}
			v, err := w.svc.Start(in)
			if err != nil {
				t.Fatal(err)
			}
			id := v.WorkItemID
			if mode == "inferred" {
				w.link(id, jobstore.WorkLinkDoc, "inner/proj/docs/design/x.md", jobstore.WorkDocRoleDesign)
			}
			c1 := w.commitInner("a.txt", "1\n")
			w.tick()
			if _, err := w.svc.Done(id, "human:a"); err != nil {
				t.Fatal(err)
			}
			ws, _, _ := w.store.GetWorkStage(id)
			if ws.DoingDoneSHA != c1 {
				t.Fatalf("doing sha %q want the inner HEAD %q", ws.DoingDoneSHA, c1)
			}
			w.tick()
			c2 := w.commitInner("a.txt", "2\n")
			vw := &verifyWorld{fix: w.fix, id: id}
			w.tick()
			vw.runAt("wf-old", "verify", jobstore.WorkflowDone, c0, testVerifyCmd, "inner/proj", "builtin")
			if g := w.gate(id); g.OK || g.NeedsHuman || !missingHas(g, "do not contain") {
				t.Fatalf("run on an older inner commit: %+v", g)
			}
			// The same descendant run made from the project root checked out the wrong repository.
			vw.run("wf-root", "verify", jobstore.WorkflowDone, c2)
			if g := w.gate(id); g.OK || !missingHas(g, "another repository", "repo=inner/proj") {
				t.Fatalf("run from the project root: %+v", g)
			}
			vw.runAt("wf-new", "verify", jobstore.WorkflowDone, c2, testVerifyCmd, "inner/proj", "builtin")
			if g := w.gate(id); !g.OK {
				t.Fatalf("run on a descendant in the inner repository: %+v", g)
			}
		})
	}
}
