package job

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// 清理一个 worktree 的登记只许删这一条（gofer-j93u）：worker 跑在容器里时，主机建的
// worktree 登记的是主机路径（如 `D:/...`），在容器的文件系统里都不存在，一次
// `git worktree prune` 就把主机上的登记全删了——主机上的 worktree 从此成了没人管的目录。

// unreachableWorktree registers a SECOND checkout of repo and then moves its directory away,
// so the registration outlives the directory: what a container worker sees for every worktree
// the host created. It returns the (now missing) path the registration names.
func unreachableWorktree(t *testing.T, repo, head string) string {
	t.Helper()
	outside := filepath.Join(t.TempDir(), "elsewhere-checkout")
	gitOutIn(t, repo, "worktree", "add", "--detach", outside, head)
	if err := os.Rename(outside, outside+"-moved"); err != nil {
		t.Fatalf("move the checkout %s away: %v", outside, err)
	}
	return outside
}

// TestPruneWorktreeRegistrationKeepsUnreachableOnes: dropping the registration of the target
// checkout removes that one admin dir and leaves the registration whose directory is only
// missing from THIS filesystem in `git worktree list`.
func TestPruneWorktreeRegistrationKeepsUnreachableOnes(t *testing.T) {
	t.Parallel()
	repo, head := gitRepo(t)
	elsewhere := unreachableWorktree(t, repo, head)
	target := filepath.Join(repo, filepath.FromSlash(worktreeSubdir), "job-gone")
	gitOutIn(t, repo, "worktree", "add", "--detach", target, head)
	if err := os.RemoveAll(target); err != nil {
		t.Fatalf("delete the checkout %s: %v", target, err)
	}

	if err := pruneWorktreeRegistration(context.Background(), repo, target); err != nil {
		t.Fatalf("drop the registration of %s: %v", target, err)
	}

	if worktreeRegisteredAt(t, repo, target) {
		t.Fatalf("registration of %s survived", target)
	}
	if !worktreeRegisteredAt(t, repo, elsewhere) {
		t.Fatalf("dropping the registration of %s also unregistered %s, whose directory is merely missing here",
			target, elsewhere)
	}
}

// TestPruneWorktreeRegistrationFromLinkedWorktree: gofer often runs with its top level inside
// a LINKED worktree, where `<top>/.git` is a file rather than a directory. Reading the
// repository's admin dirs from there must still find the target — and must not report the
// candidate it had to skip as an error, or every cleanup inside a worktree would be answered
// with "busy".
func TestPruneWorktreeRegistrationFromLinkedWorktree(t *testing.T) {
	t.Parallel()
	repo, head := gitRepo(t)
	linked := filepath.Join(t.TempDir(), "linked")
	gitOutIn(t, repo, "worktree", "add", "--detach", linked, head)
	target := filepath.Join(linked, filepath.FromSlash(worktreeSubdir), "job-gone")
	gitOutIn(t, linked, "worktree", "add", "--detach", target, head)
	if err := os.RemoveAll(target); err != nil {
		t.Fatalf("delete the checkout %s: %v", target, err)
	}

	if err := pruneWorktreeRegistration(context.Background(), linked, target); err != nil {
		t.Fatalf("drop the registration of %s from the linked worktree %s: %v", target, linked, err)
	}
	if worktreeRegisteredAt(t, repo, target) {
		t.Fatalf("registration of %s survived", target)
	}
}

// TestCheckoutRemovalKeepsUnreachableRegistrations drives the same protection through the
// cleanup path that runs it in production: a `git worktree remove` failure for a checkout
// whose directory is already gone drops that registration, and the unrelated one survives.
func TestCheckoutRemovalKeepsUnreachableRegistrations(t *testing.T) {
	t.Parallel()
	repo, head := gitRepo(t)
	elsewhere := unreachableWorktree(t, repo, head)
	target := filepath.Join(repo, filepath.FromSlash(worktreeSubdir), "job-busy")
	gitOutIn(t, repo, "worktree", "add", "--detach", target, head)
	if err := os.RemoveAll(target); err != nil {
		t.Fatalf("delete the checkout %s: %v", target, err)
	}

	_, err := finishCheckoutRemoval(context.Background(), repo, &worktreeRef{Path: target}, false,
		errors.New("git worktree remove: failed to delete"))
	if err != nil {
		t.Fatalf("finishCheckoutRemoval(%s): %v", target, err)
	}

	if worktreeRegisteredAt(t, repo, target) {
		t.Fatalf("registration of %s survived its cleanup", target)
	}
	if !worktreeRegisteredAt(t, repo, elsewhere) {
		t.Fatalf("cleanup of %s also unregistered %s, whose directory is merely missing here", target, elsewhere)
	}
}
