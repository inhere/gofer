// Package dblock is the exclusive lock on a gofer database: `<db_path>.lock`, held for as
// long as a process uses the database (design docs/design/2026-11-03-config-into-db-design.md
// §架构「库锁」). serve takes it before it opens the database and keeps it until exit; init
// and the --offline commands hold it across probe, create and write, so they can never run
// beside a server (and not beside each other).
//
// It is a leaf package (stdlib and golang.org/x/sys only): the data layer, the serve
// orchestration and the command entries all import it without a dependency cycle (G022).
//
// The lock is an OS advisory lock on a sidecar file (unix flock(LOCK_EX|LOCK_NB), windows
// LockFileEx), so it is released by the kernel when the process dies — a crashed server never
// leaves a stale lock. The file itself is never deleted, which avoids the unlink/recreate race
// of lock files.
package dblock

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// ErrLocked reports that another holder owns the lock: a server (or an offline command) is
// using the database. Any other error from this package is a failure of the locking mechanism
// itself (an unsupported file system, a permission problem) and is wrapped with its cause.
var ErrLocked = errors.New("dblock: the database is in use")

// Suffix is appended to the database path to name the lock file.
const Suffix = ".lock"

// Path returns the lock file path for a database path.
func Path(dbPath string) string { return dbPath + Suffix }

// Lock is a held database lock. Release it with Release; the zero value and nil are no-ops.
type Lock struct {
	mu   sync.Mutex
	file *os.File
	path string
}

// Path returns the lock file path.
func (l *Lock) Path() string {
	if l == nil {
		return ""
	}
	return l.path
}

// TryAcquire makes one non-blocking attempt. It returns ErrLocked when the lock is held and
// any other error when the lock cannot be taken at all (the caller must not fall back to
// running without the lock).
func TryAcquire(dbPath string) (*Lock, error) {
	dbPath = strings.TrimSpace(dbPath)
	if dbPath == "" {
		return nil, errors.New("dblock: empty db path")
	}
	return TryAcquirePath(Path(dbPath))
}

// TryAcquirePath makes one non-blocking attempt on an EXPLICIT lock file path, for a caller
// that names its own lock file instead of deriving `<db>.lock` (servicemgr's
// service-instance lock). Same semantics as TryAcquire, same file modes
// (dir 0700, file 0600) and the file is never deleted.
func TryAcquirePath(lp string) (*Lock, error) {
	if dir := filepath.Dir(lp); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, fmt.Errorf("dblock: create lock dir: %w", err)
		}
	}
	f, err := os.OpenFile(lp, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("dblock: open lock file %q: %w", lp, err)
	}
	if err := lockFile(f); err != nil {
		_ = f.Close()
		if errors.Is(err, ErrLocked) {
			return nil, err
		}
		return nil, fmt.Errorf("dblock: lock %q: %w", lp, err)
	}
	return &Lock{file: f, path: lp}, nil
}

// Options bound the retry of Acquire.
type Options struct {
	// Timeout is how long to keep retrying while the lock is held; 0 means one attempt.
	Timeout time.Duration
	// Interval is the pause between attempts; 0 means one second.
	Interval time.Duration
}

// Acquire takes the lock, retrying while it is held by someone else until opts.Timeout
// elapses or ctx is done. The last ErrLocked is returned on timeout; a mechanism error is
// returned at once (retrying cannot fix it).
func Acquire(ctx context.Context, dbPath string, opts Options) (*Lock, error) {
	interval := opts.Interval
	if interval <= 0 {
		interval = time.Second
	}
	deadline := time.Now().Add(opts.Timeout)
	for {
		l, err := TryAcquire(dbPath)
		if err == nil {
			return l, nil
		}
		if !errors.Is(err, ErrLocked) {
			return nil, err
		}
		wait := interval
		if remain := time.Until(deadline); remain < wait {
			wait = remain
		}
		if wait <= 0 {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, err
		case <-time.After(wait):
		}
	}
}

// Release drops the lock. It is idempotent and safe on nil.
func (l *Lock) Release() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file == nil {
		return nil
	}
	f := l.file
	l.file = nil
	uerr := unlockFile(f)
	cerr := f.Close()
	if uerr != nil {
		return uerr
	}
	return cerr
}
