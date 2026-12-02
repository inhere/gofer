package job

import (
	"context"
	"os"
	"path/filepath"
	"strings"
)

// checkoutLockedFile is the file git keeps in a linked worktree's admin dir while the
// worktree is locked. `git worktree add` writes it with the reason "initializing" before
// it creates the checkout directory and removes it only after the files are written.
const checkoutLockedFile = "locked"

// checkoutInitializing reports whether the checkout at path is still being created by a
// `git worktree add` (or is locked on purpose): its admin dir under top still carries the
// lock. Such a directory is partially filled and has no owner stamp yet (the stamp is
// written after the add), so the stale sweep must not read it as a leftover — deleting
// it mid-checkout makes the add fail with "unable to create file ...: No such file".
// The admin dir name comes from the `.git` file (see checkoutAdminName), so it works for
// a checkout whose gitdir was written by another OS.
func checkoutInitializing(ctx context.Context, top, path string) bool {
	name := checkoutAdminName(path)
	if name == "" {
		return false
	}
	for _, common := range checkoutCommonDirs(ctx, top) {
		if _, err := os.Stat(filepath.Join(common, "worktrees", name, checkoutLockedFile)); err == nil {
			return true
		}
	}
	return false
}

// checkoutCommonDirs lists the candidate git common dirs of the repository at top.
func checkoutCommonDirs(ctx context.Context, top string) []string {
	dirs := []string{filepath.Join(top, ".git")}
	if out, err := gitOut(ctx, top, "rev-parse", "--git-common-dir"); err == nil {
		if c := strings.TrimSpace(out); c != "" {
			if !filepath.IsAbs(c) {
				c = filepath.Join(top, c)
			}
			if filepath.Clean(c) != filepath.Clean(dirs[0]) {
				dirs = append(dirs, c)
			}
		}
	}
	return dirs
}
