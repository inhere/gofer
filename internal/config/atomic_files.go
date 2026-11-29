package config

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// FileWrite is one file a configuration save has to rewrite.
type FileWrite struct {
	Path string
	Data []byte
}

// PrepareSave is Save without the writing: it renders cfg for the file at path (and the
// include fragments of a split config) and returns the files whose content would change —
// none when the save would leave every byte as it is. The rendering is the one Save uses.
func PrepareSave(path string, cfg *Config) ([]FileWrite, error) {
	if path == "" {
		return nil, fmt.Errorf("save config: empty path")
	}
	if err := cfg.ValidateLocalPaths(); err != nil {
		return nil, fmt.Errorf("save config: %w", err)
	}
	cfg = fileProjection(cfg)
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if src := cfg.sources; src != nil && len(src.files) > 0 && src.main == abs {
		return prepareSplit(src, cfg)
	}
	out, err := render(abs, cfg)
	if err != nil {
		return nil, err
	}
	if orig, err := os.ReadFile(abs); err == nil && bytes.Equal(orig, out) {
		return nil, nil
	}
	return []FileWrite{{Path: abs, Data: out}}, nil
}

// StagedWrites is a set of file writes prepared next to their targets: every new content is
// already on disk in a temporary file in the target's directory, and the old bytes are kept,
// so the set can be put in place (Commit) and, when a later step of the caller's transaction
// fails, put back (Restore).
type StagedWrites struct {
	items []stagedFile
}

type stagedFile struct {
	// target is the file that is written: the link target when the path is a symbolic
	// link (the link itself is never replaced).
	target  string
	tmp     string
	old     []byte
	existed bool
	mode    fs.FileMode
	renamed bool
}

// maxLinkHops bounds the symbolic link chain StageWrites follows.
const maxLinkHops = 16

// resolveWriteTarget follows symbolic links from path to the file that has to be written.
// A link whose target does not exist yet resolves to that (missing) target.
func resolveWriteTarget(path string) (string, error) {
	cur := path
	for range maxLinkHops {
		fi, err := os.Lstat(cur)
		if err != nil || fi.Mode()&fs.ModeSymlink == 0 {
			return cur, nil
		}
		dest, err := os.Readlink(cur)
		if err != nil {
			return "", err
		}
		if !filepath.IsAbs(dest) {
			dest = filepath.Join(filepath.Dir(cur), dest)
		}
		cur = dest
	}
	return "", fmt.Errorf("too many levels of symbolic links: %s", path)
}

// StageWrites writes every content to a temporary file in the directory of its target
// (same file system, so the later rename is atomic), copies the permission bits of the
// existing file onto it and keeps the old bytes. Nothing is replaced yet. On any error
// the temporary files created so far are removed.
func StageWrites(writes []FileWrite) (*StagedWrites, error) {
	s := &StagedWrites{}
	for _, w := range writes {
		target, err := resolveWriteTarget(w.Path)
		if err != nil {
			s.Discard()
			return nil, fmt.Errorf("stage config %s: %w", w.Path, err)
		}
		it := stagedFile{target: target, mode: 0o644}
		if fi, err := os.Stat(target); err == nil {
			it.existed = true
			it.mode = fi.Mode().Perm()
			if it.old, err = os.ReadFile(target); err != nil {
				s.Discard()
				return nil, fmt.Errorf("read config %s: %w", target, err)
			}
		} else if !errors.Is(err, fs.ErrNotExist) {
			s.Discard()
			return nil, fmt.Errorf("stat config %s: %w", target, err)
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			s.Discard()
			return nil, fmt.Errorf("create config dir: %w", err)
		}
		f, err := os.CreateTemp(filepath.Dir(target), "."+filepath.Base(target)+".tmp-*")
		if err != nil {
			s.Discard()
			return nil, fmt.Errorf("stage config %s: %w", target, err)
		}
		it.tmp = f.Name()
		s.items = append(s.items, it)
		_, werr := f.Write(w.Data)
		if werr == nil {
			werr = f.Chmod(it.mode)
		}
		if werr == nil {
			werr = f.Sync()
		}
		if cerr := f.Close(); werr == nil {
			werr = cerr
		}
		if werr != nil {
			s.Discard()
			return nil, fmt.Errorf("stage config %s: %w", target, werr)
		}
	}
	return s, nil
}

// Len is the number of staged files.
func (s *StagedWrites) Len() int {
	if s == nil {
		return 0
	}
	return len(s.items)
}

// Commit renames every temporary file over its target. before, when set, runs ahead of
// each rename (index, target) and may fail it. When a step fails the files renamed so far
// are put back to their old bytes, the remaining temporary files are removed and the error
// is returned: either every file is replaced or none is.
func (s *StagedWrites) Commit(before func(i int, target string) error) error {
	for i := range s.items {
		it := &s.items[i]
		var err error
		if before != nil {
			err = before(i, it.target)
		}
		if err == nil {
			err = os.Rename(it.tmp, it.target)
		}
		if err != nil {
			err = fmt.Errorf("replace config %s: %w", it.target, err)
			if rerr := s.Restore(); rerr != nil {
				err = errors.Join(err, rerr)
			}
			s.Discard()
			return err
		}
		it.renamed = true
	}
	return nil
}

// Restore puts every file Commit replaced back to the bytes it had (a file that did not
// exist is removed again). It is idempotent.
func (s *StagedWrites) Restore() error {
	var errs []error
	for i := range s.items {
		it := &s.items[i]
		if !it.renamed {
			continue
		}
		if it.existed {
			if err := os.WriteFile(it.target, it.old, it.mode); err != nil {
				errs = append(errs, fmt.Errorf("restore config %s: %w", it.target, err))
				continue
			}
		} else if err := os.Remove(it.target); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, fmt.Errorf("remove config %s: %w", it.target, err))
			continue
		}
		it.renamed = false
	}
	return errors.Join(errs...)
}

// Discard removes the temporary files that were not renamed.
func (s *StagedWrites) Discard() {
	for i := range s.items {
		if !s.items[i].renamed {
			_ = os.Remove(s.items[i].tmp)
		}
	}
}
