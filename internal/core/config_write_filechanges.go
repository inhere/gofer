package core

import (
	"bytes"

	"github.com/inhere/gofer/internal/config"
)

// prepareFileWrites returns the files a store-mode write has to rewrite: the files whose
// rendering for next differs from their rendering for cur, the configuration as it is now.
//
// Rendering a configuration into the file it was read from is not the identity even when
// nothing changed (an empty top-level key such as `session:` or the comments of a block the
// render replaces are not reproduced), so PrepareSave alone would call a write that only
// touched database entries a file change and rewrite the operator's file. Both sides go
// through the same rendering here: what is the same on both sides is not a change.
func prepareFileWrites(path string, cur, next *config.Config) ([]config.FileWrite, error) {
	after, err := config.PrepareSave(path, next)
	if err != nil || len(after) == 0 {
		return after, err
	}
	before, err := config.PrepareSave(path, cur)
	if err != nil {
		return nil, err
	}
	baseline := make(map[string][]byte, len(before))
	for _, w := range before {
		baseline[w.Path] = w.Data
	}
	changed := after[:0:0]
	for _, w := range after {
		if prev, ok := baseline[w.Path]; ok && bytes.Equal(prev, w.Data) {
			continue
		}
		changed = append(changed, w)
	}
	return changed, nil
}
