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
	if g.OK || g.NeedsHuman || !missingHas(g, "did not run", "stage.verify_cmd") {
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
	w.cfg.Projects["p"] = config.ProjectConfig{HostPath: w.repo}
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

// A project's own template named verify (not the built-in one) keeps its old rule.
func TestVerifyGateProjectTemplateNeedsNoCommand(t *testing.T) {
	w := newVerifyWorld(t)
	w.cfg.Projects["p"] = config.ProjectConfig{HostPath: w.repo}
	w.tick()
	w.run("wf-own", "verify", jobstore.WorkflowDone, w.c1)
	if err := w.store.InsertWorkflow(jobstore.Workflow{
		ID: "wf-own2", Title: "x", Status: jobstore.WorkflowDone, TotalSteps: 1, SpecJSON: `{"steps":[{"project_key":"p"}]}`,
		CreatedAt: w.clock.Load(), UpdatedAt: w.clock.Load(), Template: "verify", TemplateSource: "project",
	}); err != nil {
		t.Fatal(err)
	}
	if err := w.store.UpsertJob(jobstore.JobRecord{ID: "wf-own2-j1", ProjectKey: "p", Agent: "exec", Runner: "local", Status: "done", WorkflowID: "wf-own2", StepIndex: 1, BaseSHA: w.c1}); err != nil {
		t.Fatal(err)
	}
	if g := w.gate(w.id); !g.OK {
		t.Fatalf("a project template: %+v", g)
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
