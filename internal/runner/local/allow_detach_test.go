package local

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/inhere/gofer/internal/proctree"
	"github.com/inhere/gofer/internal/runner"
	"github.com/inhere/gofer/internal/testutil/testcmd"
	"github.com/inhere/gofer/internal/testutil/wait"
)

// killDetachedOnCleanup ends the detached grandchild a test deliberately lets survive
// the job, and waits for it to be gone (G051). Register it AFTER every t.TempDir() so it
// runs before the directories are removed.
func killDetachedOnCleanup(t *testing.T, pidFile string) {
	t.Helper()
	t.Cleanup(func() {
		b, err := os.ReadFile(pidFile)
		if err != nil {
			return // the command never published a pid: nothing was left behind
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
		if err != nil || pid <= 0 {
			return
		}
		if p, err := os.FindProcess(pid); err == nil {
			_ = p.Kill()
		}
		wait.For(t, 30*time.Second, "the detached grandchild is killed by the test", func() (bool, any) {
			return !proctree.Alive(pid), pid
		})
	})
}

// requireTicking proves the detached grandchild is RUNNING: its heartbeat file keeps
// advancing. A pid probe is not enough — a SIGKILLed process that nobody has reaped yet is
// still "alive" to it — so this waits for the counter to move well past where it stood.
func requireTicking(t *testing.T, pidFile string) {
	t.Helper()
	read := func() int {
		b, err := os.ReadFile(pidFile + ".tick")
		if err != nil {
			return 0
		}
		n, _ := strconv.Atoi(strings.TrimSpace(string(b)))
		return n
	}
	start := read()
	wait.For(t, 10*time.Second, "the detached grandchild is still ticking", func() (bool, any) {
		n := read()
		return n >= start+5, n
	})
}

// a: with AllowDetach a cancelled job ends only its direct child — the grandchild it
// started is still alive the moment Run returns (the tree kill, when there is one, runs
// synchronously before Run returns, so no sleep is needed).
func TestAllowDetachCancelLeavesDescendantRunning(t *testing.T) {
	bin := testcmd.Path(t)
	pidFile := filepath.Join(t.TempDir(), "detached-child.pid")
	workDir := t.TempDir()
	killDetachedOnCleanup(t, pidFile)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan runner.Result, 1)
	go func() {
		done <- New().Run(ctx, runner.Request{
			Command: bin, Args: []string{"spawn-detached", pidFile, "1m", "stay"},
			WorkDir: workDir, Stdout: io.Discard, Stderr: io.Discard, AllowDetach: true,
		})
	}()
	pid := waitChildPID(t, pidFile, done)
	cancel()

	select {
	case res := <-done:
		if !errors.Is(res.Err, context.Canceled) {
			t.Fatalf("Run err = %v (code=%d), want context.Canceled", res.Err, res.ExitCode)
		}
	case <-time.After(wait.Timeout(t, 30*time.Second)):
		t.Fatal("Run did not return after the ctx was cancelled")
	}
	if !proctree.Alive(pid) {
		t.Fatalf("the detached grandchild %d was ended with a job that allows detach", pid)
	}
	requireTicking(t, pidFile)
}

// b: a command that exits on its own leaves its background process running too. On
// Windows this is the key difference: the default job object ends its members when the
// handle closes at the end of Run.
func TestAllowDetachNormalExitLeavesDescendantRunning(t *testing.T) {
	bin := testcmd.Path(t)
	pidFile := filepath.Join(t.TempDir(), "detached-child.pid")
	workDir := t.TempDir()
	killDetachedOnCleanup(t, pidFile)

	res := New().Run(context.Background(), runner.Request{
		Command: bin, Args: []string{"spawn-detached", pidFile, "1m"},
		WorkDir: workDir, Stdout: io.Discard, Stderr: io.Discard, AllowDetach: true,
	})
	if res.Err != nil || res.ExitCode != 0 {
		t.Fatalf("Run = code %d err %v, want a clean exit", res.ExitCode, res.Err)
	}
	pid := waitChildPID(t, pidFile, make(chan runner.Result))
	if !proctree.Alive(pid) {
		t.Fatalf("the background process %d did not survive the command's exit", pid)
	}
	requireTicking(t, pidFile)
}

// containment hands the runner a tree that is safe to use whatever was decided: a nil
// tree (Windows with AllowDetach) must tolerate the whole lifecycle.
func TestContainmentDecision(t *testing.T) {
	if _, kill := containment(runner.Request{}, "sh"); !kill {
		t.Fatal("a default job must kill its tree on cancel / timeout")
	}
	tree, kill := containment(runner.Request{AllowDetach: true}, "sh")
	if kill {
		t.Fatal("an allow_detach job must never kill its tree")
	}
	// Whatever the platform returned, the lifecycle must be nil-safe.
	tree.Configure(nil)
	_ = tree.Attach(nil)
	tree.Kill()
	tree.Release()
}
