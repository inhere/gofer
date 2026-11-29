package serve

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gookit/gcli/v3"
	"github.com/gookit/goutil/errorx"

	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/dblock"
	"github.com/inhere/gofer/internal/testutil/wait"
)

// lockFixture is a configuration whose database lives in a temp dir, with an isolated
// config dir / workspace so Start touches nothing outside the test.
func lockFixture(t *testing.T) (*config.Config, string) {
	t.Helper()
	root := t.TempDir()
	t.Setenv(config.EnvConfigDir, filepath.Join(root, "cfg"))
	t.Setenv(config.EnvWorkspace, filepath.Join(root, "ws"))
	t.Setenv("GOFER_TOKEN", "")
	db := filepath.Join(root, "data", "gofer.db")
	return &config.Config{Storage: config.StorageConfig{DBPath: db}}, db
}

func shrinkLockWait(t *testing.T, wait, interval time.Duration) {
	t.Helper()
	ow, oi := dbLockWait, dbLockInterval
	dbLockWait, dbLockInterval = wait, interval
	t.Cleanup(func() { dbLockWait, dbLockInterval = ow, oi })
}

// serve.Start refuses to open the database while another holder owns the lock: it reports
// "in use" with a non-zero exit and never creates the database.
func TestStartRefusesWhileDatabaseLocked(t *testing.T) {
	cfg, db := lockFixture(t)
	shrinkLockWait(t, 120*time.Millisecond, 20*time.Millisecond)
	held, err := dblock.TryAcquire(db)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()

	err = Start(gcli.NewCommand("serve", "", nil), cfg, Opts{})
	if err == nil || !strings.Contains(err.Error(), "is in use") {
		t.Fatalf("Start err = %v, want a database-in-use refusal", err)
	}
	if coder, ok := err.(errorx.ErrorCoder); !ok || coder.Code() == 0 {
		t.Fatalf("Start err %T carries no non-zero exit code", err)
	}
	if _, statErr := os.Stat(db); statErr == nil {
		t.Fatal("Start opened (created) the database although the lock was held")
	}
}

// Start holds the lock while it works on the database and releases it when it returns
// (here: it stops at the "no token" refusal, after the store was opened).
func TestStartTakesAndReleasesTheLock(t *testing.T) {
	cfg, db := lockFixture(t)
	shrinkLockWait(t, 2*time.Second, 20*time.Millisecond)
	err := Start(gcli.NewCommand("serve", "", nil), cfg, Opts{})
	if err == nil || !strings.Contains(err.Error(), "without a token") {
		t.Fatalf("Start err = %v, want the no-token refusal", err)
	}
	if _, statErr := os.Stat(db); statErr != nil {
		t.Fatalf("Start never opened the database: %v", statErr)
	}
	l, err := dblock.TryAcquire(db)
	if err != nil {
		t.Fatalf("the lock was not released when Start returned: %v", err)
	}
	_ = l.Release()
}

// A start that races a stopping server (managed upgrade) waits for the lock.
func TestAcquireDBLockWaitsForRelease(t *testing.T) {
	cfg, db := lockFixture(t)
	shrinkLockWait(t, 30*time.Second, 20*time.Millisecond)
	held, err := dblock.TryAcquire(db)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(150 * time.Millisecond)
		_ = held.Release()
	}()
	done := make(chan error, 1)
	go func() {
		l, err := acquireDBLock(cfg)
		if err == nil {
			_ = l.Release()
		}
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("acquireDBLock: %v", err)
		}
	case <-time.After(wait.Timeout(t, 10*time.Second)):
		t.Fatal("acquireDBLock did not return after the lock was released")
	}
}

// A failure of the locking mechanism refuses the start with the local-disk hint and is not
// reported as "in use" (and is not retried for the whole wait).
func TestAcquireDBLockMechanismErrorRefuses(t *testing.T) {
	cfg, db := lockFixture(t)
	shrinkLockWait(t, 30*time.Second, time.Second)
	if err := os.MkdirAll(dblock.Path(db), 0o700); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	_, err := acquireDBLock(cfg)
	if err == nil || errors.Is(err, dblock.ErrLocked) || strings.Contains(err.Error(), "is in use") || !strings.Contains(err.Error(), "local disk") {
		t.Fatalf("err = %v, want the local-disk refusal", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatal("a mechanism error was retried")
	}
}
