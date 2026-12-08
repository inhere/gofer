//go:build windows

package local

import (
	"context"
	"errors"
	"io"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/inhere/gofer/internal/proctree"
	"github.com/inhere/gofer/internal/runner"
	"github.com/inhere/gofer/internal/testutil/testcmd"
	"github.com/inhere/gofer/internal/testutil/wait"
)

// The MSYS runtime behind Git Bash starts its children with CREATE_BREAKAWAY_FROM_JOB
// whenever the job object allows it, so `bash -lc "<dev server>"` used to leave the server
// running after its job timed out. With an ordinary job's containment the children stay
// inside and a cancel ends them too.
func TestLocalCancelKillsWhatGitBashStarted(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash on PATH")
	}
	if strings.Contains(strings.ToLower(bash), `\system32\`) {
		t.Skip("bash on PATH is the WSL launcher, not Git Bash")
	}
	bin := testcmd.Path(t)
	pidFile := filepath.Join(t.TempDir(), "bash-child.pid")
	slash := func(p string) string { return strings.ReplaceAll(p, `\`, "/") }

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan runner.Result, 1)
	go func() {
		done <- New().Run(ctx, runner.Request{
			Command: bash,
			Args:    []string{"-c", "'" + slash(bin) + "' spawn-child '" + slash(pidFile) + "' 1m"},
			WorkDir: t.TempDir(),
			Stdout:  io.Discard,
			Stderr:  io.Discard,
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
	wait.For(t, 30*time.Second, "the process Git Bash started is killed with the cancelled job", func() (bool, any) {
		return !proctree.Alive(pid), pid
	})
}
