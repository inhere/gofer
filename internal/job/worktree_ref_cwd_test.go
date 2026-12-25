package job

import (
	"path/filepath"
	"strings"
	"testing"
)

// A `ref:` job's cwd goes through the same project.SafeJoin as every other local job
// BEFORE the temporary checkout exists, and the checkout's cwd is derived from that
// already-contained path. A cwd that climbs out of the project root, or is absolute, is
// refused at submit time and leaves no checkout behind; a normal subdirectory runs
// inside the checkout.
func TestRefJobCwdIsContainedToProjectRoot(t *testing.T) {
	t.Parallel()
	repo, head := gitRepo(t)
	state := t.TempDir()
	s := newWorktreeService(t, repo, state)

	for name, cwd := range map[string]string{
		"parent":   "../x",
		"nested":   "sub/../../x",
		"absolute": filepath.Join(t.TempDir(), "x"),
	} {
		_, err := s.Submit(JobRequest{
			ProjectKey: "repo", Agent: "exec", Runner: "local",
			Cmd: []string{"true"}, Cwd: cwd, TimeoutSec: 30, Ref: head,
		})
		if err == nil {
			t.Fatalf("%s: Submit(ref, cwd=%q) accepted, want a refusal", name, cwd)
		}
		assertTempCheckoutGone(t, repo)
	}

	final := submitAndWait(t, s, JobRequest{
		ProjectKey: "repo", Agent: "exec", Runner: "local",
		Cmd: []string{"git", "rev-parse", "--show-prefix"}, Cwd: "sub/dir", TimeoutSec: 60, Ref: head,
	})
	if final.Status != StatusDone {
		t.Fatalf("status = %s (err=%s)", final.Status, final.Error)
	}
	if got := strings.TrimSpace(repoLog(t, state, final.ID)); got != "sub/dir/" {
		t.Fatalf("job ran with prefix %q, want sub/dir/", got)
	}
	assertTempCheckoutGone(t, repo)
}
