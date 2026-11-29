package serve

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/dblock"
)

// The database lock (配置入库 P2 T2, design §架构「库锁」): serve takes `<db_path>.lock`
// before it opens the database and keeps it until the process exits, so an offline command
// (init, --offline repairs) can tell that a server is using the database, and two servers can
// never open the same database. The wait covers a managed upgrade: the old server exits and
// the new one starts a moment later, and the new one must outlast that gap.
//
// They are variables so a test can shrink them.
var (
	dbLockWait     = 30 * time.Second
	dbLockInterval = time.Second
)

// acquireDBLock takes the lock for the database cfg resolves to. A held lock is retried for
// dbLockWait, then reported as "in use"; a failure of the locking mechanism itself (a file
// system without lock support) refuses the start: running without the lock would let an
// offline command write beside the server.
func acquireDBLock(cfg *config.Config) (*dblock.Lock, error) {
	dbPath, err := cfg.ResolveDBPathChecked()
	if err != nil {
		return nil, err
	}
	lock, err := dblock.Acquire(context.Background(), dbPath, dblock.Options{Timeout: dbLockWait, Interval: dbLockInterval})
	if err == nil {
		slog.Info("server.db_lock", "event", "server.db_lock", "component", "server", "path", lock.Path())
		return lock, nil
	}
	if errors.Is(err, dblock.ErrLocked) {
		return nil, fmt.Errorf("the database %s is in use: a gofer server (or an offline command) holds %s; waited %s. "+
			"Stop it, or point storage.db_path elsewhere", dbPath, dblock.Path(dbPath), dbLockWait)
	}
	return nil, fmt.Errorf("cannot take the database lock %s: %w. gofer will not run without it: "+
		"put the database on a local disk (storage.db_path)", dblock.Path(dbPath), err)
}
