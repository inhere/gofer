package job

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/inhere/gofer/internal/testutil/wait"
)

// TestSweepKeepsCheckoutBeingCreated: the stale sweep (a hub sharing the repository with a
// worker, or the worker's own) must not delete a checkout a concurrent `git worktree add`
// is still filling in. The directory then has no job row, no entry and no owner stamp
// (that is written after the add), so it looks exactly like a leftover of a finished job.
// The add is held mid-checkout by a smudge filter that blocks on a fifo, so the sweep runs
// at a precisely known point; the add must still finish with every file in place.
func TestSweepKeepsCheckoutBeingCreated(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the mid-checkout pause needs a fifo")
	}
	if _, err := exec.LookPath("mkfifo"); err != nil {
		t.Skip("mkfifo not available")
	}
	repo, _ := gitRepo(t)
	ctl := t.TempDir()
	fifo := filepath.Join(ctl, "release")
	started := filepath.Join(ctl, "started")
	if out, err := exec.Command("mkfifo", fifo).CombinedOutput(); err != nil {
		t.Fatalf("mkfifo: %v\n%s", err, out)
	}
	hold := filepath.Join(ctl, "hold.sh")
	writeRepoFile(t, ctl, "hold.sh", "#!/bin/sh\n: > '"+started+"'\nread _ < '"+fifo+"'\ncat\n")
	if err := os.Chmod(hold, 0o755); err != nil {
		t.Fatal(err)
	}
	gitOutIn(t, repo, "config", "filter.hold.smudge", "'"+hold+"'")
	writeRepoFile(t, repo, ".gitattributes", "held.txt filter=hold\n")
	writeRepoFile(t, repo, "held.txt", "held content\n")
	writeRepoFile(t, repo, "other/file.txt", "other content\n")
	gitOutIn(t, repo, "add", ".")
	gitOutIn(t, repo, "commit", "-q", "-m", "held file")
	head := gitOutIn(t, repo, "rev-parse", "HEAD")

	s := newWorktreeService(t, repo, t.TempDir())
	root := filepath.Join(repo, filepath.FromSlash(worktreeSubdir))
	path := filepath.Join(root, "job-20261202-042659-0000abcd")

	addErr := make(chan error, 1)
	go func() {
		cmd := exec.Command("git", "worktree", "add", "--detach", path, head)
		cmd.Dir = repo
		out, err := cmd.CombinedOutput()
		if err != nil {
			err = &gitAddError{err: err, out: string(out)}
		}
		addErr <- err
	}()
	wait.For(t, wait.Timeout(t, 20*time.Second), "the add reaches the checkout", func() (bool, any) {
		_, err := os.Stat(started)
		return err == nil, nil
	})

	if n := s.SweepStaleTempCheckouts(t.Context()); n != 0 {
		t.Errorf("the sweep removed %d checkout(s) while the add was still running, want 0", n)
	}

	release, err := os.OpenFile(fifo, os.O_WRONLY, 0)
	if err != nil {
		t.Fatalf("release the filter: %v", err)
	}
	_ = release.Close()
	if err := <-addErr; err != nil {
		t.Fatalf("worktree add failed after the sweep ran: %v", err)
	}
	for _, f := range []string{"held.txt", "other/file.txt", "README.md"} {
		if _, err := os.Stat(filepath.Join(path, filepath.FromSlash(f))); err != nil {
			t.Errorf("the new checkout is incomplete: %v", err)
		}
	}
	// Once the add is done and no job owns it, it is an ordinary leftover again.
	if n := s.SweepStaleTempCheckouts(t.Context()); n != 1 {
		t.Fatalf("swept %d checkout(s) after the add finished, want 1", n)
	}
	if isDir(path) {
		t.Fatal("a finished leftover survived the sweep")
	}
}

type gitAddError struct {
	err error
	out string
}

func (e *gitAddError) Error() string { return e.err.Error() + ": " + e.out }
