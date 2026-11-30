package testcmd

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/inhere/gofer/internal/testutil/wait"
)

// TestLockBuildWaitsWhileHolderRefreshes: a holder that keeps building past the
// staleness threshold must not lose its lock. The holder refreshes the lock file's
// mtime while it builds, so a waiter waiting longer than lockStale still waits
// instead of deleting the file and building beside it (two concurrent builds of the
// same output is exactly what the lock exists to prevent).
func TestLockBuildWaitsWhileHolderRefreshes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gofer-testcmd.lock")
	// Shorten both timings so the test lasts a second instead of five minutes; the
	// property under test (refresh beats staleness) is the same. Reset for the other
	// tests of the package.
	oldStale, oldRefresh := lockStale, lockRefresh
	lockStale, lockRefresh = 300*time.Millisecond, 20*time.Millisecond
	t.Cleanup(func() { lockStale, lockRefresh = oldStale, oldRefresh })

	held, err := lockBuild(path)
	if err != nil {
		t.Fatalf("holder lockBuild: %v", err)
	}
	t.Cleanup(held) // the release func is idempotent (sync.Once)

	acquired := make(chan func(), 1)
	failed := make(chan error, 1)
	go func() {
		rel, err := lockBuild(path)
		if err != nil {
			failed <- err
			return
		}
		acquired <- rel
	}()

	// Five staleness windows: without the refresh the waiter would have deleted the
	// file after the first one.
	select {
	case rel := <-acquired:
		rel()
		t.Fatal("waiter took a lock whose holder was still refreshing it")
	case err := <-failed:
		t.Fatalf("waiter failed: %v", err)
	case <-time.After(5 * lockStale):
	}

	// The refresh is what the waiter looks at: the mtime must be recent, not the
	// creation time.
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat lock file: %v", err)
	}
	if age := time.Since(fi.ModTime()); age > 10*lockRefresh {
		t.Fatalf("lock mtime is %v old while the holder builds; the refresher did not run", age)
	}

	// Release stops the refresher and removes the file; the waiter then gets it.
	held()
	select {
	case rel := <-acquired:
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("the waiter holds no lock file: %v", err)
		}
		rel()
	case err := <-failed:
		t.Fatalf("waiter failed after release: %v", err)
	case <-time.After(wait.Timeout(t, 10*time.Second)):
		t.Fatal("waiter did not take the lock after the holder released it")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("released lock file still exists: %v", err)
	}
}
