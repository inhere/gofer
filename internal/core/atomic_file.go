package core

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// resolveWriteTarget returns the file a write to path must replace: path itself, or — when
// path is a symbolic link — the file the link points at, so the link stays a link.
func resolveWriteTarget(path string) (string, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return path, nil
		}
		return "", fmt.Errorf("stat %s: %w", path, err)
	}
	if fi.Mode()&os.ModeSymlink == 0 {
		return path, nil
	}
	if target, err := filepath.EvalSymlinks(path); err == nil {
		return target, nil
	}
	// A dangling link: write where it points.
	link, err := os.Readlink(path)
	if err != nil {
		return "", fmt.Errorf("read link %s: %w", path, err)
	}
	if !filepath.IsAbs(link) {
		link = filepath.Join(filepath.Dir(path), link)
	}
	return link, nil
}

// writeFileReplace writes data to path through a temporary file in the same directory
// (fsync, then rename), so a crash leaves either the old file or the new one. A symbolic
// link at path is followed. The new file takes the permissions of the file it replaces, or
// newPerm when there was none. beforeRename, when set, runs after the temp file is complete
// and before the rename (a fault injection point for the crash-window tests).
func writeFileReplace(path string, data []byte, newPerm os.FileMode, beforeRename func() error) error {
	target, err := resolveWriteTarget(path)
	if err != nil {
		return err
	}
	perm := newPerm
	if fi, err := os.Stat(target); err == nil {
		perm = fi.Mode().Perm()
	}
	dir := filepath.Dir(target)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, ".gofer-write-*")
	if err != nil {
		return fmt.Errorf("create temp file beside %s: %w", target, err)
	}
	tmpName := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpName) }
	if err := tmp.Chmod(perm); err != nil && !errors.Is(err, fs.ErrPermission) {
		// Chmod is best effort on Windows; CreateTemp already made the file 0600.
		_ = err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("write %s: %w", tmpName, err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("sync %s: %w", tmpName, err)
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return fmt.Errorf("close %s: %w", tmpName, err)
	}
	if beforeRename != nil {
		if err := beforeRename(); err != nil {
			cleanup()
			return err
		}
	}
	if err := os.Rename(tmpName, target); err != nil {
		cleanup()
		return fmt.Errorf("replace %s: %w", target, err)
	}
	return nil
}
