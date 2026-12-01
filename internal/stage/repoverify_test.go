package stage

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/jobstore"
)

const repoCheckCmd = "make repo-check"

func repoDecl(cmd string) string { return "verify_cmd: " + cmd + "\nfuture_field: 1\n" }

// repoCmdWorld is a verifyWorld whose project declares no check command in the server
// configuration: the repository's .gofer/stage.yaml (committed before the flow starts) is
// the only source.
func newRepoCmdWorld(t *testing.T, decl string) *verifyWorld {
	t.Helper()
	f := newFix(t)
	f.cfg.Projects["p"] = config.ProjectConfig{HostPath: f.repo}
	w := &verifyWorld{fix: f}
	if decl == "" {
		w.c0 = f.commit("a.txt", "0\n")
	} else {
		w.c0 = f.commit(".gofer/stage.yaml", decl)
	}
	w.id = f.item(TemplateSmall)
	w.c1 = f.commit("a.txt", "1\n")
	f.tick()
	if _, err := f.svc.Done(w.id, "human:a"); err != nil {
		t.Fatal(err)
	}
	f.tick()
	w.c2 = f.commit("a.txt", "2\n")
	return w
}

func TestRepoDeclaredVerifyCmdIsUsedByTheGate(t *testing.T) {
	w := newRepoCmdWorld(t, repoDecl(repoCheckCmd))
	w.tick()
	w.runCmd("wf-other", "verify", jobstore.WorkflowDone, w.c1, "true")
	if g := w.gate(w.id); g.OK || !missingHas(g, "did not run", ".gofer/stage.yaml@"+w.c0[:8]) {
		t.Fatalf("another command must not pass and the message names the source: %+v", g)
	}
	w.tick()
	w.runCmd("wf-repo", "verify", jobstore.WorkflowDone, w.c1, repoCheckCmd)
	if g := w.gate(w.id); !g.OK {
		t.Fatalf("the repository's command: %+v", g)
	}
	v, err := w.svc.Status(w.id)
	if err != nil || v.VerifyCmdSource != ".gofer/stage.yaml@"+w.c0[:8] {
		t.Fatalf("view source = %q %v", v.VerifyCmdSource, err)
	}
	if cmd, src := w.svc.VerifyCmdFor("p", ""); cmd != repoCheckCmd || !strings.HasSuffix(src, "@"+w.c0[:8]) {
		t.Fatalf("template default = %q (%s)", cmd, src)
	}
}

// The agent under check can rewrite the file on its branch: the command stays the one at the
// flow's start commit, and a run of the rewritten command does not count.
func TestRepoDeclaredVerifyCmdCannotBeRewrittenAfterStart(t *testing.T) {
	w := newRepoCmdWorld(t, repoDecl(repoCheckCmd))
	w.tick()
	w.commit(".gofer/stage.yaml", repoDecl("true"))
	w.tick()
	w.runCmd("wf-cheat", "verify", jobstore.WorkflowDone, w.git("rev-parse", "HEAD"), "true")
	if g := w.gate(w.id); g.OK || !missingHas(g, "did not run") {
		t.Fatalf("a run of the rewritten command counted: %+v", g)
	}
	if cmd, _ := w.svc.VerifyCmdFor("p", ""); cmd != repoCheckCmd {
		t.Fatalf("template default follows the rewritten file: %q", cmd)
	}
	w.tick()
	w.runCmd("wf-real", "verify", jobstore.WorkflowDone, w.c1, repoCheckCmd)
	if g := w.gate(w.id); !g.OK {
		t.Fatalf("the original command: %+v", g)
	}
}

func TestRepoDeclaredVerifyCmdIgnoresUncommittedFile(t *testing.T) {
	w := newRepoCmdWorld(t, repoDecl(repoCheckCmd))
	if err := os.WriteFile(filepath.Join(w.repo, ".gofer", "stage.yaml"), []byte(repoDecl("true")), 0o644); err != nil {
		t.Fatal(err)
	}
	if cmd, _ := w.svc.VerifyCmdFor("p", ""); cmd != repoCheckCmd {
		t.Fatalf("an uncommitted edit was read: %q", cmd)
	}
	w.tick()
	w.runCmd("wf-cheat", "verify", jobstore.WorkflowDone, w.c1, "true")
	if g := w.gate(w.id); g.OK {
		t.Fatalf("a run of the uncommitted command counted: %+v", g)
	}

	// With no committed file at all, an untracked one declares nothing.
	w2 := newRepoCmdWorld(t, "")
	w2.cfg.Projects["p"] = strictProject(w2.repo, nil)
	if err := os.MkdirAll(filepath.Join(w2.repo, ".gofer"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(w2.repo, ".gofer", "stage.yaml"), []byte(repoDecl("true")), 0o644); err != nil {
		t.Fatal(err)
	}
	if cmd, _ := w2.svc.VerifyCmdFor("p", ""); cmd != "" {
		t.Fatalf("an untracked file was read: %q", cmd)
	}
	if g := w2.gate(w2.id); g.OK || !g.NeedsHuman || !missingHas(g, ".gofer/stage.yaml") {
		t.Fatalf("no declaration: %+v", g)
	}
}

func TestServerConfigVerifyCmdWinsOverRepoFile(t *testing.T) {
	w := newRepoCmdWorld(t, repoDecl(repoCheckCmd))
	w.cfg.Projects["p"] = config.ProjectConfig{HostPath: w.repo, Stage: &config.ProjectStage{VerifyCmd: testVerifyCmd}}
	if cmd, src := w.svc.VerifyCmdFor("p", ""); cmd != testVerifyCmd || src != "config" {
		t.Fatalf("config must win: %q (%s)", cmd, src)
	}
	w.tick()
	w.run("wf-cfg", "verify", jobstore.WorkflowDone, w.c1)
	if g := w.gate(w.id); !g.OK {
		t.Fatalf("the configured command: %+v", g)
	}
}

// A flow started by an older version has no start commit: only the server configuration
// counts, and the person is told to restart the flow.
func TestRepoVerifyCmdOldFlowWithoutStartSHA(t *testing.T) {
	f := newFix(t)
	f.cfg.Projects["p"] = config.ProjectConfig{HostPath: f.repo}
	f.commit(".gofer/stage.yaml", repoDecl(repoCheckCmd))
	real := f.svc.git
	f.svc.git = func(string, int, ...string) (string, error) { return "", errors.New("no git") }
	id := f.item(TemplateSmall)
	f.svc.git = real
	if ws, _, _ := f.store.GetWorkStage(id); ws.StartSHA != "" {
		t.Fatalf("start sha = %q, want empty", ws.StartSHA)
	}
	if cmd, _ := f.svc.VerifyCmdFor("p", ""); cmd != "" {
		t.Fatalf("a flow without a start commit read the repository file: %q", cmd)
	}
	f.stageAt(id, StepVerify)
	f.cfg.Projects["p"] = strictProject(f.repo, nil)
	ws, _, _ := f.store.GetWorkStage(id)
	sha := f.git("rev-parse", "HEAD")
	if ok, err := f.store.TransitionWorkStage(jobstore.StageTransition{WorkItemID: id, FromStep: ws.Step, ToStep: ws.Step, ToStatus: jobstore.StageActive, DoingDoneSHA: &sha, Journal: "test sha"}); err != nil || !ok {
		t.Fatalf("record the doing commit: %v %v", ok, err)
	}
	g := f.gate(id)
	if g.OK || !g.NeedsHuman || !missingHas(g, "restart the flow") {
		t.Fatalf("old flow gate: %+v", g)
	}
}

func TestRepoVerifyCmdNestedRepoFallsBackToRootHEAD(t *testing.T) {
	w := newNestedWorld(t)
	w.cfg.Projects["p"] = config.ProjectConfig{HostPath: w.repo}
	w.commit(".gofer/stage.yaml", repoDecl("root-check"))
	c := w.commitInner("README.md", "r\n")
	v, err := w.svc.Start(StartInput{Issue: "gofer-1", Template: TemplateSmall, ProjectKey: "p", Title: "t", By: "human:a", Repo: "inner/proj"})
	if err != nil {
		t.Fatal(err)
	}
	if v.VerifyCmdSource != ".gofer/stage.yaml@"+w.git("rev-parse", "HEAD")[:8] {
		t.Fatalf("nested repo without a file: source %q", v.VerifyCmdSource)
	}
	if cmd, _ := w.svc.VerifyCmdFor("p", "inner/proj"); cmd != "root-check" {
		t.Fatalf("cmd = %q", cmd)
	}

	// The code repository's own file (committed before the next flow starts) wins.
	if _, err := w.svc.Drop(v.WorkItemID, "again", "human:a"); err != nil {
		t.Fatal(err)
	}
	w.commitInner(".gofer/stage.yaml", repoDecl("inner-check"))
	w.tick()
	v, err = w.svc.Start(StartInput{WorkItemID: v.WorkItemID, Template: TemplateSmall, By: "human:a", Repo: "inner/proj"})
	if err != nil {
		t.Fatal(err)
	}
	if cmd, src := w.svc.VerifyCmdFor("p", ""); cmd != "inner-check" || src != "inner/proj/.gofer/stage.yaml@"+gitIn(t, w.inner, "rev-parse", "HEAD")[:8] {
		t.Fatalf("inner file: %q (%s) first commit %s", cmd, src, c)
	}
}

// With no flow, the template's default is the repository file on HEAD, never the work tree.
func TestRepoVerifyCmdWithoutFlowReadsHEAD(t *testing.T) {
	f := newFix(t)
	f.cfg.Projects["p"] = config.ProjectConfig{HostPath: f.repo}
	f.commit(".gofer/stage.yaml", repoDecl(repoCheckCmd))
	if err := os.WriteFile(filepath.Join(f.repo, ".gofer", "stage.yaml"), []byte(repoDecl("true")), 0o644); err != nil {
		t.Fatal(err)
	}
	if cmd, src := f.svc.VerifyCmdFor("p", ""); cmd != repoCheckCmd || !strings.HasPrefix(src, ".gofer/stage.yaml@") {
		t.Fatalf("cmd = %q (%s)", cmd, src)
	}
}
