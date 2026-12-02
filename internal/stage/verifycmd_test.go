package stage

import (
	"testing"

	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/jobstore"
)

func TestVerifyGateCountsOnlyTheConfiguredCommand(t *testing.T) {
	w := newVerifyWorld(t)
	w.tick()

	// The same check passed under another command line (the caller's own --var cmd) is not
	// the project's check: it does not pass, and the message says why.
	w.runCmd("wf-cheap", "verify", jobstore.WorkflowDone, w.c1, "git rev-parse --short HEAD")
	g := w.gate(w.id)
	if g.OK || g.NeedsHuman || !missingHas(g, "did not run", "from config") {
		t.Fatalf("a run of another command must not pass: %+v", g)
	}

	// The same command (whitespace and line endings aside) does.
	w.tick()
	w.runCmd("wf-same", "verify", jobstore.WorkflowDone, w.c1, "  "+testVerifyCmd+"\r\n")
	if g := w.gate(w.id); !g.OK {
		t.Fatalf("a run of the configured command: %+v", g)
	}
}

func TestVerifyGateCommandStillNeedsTheCommit(t *testing.T) {
	w := newVerifyWorld(t)
	w.tick()
	w.run("wf-old", "verify", jobstore.WorkflowDone, w.c0)
	if g := w.gate(w.id); g.OK || !missingHas(g, "do not contain") {
		t.Fatalf("the configured command on an older commit: %+v", g)
	}
}

func TestVerifyGateUnreadableCommandNeedsHuman(t *testing.T) {
	w := newVerifyWorld(t)
	w.cfg.Projects["p"] = strictProject(w.repo, &config.ProjectStage{VerifyCmd: testVerifyCmd})
	w.tick()
	if err := w.store.InsertWorkflow(jobstore.Workflow{
		ID: "wf-nocmd", Title: "x", Status: jobstore.WorkflowDone, TotalSteps: 1, SpecJSON: `{"project":"p","steps":[{"project_key":"p"}]}`,
		CreatedAt: w.clock.Load(), UpdatedAt: w.clock.Load(), Template: "verify", TemplateSource: "builtin",
	}); err != nil {
		t.Fatal(err)
	}
	if g := w.gate(w.id); g.OK || !g.NeedsHuman || !missingHas(g, "could not be matched") {
		t.Fatalf("a run whose command is unknown: %+v", g)
	}
}

func TestVerifyGateWithoutConfiguredCommandNeedsHuman(t *testing.T) {
	w := newVerifyWorld(t)
	w.cfg.Projects["p"] = strictProject(w.repo, nil)
	w.tick()
	// Even a run that looks right does not count: nothing says what the project's check is.
	w.run("wf-1", "verify", jobstore.WorkflowDone, w.c1)
	g := w.gate(w.id)
	if g.OK || !g.NeedsHuman || !missingHas(g, "stage.verify_cmd", "gofer stage approve") {
		t.Fatalf("no verify_cmd: %+v", g)
	}
	// A person's approval passes it.
	if res, err := w.svc.Approve(w.id, "human:a"); err != nil || !res.Advanced {
		t.Fatalf("approve = %+v %v", res, err)
	}
}

// A template of the same name kept in the repository (.gofer/workflows) is editable by the
// agent under check, so a run of it never counts, whatever command it ran.
func TestVerifyGateRepoTemplateNotCounted(t *testing.T) {
	w := newVerifyWorld(t)
	w.cfg.Projects["p"] = strictProject(w.repo, &config.ProjectStage{VerifyCmd: testVerifyCmd})
	w.tick()
	w.runAt("wf-own", "verify", jobstore.WorkflowDone, w.c1, testVerifyCmd, "", "project")
	g := w.gate(w.id)
	if g.OK || g.NeedsHuman || !missingHas(g, "kept in the repository", "global template directory") {
		t.Fatalf("a repository template: %+v", g)
	}
	// The same run from the server's global template directory counts.
	w.tick()
	w.runAt("wf-global", "verify", jobstore.WorkflowDone, w.c1, "anything", "", "global")
	if g := w.gate(w.id); !g.OK {
		t.Fatalf("a global template: %+v", g)
	}
}

// Another project template listed in verify_templates behaves as before, configured or not.
func TestVerifyGateOtherTemplatesUnchanged(t *testing.T) {
	w := newVerifyWorld(t)
	w.cfg.Projects["p"] = config.ProjectConfig{HostPath: w.repo, Stage: &config.ProjectStage{VerifyTemplates: []string{"lint"}}}
	w.tick()
	w.runCmd("wf-lint", "lint", jobstore.WorkflowDone, w.c1, "anything")
	if g := w.gate(w.id); !g.OK {
		t.Fatalf("a listed project template: %+v", g)
	}
}

func TestWaitingVerifyFailedIgnoresOtherCommandRuns(t *testing.T) {
	w := newVerifyWorld(t)
	w.tick()
	w.runCmd("wf-failed", "verify", jobstore.WorkflowFailed, w.c1, "exit 1")
	if got := waitingKinds(t, w.fix, nil); got[w.id] == WaitVerifyFailed {
		t.Fatalf("a failed run of another command raised the card: %v", got)
	}
	w.tick()
	w.run("wf-failed2", "verify", jobstore.WorkflowFailed, w.c1)
	if got := waitingKinds(t, w.fix, nil); got[w.id] != WaitVerifyFailed {
		t.Fatalf("a failed run of the configured command: %v", got)
	}
}

// A repository template run never counts for a flow that does not let the agent verify itself
// (small_self_verify off, the strict rule a feature flow always has), and a run in another
// repository never counts for any flow: neither is a run the verify step waits on, so neither
// raises the card (selfverify_test.go and waiting_test.go have the small flow's own route).
func TestWaitingVerifyFailedIgnoresRepoTemplateRunsWhenStrict(t *testing.T) {
	w := newVerifyWorld(t)
	w.cfg.Projects["p"] = strictProject(w.repo, &config.ProjectStage{VerifyCmd: testVerifyCmd})
	w.tick()
	w.runAt("wf-failed", "verify", jobstore.WorkflowFailed, w.c1, testVerifyCmd, "", "project")
	if got := waitingKinds(t, w.fix, nil); got[w.id] == WaitVerifyFailed {
		t.Fatalf("a failed run of a repository template raised the card: %v", got)
	}
	w.tick()
	w.runAt("wf-failed2", "verify", jobstore.WorkflowFailed, w.c1, testVerifyCmd, "other/repo", "builtin")
	if got := waitingKinds(t, w.fix, nil); got[w.id] == WaitVerifyFailed {
		t.Fatalf("a failed run in another repository raised the card: %v", got)
	}
}
