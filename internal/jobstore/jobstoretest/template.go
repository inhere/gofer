// Package jobstoretest gives tests the jobstore's empty-database template: the
// result of one fresh jobstore.Open (full schema plus every migration, no rows)
// that later tests copy instead of paying for a schema/migration run each.
//
// A fresh Open runs ~150 CREATE TABLE/INDEX statements and every additive
// migration probe; under -race that per-test cost dominated the wall clock of
// the httpapi and job suites (hundreds of stores per package). Copying the
// template file and opening it is the same database, only already upgraded.
//
// The template is built once per test binary, in the OS temp dir, and removed by
// CleanupTemplate (each package's TestMain calls it after m.Run).
package jobstoretest

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/inhere/gofer/internal/jobstore"
)

var (
	templateOnce sync.Once
	templatePath string
	templateErr  error
)

// Open seeds path from the template (unless a database is already there) and
// returns the store opened on it. It has the signature of jobstore.Open, so a
// test keeps its own error handling and Close cleanup.
//
// A path that already holds a database is left untouched: tests that reopen the
// same dbPath to simulate a restart must see the jobs the earlier store wrote.
func Open(tb testing.TB, path string) (*jobstore.Store, error) {
	tb.Helper()
	if err := Seed(path); err != nil {
		return nil, err
	}
	return jobstore.Open(path)
}

// Seed copies the template database to path when path does not exist yet.
func Seed(path string) error {
	if path == "" {
		return fmt.Errorf("jobstoretest: empty db path")
	}
	switch _, err := os.Stat(path); {
	case err == nil:
		return nil
	case !os.IsNotExist(err):
		return fmt.Errorf("jobstoretest: stat %q: %w", path, err)
	}
	src, err := template()
	if err != nil {
		return err
	}
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("jobstoretest: create db dir: %w", err)
		}
	}
	if err := copyFile(src, path); err != nil {
		return err
	}
	return nil
}

// CleanupTemplate removes the template built by this process. TestMain calls it
// after m.Run; a later Seed rebuilds the template from scratch.
func CleanupTemplate() {
	if templatePath != "" {
		_ = os.RemoveAll(filepath.Dir(templatePath))
		templatePath = ""
	}
	templateOnce = sync.Once{}
	templateErr = nil
}

// template returns the path of the template database, building it on first use.
func template() (string, error) {
	templateOnce.Do(func() {
		templatePath, templateErr = buildTemplate()
	})
	return templatePath, templateErr
}

func buildTemplate() (string, error) {
	dir, err := os.MkdirTemp("", "gofer-jobstore-template-")
	if err != nil {
		return "", fmt.Errorf("jobstoretest: template dir: %w", err)
	}
	main := filepath.Join(dir, "gofer.db")
	st, err := jobstore.Open(main)
	if err != nil {
		_ = os.RemoveAll(dir)
		return "", fmt.Errorf("jobstoretest: build template: %w", err)
	}
	// Close folds the WAL back into the main file. Only the main file is copied,
	// so a WAL that still held pages would silently truncate the schema.
	if err := st.Close(); err != nil {
		_ = os.RemoveAll(dir)
		return "", fmt.Errorf("jobstoretest: close template: %w", err)
	}
	for _, side := range []string{"-wal", "-shm"} {
		info, err := os.Stat(main + side)
		if err != nil {
			continue
		}
		if info.Size() > 0 {
			_ = os.RemoveAll(dir)
			return "", fmt.Errorf("jobstoretest: template left %s with %d bytes; the copy would be incomplete", side, info.Size())
		}
		_ = os.Remove(main + side)
	}
	return main, nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("jobstoretest: open template: %w", err)
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("jobstoretest: create %q: %w", dst, err)
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		_ = os.Remove(dst)
		return fmt.Errorf("jobstoretest: copy template to %q: %w", dst, err)
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(dst)
		return fmt.Errorf("jobstoretest: close %q: %w", dst, err)
	}
	return nil
}
