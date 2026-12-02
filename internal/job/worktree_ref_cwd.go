package job

import "path/filepath"

// existingAncestor returns dir, or its nearest ancestor that exists. A job's cwd may name
// a directory that exists neither in the parent checkout nor yet anywhere else: a `ref:`
// job creates it inside the temporary checkout, and a --worktree job inside the new
// worktree (mapCwd creates the sub-path in both). The directory can also be absent from
// the parent checkout only because it is added by the base commit being checked out. In
// all of those cases git commands run before the checkout exists cannot use the cwd itself
// as their working directory, and locating the repository from the missing path would
// report "worktree requires a git checkout" for a project that IS one.
func existingAncestor(dir string) string {
	for !isDir(dir) {
		parent := filepath.Dir(dir)
		if parent == dir {
			return dir
		}
		dir = parent
	}
	return dir
}
