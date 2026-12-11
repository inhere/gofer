package job

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/inhere/gofer/internal/util"
)

// checkoutGitDirFile is the file, in each admin dir under `<common>/worktrees/`, that names
// the checkout the admin dir registers: its content is the path of that checkout's `.git`
// file.
const checkoutGitDirFile = "gitdir"

// pruneWorktreeRegistration drops the git worktree registration of the checkout at path —
// that one and no other.
//
// `git worktree prune` cannot be used for this: it drops EVERY registration whose checkout
// directory is missing from the filesystem that runs it, and "this filesystem" is not "this
// machine". A worker running in a container sees the host-created checkouts of the same
// repository (registered with host paths such as `D:/...`) as missing, so a single prune
// from a container worker unregistered every worktree the host had.
//
// git keeps one admin dir per registered checkout under `<common>/worktrees/<name>`, each
// carrying a `gitdir` file with the checkout's `.git` path — the only place the checkout is
// named once its directory is gone, which is exactly when a registration has to be dropped.
// The comparison goes through util.RealPath and samePath (case folding on Windows) because
// git reports the resolved spelling while the job row may carry another one.
//
// A registration that is already gone is not an error; an error means a matching admin dir
// could not be removed.
func pruneWorktreeRegistration(ctx context.Context, top, path string) error {
	if top == "" || path == "" {
		return nil
	}
	target := util.RealPath(filepath.Join(path, ".git"))
	var errs []error
	for _, common := range checkoutCommonDirs(ctx, top) {
		dir := filepath.Join(common, "worktrees")
		// One candidate is just `<top>/.git`, which is a FILE when top is itself a linked
		// worktree; only a real directory can hold admin dirs.
		if !isDir(dir) {
			continue
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			admin := filepath.Join(dir, entry.Name())
			gitDir := readCheckoutGitDir(admin)
			if gitDir == "" || !samePath(util.RealPath(gitDir), target) {
				continue
			}
			if err := os.RemoveAll(admin); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

// readCheckoutGitDir reads the checkout path an admin dir under `<common>/worktrees/`
// registers ("" when the admin dir carries no readable `gitdir` file — then nothing proves
// the admin dir is the one a caller wants dropped).
func readCheckoutGitDir(adminDir string) string {
	b, err := os.ReadFile(filepath.Join(adminDir, checkoutGitDirFile))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}
