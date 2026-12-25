package job

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/util"
)

// `git worktree add` 的超时与失败清理（gofer-zbhd）：add 要 checkout 整棵树，冷缓存 / 慢盘
// 上本来就要几分钟；60s 曾把它掐掉，还留下 `lock reason=initializing` 的半截 worktree 与
// `.git/worktrees` 登记，普通 `worktree remove --force` 删不掉（要 -f -f）。

// slowWorktreeAdd replaces the `git worktree add` seam with a controllable SLOW git: it
// performs the real add (so the leftover is exactly what git leaves behind), locks the
// checkout the way an interrupted add does ("lock reason=initializing"), and then blocks
// until the caller's budget runs out. Production code is unchanged; only the duration of
// the checkout is simulated.
func slowWorktreeAdd(t *testing.T) {
	t.Helper()
	orig := worktreeAddRun
	t.Cleanup(func() { worktreeAddRun = orig })
	worktreeAddRun = func(ctx context.Context, dir string, args ...string) error {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("slow git %s: %v: %s", strings.Join(args, " "), err, out)
		}
		addTree := args[len(args)-2] // ... --detach <path> <base>
		gd := gitOutIn(t, addTree, "rev-parse", "--absolute-git-dir")
		if err := os.WriteFile(filepath.Join(gd, "locked"), []byte("initializing\n"), 0o644); err != nil {
			t.Fatalf("lock the half-created worktree: %v", err)
		}
		<-ctx.Done()
		return ctx.Err()
	}
}

// worktreeRegisteredAt reports whether git still lists path as a worktree of repo.
func worktreeRegisteredAt(t *testing.T, repo, path string) bool {
	t.Helper()
	list := gitOutIn(t, repo, "worktree", "list", "--porcelain")
	// git prints the resolved spelling (long names on Windows, /private/var on macOS) while
	// a test holds t.TempDir()'s (RUNNER~1, /var): compare resolved paths, the way
	// pruneWorktreeRegistration does. RealPath resolves a missing path through its parent.
	want := util.RealPath(path)
	for _, line := range strings.Split(list, "\n") {
		if entry, ok := strings.CutPrefix(line, "worktree "); ok && samePath(util.RealPath(filepath.FromSlash(entry)), want) {
			return true
		}
	}
	return false
}

// TestWorktreeAddTimeoutReportsBudgetAndCleansUp pins the whole fix of gofer-zbhd: an add
// that runs out of ITS budget fails with the timeout value and the config knob that raises
// it, and leaves neither the half-created checkout nor its git registration behind (before
// the fix the bare "context deadline exceeded" was reported and both stayed).
func TestWorktreeAddTimeoutReportsBudgetAndCleansUp(t *testing.T) {
	repo, _ := gitRepo(t)
	slowWorktreeAdd(t)
	const budget = 300 * time.Millisecond // G052: only a case that must time out uses a short one

	_, err := prepareJobWorktree(context.Background(), repo, "job-slow-add", "",
		worktreeCreateOptions{AddTimeout: budget})
	if err == nil {
		t.Fatal("an add that exceeds its budget must fail the job")
	}
	for _, want := range []string{"timed out after 300ms", "worktree.add_timeout_sec", fmt.Sprintf("default %ds", config.DefaultWorktreeAddTimeoutSec)} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error = %q, want it to mention %q", err, want)
		}
	}
	path := filepath.Join(repo, ".worktrees", "job-slow-add")
	if isDir(path) {
		t.Fatalf("half-created worktree %s left behind", path)
	}
	if worktreeRegisteredAt(t, repo, path) {
		t.Fatalf("worktree registration for %s left behind (git worktree list still names it)", path)
	}
	if entries, rerr := os.ReadDir(filepath.Join(repo, ".git", "worktrees")); rerr == nil {
		for _, e := range entries {
			if strings.Contains(e.Name(), "job-slow-add") {
				t.Fatalf("git admin dir .git/worktrees/%s left behind", e.Name())
			}
		}
	}
}

// TestWorktreeAddTimeoutComesFromProjectConfig proves worktree.add_timeout_sec is wired all
// the way from the project config to the executing side: the submit fails with THAT budget
// in the message, which is how an operator raises it for a slow disk.
func TestWorktreeAddTimeoutComesFromProjectConfig(t *testing.T) {
	repo, _ := gitRepo(t)
	state := t.TempDir()
	s := newWorktreeServiceWithProject(t, repo, state, func(p *config.ProjectConfig) {
		p.Worktree = &config.ProjectWorktree{AddTimeoutSec: 1}
	})
	slowWorktreeAdd(t)

	_, err := s.Submit(JobRequest{
		ProjectKey: "repo", Agent: "exec", Runner: "local",
		Cmd: []string{"go", "version"}, Cwd: ".", TimeoutSec: 30, Worktree: true,
	})
	if err == nil {
		t.Fatal("Submit must fail when the worktree add times out")
	}
	if !strings.Contains(err.Error(), "timed out after 1s") || !strings.Contains(err.Error(), "worktree.add_timeout_sec") {
		t.Fatalf("error = %q, want the configured 1s budget and the config key", err)
	}
	// Nothing of the failed submit stays in the repository: no checkout dir, no registration.
	if entries, rerr := os.ReadDir(filepath.Join(repo, ".worktrees")); rerr == nil {
		for _, e := range entries {
			t.Fatalf("failed submit left %s behind", filepath.Join(repo, ".worktrees", e.Name()))
		}
	}
	if list := gitOutIn(t, repo, "worktree", "list", "--porcelain"); strings.Contains(list, ".worktrees/") {
		t.Fatalf("failed submit left a worktree registration behind:\n%s", list)
	}
}

// TestCleanupRemovesLockedHalfCreatedWorktree pins WHY the cleanup needs `-f -f`: a
// checkout an interrupted add left locked is refused by a single --force (that is the state
// that used to accumulate under .worktrees/), and cleanupFailedWorktreeAdd removes it
// together with the registration.
func TestCleanupRemovesLockedHalfCreatedWorktree(t *testing.T) {
	t.Parallel()
	repo, head := gitRepo(t)
	path := filepath.Join(repo, ".worktrees", "job-locked")
	gitOutIn(t, repo, "worktree", "add", "--detach", path, head)
	writeRepoFile(t, path, "partial.txt", "half a checkout\n")
	gd := gitOutIn(t, path, "rev-parse", "--absolute-git-dir")
	if err := os.WriteFile(filepath.Join(gd, "locked"), []byte("initializing\n"), 0o644); err != nil {
		t.Fatalf("lock the worktree: %v", err)
	}
	if _, err := gitOut(context.Background(), repo, "worktree", "remove", "--force", path); err == nil {
		t.Fatal("a single --force must refuse a locked worktree (that is why the half-created one stayed)")
	}

	ctx, cancel := context.WithTimeout(context.Background(), worktreeTimeout)
	defer cancel()
	cleanupFailedWorktreeAdd(ctx, repo, path)

	if isDir(path) {
		t.Fatalf("locked half-created worktree %s left behind", path)
	}
	if worktreeRegisteredAt(t, repo, path) {
		t.Fatalf("worktree registration for %s left behind", path)
	}
}
