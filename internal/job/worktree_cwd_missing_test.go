package job

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inhere/gofer/internal/util"
)

// A --worktree job's --cwd is resolved against the PARENT checkout, where the directory
// may legitimately not be there yet: a plain untracked directory, or one that only the
// base commit being checked out adds. Locating the repository FROM the cwd made
// `git rev-parse` fail on such a path and reported "worktree requires a git checkout" for
// a project that IS one, which sent the operator looking for a missing .git directory.
// The repository is located from the nearest EXISTING ancestor instead and the sub-path is
// created inside the new checkout — the same thing the `ref:` path does (mapCwd).
func TestWorktreeMissingCwdRunsInMappedSubdir(t *testing.T) {
	t.Parallel()
	repo, _ := gitRepo(t)
	state := t.TempDir()
	s := newWorktreeService(t, repo, state)

	final := submitAndWait(t, s, JobRequest{
		ProjectKey: "repo", Agent: "exec", Runner: "local",
		Cmd: []string{"git", "rev-parse", "--show-prefix"}, Cwd: "no-such-dir",
		TimeoutSec: 60, Worktree: true,
	})
	if final.Status != StatusDone {
		t.Fatalf("status = %s (err=%s)", final.Status, final.Error)
	}
	wantWt := util.RealPath(filepath.Join(repo, filepath.FromSlash(worktreeSubdir), final.ID))
	wantCwd := filepath.Join(wantWt, "no-such-dir")
	if filepath.Clean(final.Cwd) != filepath.Clean(wantCwd) {
		t.Fatalf("job cwd = %q, want the mapped subpath %q", final.Cwd, wantCwd)
	}
	if got := strings.TrimSpace(repoLog(t, state, final.ID)); got != "no-such-dir/" {
		t.Fatalf("job ran with prefix %q, want %q", got, "no-such-dir/")
	}
	// The sub-path is created in the WORKTREE only: the parent checkout never had it and
	// must not gain a directory as a side effect of submitting.
	if _, err := os.Stat(filepath.Join(repo, "no-such-dir")); !os.IsNotExist(err) {
		t.Fatalf("parent checkout gained no-such-dir (err=%v)", err)
	}
}

// The case that makes the ancestor walk more than error-hiding: --worktree-base points at
// a branch whose commit ADDS the --cwd directory. The parent checkout (on another branch)
// has no such directory, so a `git rev-parse` from the cwd fails while the job itself is
// perfectly runnable — the worktree checkouts the base commit, where the directory is.
func TestWorktreeCwdOnlyInBaseCommitRunsInCheckout(t *testing.T) {
	t.Parallel()
	repo, _ := gitRepo(t)
	base := payloadCommit(t, repo, "with-sub", "sub/tracked.txt", "from the base commit\n")
	if isDir(filepath.Join(repo, "sub")) {
		t.Fatal("fixture: the parent checkout still has sub/ after returning to main")
	}

	state := t.TempDir()
	s := newWorktreeService(t, repo, state)
	final := submitAndWait(t, s, JobRequest{
		ProjectKey: "repo", Agent: "exec", Runner: "local",
		Cmd: []string{"git", "rev-parse", "--show-prefix"}, Cwd: "sub",
		TimeoutSec: 60, Worktree: true, WorktreeBase: base,
	})
	if final.Status != StatusDone {
		t.Fatalf("status = %s (err=%s)", final.Status, final.Error)
	}
	if got := strings.TrimSpace(repoLog(t, state, final.ID)); got != "sub/" {
		t.Fatalf("job ran with prefix %q, want %q", got, "sub/")
	}
	// The worktree's sub/ came from the base commit, not from an empty directory gofer made.
	data, err := os.ReadFile(filepath.Join(final.Cwd, "tracked.txt"))
	if err != nil {
		t.Fatalf("read tracked.txt in %s: %v", final.Cwd, err)
	}
	if string(data) != "from the base commit\n" {
		t.Fatalf("tracked.txt = %q", data)
	}
}

// The same lookup a worktree creation performs, on its own: gitTopLevel must locate the
// repository from the nearest EXISTING ancestor of a cwd that is not there yet (the
// `ref:` case and this one share the helper), and must not silently answer for a path
// outside any checkout.
func TestGitTopLevelWalksToExistingAncestor(t *testing.T) {
	t.Parallel()
	repo, _ := gitRepo(t)
	missing := filepath.Join(repo, "not", "there", "yet")

	if _, err := gitTopLevel(context.Background(), missing); err == nil {
		t.Fatalf("gitTopLevel(%q) located a repository, want an error naming the checkout", missing)
	}
	top, err := gitTopLevel(context.Background(), existingAncestor(missing))
	if err != nil {
		t.Fatalf("gitTopLevel(existingAncestor(%q)): %v", missing, err)
	}
	// Compare resolved paths: git answers with the real path, while the temporary directory
	// may be reached through a symlink (macOS /var → /private/var) or an 8.3 short name
	// (Windows RUNNER~1).
	if util.RealPath(top) != util.RealPath(repo) {
		t.Fatalf("toplevel = %q, want %q", top, repo)
	}
	// The walk stops at the nearest existing directory: it must not climb out of a
	// checkout that the missing cwd sits in, nor invent one where there is none.
	outside := filepath.Join(t.TempDir(), "gone", "deeper")
	if _, err := gitTopLevel(context.Background(), existingAncestor(outside)); err == nil {
		t.Fatalf("gitTopLevel(existingAncestor(%q)) located a repository outside any checkout", outside)
	}
}
