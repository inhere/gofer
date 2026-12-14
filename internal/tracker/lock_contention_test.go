package tracker

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/inhere/gofer/internal/testutil/wait"
)

// On Windows an exclusive create of a lock file whose removal is still pending fails
// with "Access is denied"; AcquireLock must wait and retry like for an existing lock.
func TestAcquireLockRetriesWindowsPendingDelete(t *testing.T) {
	dir := t.TempDir()
	s := &Store{Dir: filepath.Join(dir, ".gofer", "tracker")}
	oldGOOS, oldOpen := lockGOOS, openLockExcl
	t.Cleanup(func() { lockGOOS, openLockExcl = oldGOOS, oldOpen })
	lockGOOS = "windows"
	denied := 3
	openLockExcl = func(path string) (*os.File, error) {
		if denied > 0 {
			denied--
			return nil, &fs.PathError{Op: "open", Path: path, Err: fs.ErrPermission}
		}
		return oldOpen(path)
	}
	l, err := s.AcquireLock()
	if err != nil {
		t.Fatalf("AcquireLock gave up on a pending delete: %v", err)
	}
	if err := l.Release(); err != nil {
		t.Fatal(err)
	}
}

// Elsewhere a permission error is real and is reported at once.
func TestAcquireLockReportsPermissionOffWindows(t *testing.T) {
	oldGOOS := lockGOOS
	t.Cleanup(func() { lockGOOS = oldGOOS })
	lockGOOS = "linux"
	if c, _ := lockContended(&fs.PathError{Op: "open", Err: fs.ErrPermission}); c {
		t.Fatal("permission error treated as contention off Windows")
	}
}

// A holder that is alive but cannot refresh the lock itself — stuck in a slow write or
// off the CPU for longer than lockTTL — must keep the lock: its renewer keeps the file
// fresh, so a contender waits instead of reclaiming a live lock. Before the renewer the
// contender took the lock over, the holder's own Release failed with errLockChanged and
// two writers could interleave (gofer-8jw3: Windows full run of
// TestTrackerLockContention, 89s).
func TestAcquireLockKeepsLockOfLiveHolder(t *testing.T) {
	s := testStore(t)
	oldTTL := lockTTL
	t.Cleanup(func() { lockTTL = oldTTL })
	// Several TTLs must fit in a test, and a TTL must be far above the goroutines' own work:
	// a loaded runner stalls one goroutine for tens of milliseconds all the time, and the
	// renewer gets exactly lockTTL of grace (G052).
	lockTTL = wait.Timeout(t, time.Second)

	lockPath := filepath.Join(s.Dir, ".local", "lock")
	holder, err := s.AcquireLock()
	if err != nil {
		t.Fatal(err)
	}
	holderReleased := false
	t.Cleanup(func() {
		if !holderReleased {
			if err := holder.Release(); err != nil {
				t.Errorf("release of the live holder: %v", err)
			}
		}
	})
	acquiredAt := time.Now()

	type result struct {
		lock *Lock
		err  error
	}
	contender := make(chan result, 1)
	go func() {
		l, err := s.AcquireLock()
		contender <- result{l, err}
	}()

	// The holder sits in its critical section without touching the lock for several
	// TTLs; only its renewer may. The contender must wait the whole time.
	var took *result
	wait.Until(t, 30*time.Second, "the live holder keeps its lock past several TTLs", func() bool {
		select {
		case got := <-contender:
			took = &got
			return true
		default:
		}
		return time.Since(acquiredAt) > 3*lockTTL
	})
	if took != nil {
		age, statErr := time.Duration(-1), error(nil)
		if info, err := os.Stat(lockPath); err == nil {
			age = time.Since(info.ModTime())
		} else {
			statErr = err
		}
		if took.err == nil {
			_ = took.lock.Release()
		}
		t.Fatalf("contender took over the lock of a live holder: err=%v after %v, lock file mtime age %v (err=%v), ttl %v",
			took.err, time.Since(acquiredAt).Round(time.Millisecond), age.Round(time.Millisecond), statErr, lockTTL)
	}
	if err := holder.Release(); err != nil {
		t.Fatalf("holder lost its own lock: %v", err)
	}
	holderReleased = true

	select {
	case got := <-contender:
		if got.err != nil {
			t.Fatalf("contender after the holder released: %v", got.err)
		}
		content, err := os.ReadFile(lockPath)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(content, got.lock.body) {
			t.Fatalf("lock file %q is not the new holder's body %q", content, got.lock.body)
		}
		if err := got.lock.Release(); err != nil {
			t.Fatal(err)
		}
	case <-time.After(wait.Timeout(t, 10*time.Second)):
		t.Fatal("contender did not get the lock after the holder released it")
	}
}

func TestAcquireLockWaitsWhileHolderMakesProgress(t *testing.T) {
	s := testStore(t)
	oldWait := lockWait
	t.Cleanup(func() { lockWait = oldWait })
	// lockWait is far above the holder's 5ms turn (G052): a loaded runner once stalled a
	// turn past a 200ms lockWait, and a -race run once kept the waiter itself off the CPU
	// past 500ms (v0.185.0 verify) - both a busy machine, not this bug. busyUntil stays
	// well past lockWait so the waiter must outlast it.
	lockWait = wait.Timeout(t, 2*time.Second)

	waiterDone := make(chan struct{})
	busyUntil := time.Now().Add(3 * lockWait)
	holderErr := make(chan error, 1)
	go func() {
		// Keep the lock nearly always held — each turn simulates a slow write
		// (Defender-scanned disk) and re-acquires at once — for well past lockWait.
		for time.Now().Before(busyUntil) {
			select {
			case <-waiterDone:
				holderErr <- nil
				return
			default:
			}
			l, err := s.AcquireLock()
			if err != nil {
				holderErr <- err
				return
			}
			time.Sleep(5 * time.Millisecond)
			if err := l.Release(); err != nil {
				holderErr <- err
				return
			}
		}
		holderErr <- nil
	}()

	// Start waiting only once the holder owns the lock.
	lockPath := filepath.Join(s.Dir, ".local", "lock")
	wait.For(t, 5*time.Second, "holder owns the lock", func() (bool, any) {
		_, err := os.Stat(lockPath)
		return err == nil, err
	})
	l, err := s.AcquireLock()
	close(waiterDone)
	if err != nil {
		t.Fatalf("waiter gave up while the lock kept changing hands: %v", err)
	}
	if err := l.Release(); err != nil {
		t.Fatal(err)
	}
	if err := <-holderErr; err != nil {
		t.Fatal(err)
	}
}
