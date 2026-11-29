package dblock

import (
	"bufio"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/inhere/gofer/internal/testutil/wait"
)

func dbPath(t *testing.T) string { return filepath.Join(t.TempDir(), "gofer.db") }

func TestTryAcquireIsExclusive(t *testing.T) {
	p := dbPath(t)
	a, err := TryAcquire(p)
	if err != nil {
		t.Fatal(err)
	}
	if a.Path() != p+".lock" {
		t.Fatalf("lock path = %q", a.Path())
	}
	// A second, independent open of the same file conflicts (flock is per open file
	// description, LockFileEx per handle), also inside one process.
	if _, err := TryAcquire(p); !errors.Is(err, ErrLocked) {
		t.Fatalf("second TryAcquire err = %v, want ErrLocked", err)
	}
	if err := a.Release(); err != nil {
		t.Fatal(err)
	}
	if err := a.Release(); err != nil {
		t.Fatalf("second Release = %v, want nil", err)
	}
	b, err := TryAcquire(p)
	if err != nil {
		t.Fatalf("TryAcquire after Release: %v", err)
	}
	_ = b.Release()
	var nilLock *Lock
	if err := nilLock.Release(); err != nil {
		t.Fatal(err)
	}
}

func TestAcquireRetriesUntilReleased(t *testing.T) {
	p := dbPath(t)
	held, err := TryAcquire(p)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(150 * time.Millisecond)
		_ = held.Release()
	}()
	l, err := Acquire(context.Background(), p, Options{Timeout: wait.Timeout(t, 10*time.Second), Interval: 20 * time.Millisecond})
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	_ = l.Release()
}

func TestAcquireTimesOutWithErrLocked(t *testing.T) {
	p := dbPath(t)
	held, err := TryAcquire(p)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()
	start := time.Now()
	_, err = Acquire(context.Background(), p, Options{Timeout: 120 * time.Millisecond, Interval: 20 * time.Millisecond})
	if !errors.Is(err, ErrLocked) {
		t.Fatalf("err = %v, want ErrLocked", err)
	}
	if time.Since(start) < 100*time.Millisecond {
		t.Fatalf("returned after %v, before the timeout", time.Since(start))
	}
	// Timeout 0 is exactly one attempt.
	if _, err := Acquire(context.Background(), p, Options{}); !errors.Is(err, ErrLocked) {
		t.Fatalf("zero-timeout err = %v", err)
	}
}

func TestAcquireStopsOnContext(t *testing.T) {
	p := dbPath(t)
	held, _ := TryAcquire(p)
	defer held.Release()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := Acquire(ctx, p, Options{Timeout: time.Minute, Interval: 10 * time.Millisecond}); !errors.Is(err, ErrLocked) {
		t.Fatalf("err = %v, want ErrLocked", err)
	}
}

// A failure of the mechanism is reported as such, not as "in use", and is not retried.
func TestMechanismErrorIsNotErrLocked(t *testing.T) {
	p := dbPath(t)
	if err := os.MkdirAll(p+".lock", 0o700); err != nil { // a directory where the lock file should be
		t.Fatal(err)
	}
	start := time.Now()
	_, err := Acquire(context.Background(), p, Options{Timeout: time.Minute, Interval: time.Second})
	if err == nil || errors.Is(err, ErrLocked) {
		t.Fatalf("err = %v, want a non-ErrLocked error", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatal("a mechanism error was retried")
	}
	if _, err := TryAcquire("  "); err == nil {
		t.Fatal("empty path accepted")
	}
}

// The lock is owned by the process: a child holding it blocks us, and killing the child
// frees it (a crashed server leaves no stale lock).
func TestLockAcrossProcessesAndCrash(t *testing.T) {
	if os.Getenv("DBLOCK_HELPER_PATH") != "" {
		return
	}
	p := dbPath(t)
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperHoldLock$")
	cmd.Env = append(os.Environ(), "DBLOCK_HELPER_PATH="+p)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil || !strings.Contains(line, "HELD") {
		t.Fatalf("helper did not report the lock: %q %v", line, err)
	}
	if _, err := TryAcquire(p); !errors.Is(err, ErrLocked) {
		t.Fatalf("TryAcquire while a child holds it: %v", err)
	}
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	wait.Until(t, 10*time.Second, "lock freed after the holder died", func() bool {
		l, err := TryAcquire(p)
		if err != nil {
			return false
		}
		_ = l.Release()
		return true
	})
}

func TestHelperHoldLock(t *testing.T) {
	p := os.Getenv("DBLOCK_HELPER_PATH")
	if p == "" {
		t.Skip("helper process")
	}
	l, err := TryAcquire(p)
	if err != nil {
		os.Stdout.WriteString("ERR " + err.Error() + "\n")
		os.Exit(2)
	}
	_ = l
	os.Stdout.WriteString("HELD\n")
	time.Sleep(time.Minute)
}
