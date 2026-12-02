package commands

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inhere/gofer/internal/buildinfo"
	"github.com/inhere/gofer/internal/config"
)

// withWorkerInitStdin feeds lines to the interactive wizard prompts (workerInitStdin
// is the injection seam) and restores the real stdin afterwards.
func withWorkerInitStdin(t *testing.T, script string) {
	t.Helper()
	old := workerInitStdin
	workerInitStdin = strings.NewReader(script)
	t.Cleanup(func() { workerInitStdin = old })
}

// TestParseWorkerRootFlagsExpandsHome: `--roots from=~/x` is expanded when it is
// parsed, so the mapping the wizard writes (and the same helper `worker join` uses)
// is an absolute path — every later reader (MapRoot, doctor, validate) agrees.
func TestParseWorkerRootFlagsExpandsHome(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)

	roots, err := parseWorkerRootFlags([]string{"/srv/work=~/work", "/srv/other=/abs/other", "~stranger=x"})
	if err != nil {
		t.Fatalf("parse --roots: %v", err)
	}
	if want := filepath.Join(home, "work"); roots[0].To != want || roots[0].From != "/srv/work" {
		t.Fatalf("roots[0] = %+v, want {/srv/work %s}", roots[0], want)
	}
	if roots[1].To != "/abs/other" {
		t.Fatalf("roots[1].To = %q, want a plain path unchanged", roots[1].To)
	}
	// Only the local side (`to`) may carry a `~`; the logical `from` stays verbatim.
	if roots[2].From != "~stranger" || roots[2].To != "x" {
		t.Fatalf("roots[2] = %+v, want the logical from untouched", roots[2])
	}
}

// TestConfirmRootsAcceptsExistingEditedPath: a replacement path that exists (after
// `~` expansion) is written as the root's To.
func TestConfirmRootsAcceptsExistingEditedPath(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	target := filepath.Join(home, "work")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", target, err)
	}
	withWorkerInitStdin(t, "~/work\n")

	c := bindCmd(NewWorkerInitCmd(buildinfo.Info{}))
	var (
		roots []config.WorkerRoot
		err   error
	)
	out := captureOutput(t, func() {
		roots, err = confirmRoots(c, []config.WorkerRoot{{From: "/srv/work", To: filepath.Join(home, "typo")}})
	})
	if err != nil {
		t.Fatalf("confirmRoots: %v\noutput:\n%s", err, out)
	}
	if len(roots) != 1 || roots[0].To != target || roots[0].From != "/srv/work" {
		t.Fatalf("roots = %+v, want {/srv/work %s}", roots, target)
	}
}

// TestConfirmRootsRepromptsOnMissingDirectory: a typed path that does not exist is
// rejected with a hint and asked again instead of being written into worker.yaml
// (the reported `/Work/mydev` case: the mistake only surfaced in the doctor).
func TestConfirmRootsRepromptsOnMissingDirectory(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	target := filepath.Join(home, "work")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", target, err)
	}
	withWorkerInitStdin(t, "~/missing\n~/work\n")

	c := bindCmd(NewWorkerInitCmd(buildinfo.Info{}))
	var (
		roots []config.WorkerRoot
		err   error
	)
	out := captureOutput(t, func() {
		roots, err = confirmRoots(c, []config.WorkerRoot{{From: "/srv/work", To: filepath.Join(home, "typo")}})
	})
	if err != nil {
		t.Fatalf("confirmRoots: %v\noutput:\n%s", err, out)
	}
	if !strings.Contains(out, "不是本机存在的目录") {
		t.Fatalf("the missing directory must be reported before asking again, got:\n%s", out)
	}
	if len(roots) != 1 || roots[0].To != target {
		t.Fatalf("roots = %+v, want the second path %s", roots, target)
	}
}

// TestConfirmRootsGivesUpAfterThreeMissingDirectories: three non-existing inputs in a
// row end the wizard with an actionable error (the --roots form) instead of writing a
// root that maps nothing.
func TestConfirmRootsGivesUpAfterThreeMissingDirectories(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	withWorkerInitStdin(t, "~/n1\n~/n2\n~/n3\n")

	c := bindCmd(NewWorkerInitCmd(buildinfo.Info{}))
	var err error
	out := captureOutput(t, func() {
		_, err = confirmRoots(c, []config.WorkerRoot{{From: "/srv/work", To: filepath.Join(home, "typo")}})
	})
	if err == nil {
		t.Fatalf("three missing directories must fail\noutput:\n%s", out)
	}
	if !strings.Contains(err.Error(), "--roots") {
		t.Fatalf("error must point at --roots, got %q", err.Error())
	}
	if !strings.Contains(out, "不是本机存在的目录") {
		t.Fatalf("each rejected path must be reported, got:\n%s", out)
	}
}

// TestConfirmRootsKeepsInferredOnEnter: Enter still accepts the inferred value as is
// (only an EDITED path is validated) — the inference already picked an existing tree.
func TestConfirmRootsKeepsInferredOnEnter(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	inferred := config.WorkerRoot{From: "/srv/work", To: filepath.Join(home, "ghost")}
	withWorkerInitStdin(t, "\n")

	c := bindCmd(NewWorkerInitCmd(buildinfo.Info{}))
	var (
		roots []config.WorkerRoot
		err   error
	)
	out := captureOutput(t, func() { roots, err = confirmRoots(c, []config.WorkerRoot{inferred}) })
	if err != nil {
		t.Fatalf("confirmRoots: %v\noutput:\n%s", err, out)
	}
	if len(roots) != 1 || roots[0] != inferred {
		t.Fatalf("roots = %+v, want the inferred value unchanged", roots)
	}
}
