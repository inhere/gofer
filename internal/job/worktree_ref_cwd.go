package job

import "path/filepath"

// existingAncestor returns dir, or its nearest ancestor that exists. A `ref:` job's cwd may
// name a directory that only exists in the requested commit (mapCwd creates it inside the
// temporary checkout), so git commands run before the checkout exists cannot use the cwd
// itself as their working directory.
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
