package jobstore

import (
	"log/slog"
	"runtime"
	"strings"
	"sync"
	"time"
)

// lockWaitSlow is how long a caller may wait for Store.writeMu before store.lock_wait_slow is
// logged; lockHoldSlow is how long one holder may keep it before store.lock_hold_slow is.
// Vars only so tests can lower them instead of sleeping.
var (
	lockWaitSlow = 500 * time.Millisecond
	lockHoldSlow = time.Second
)

// timedMutex is the in-process write lock of the Store (a sync.Mutex that remembers who holds
// it). Every write waits behind it, so a slow holder shows up as many unrelated requests turning
// slow at the same moment; the two warnings name the holder and the waiter so a log line is
// enough to tell which write blocked the rest. Cost on the fast path: one TryLock, one
// runtime.Callers and one time.Now.
type timedMutex struct {
	mu sync.Mutex
	// cur is the current holder; last the previous one (with how long it held the lock). Both are
	// only touched by the goroutine holding mu.
	cur, last lockHolder
}

type lockHolder struct {
	pc    uintptr
	since time.Time
	held  time.Duration
}

// Lock takes the write lock, logging store.lock_wait_slow when the wait reached lockWaitSlow.
func (m *timedMutex) Lock() {
	var pcs [1]uintptr
	runtime.Callers(2, pcs[:])
	if m.mu.TryLock() {
		m.acquire(pcs[0])
		return
	}
	started := time.Now()
	m.mu.Lock()
	if waited := time.Since(started); waited >= lockWaitSlow {
		slog.Warn("store.lock_wait_slow", "event", "store.lock_wait_slow",
			"caller", pcName(pcs[0]), "wait_ms", waited.Milliseconds(),
			"holder", pcName(m.last.pc), "holder_held_ms", m.last.held.Milliseconds())
	}
	m.acquire(pcs[0])
}

func (m *timedMutex) acquire(pc uintptr) {
	m.cur = lockHolder{pc: pc, since: time.Now()}
}

// Unlock releases the write lock, logging store.lock_hold_slow when it was held for lockHoldSlow.
func (m *timedMutex) Unlock() {
	held := time.Since(m.cur.since)
	m.cur.held = held
	m.last = m.cur
	if held >= lockHoldSlow {
		slog.Warn("store.lock_hold_slow", "event", "store.lock_hold_slow",
			"caller", pcName(m.cur.pc), "held_ms", held.Milliseconds())
	}
	m.mu.Unlock()
}

// pcName is the function a program counter belongs to, without the module path
// ("jobstore.(*Store).UpsertJob"); "" for an unknown pc.
func pcName(pc uintptr) string {
	if pc == 0 {
		return ""
	}
	fn := runtime.FuncForPC(pc)
	if fn == nil {
		return ""
	}
	name := fn.Name()
	if i := strings.LastIndex(name, "/"); i >= 0 {
		name = name[i+1:]
	}
	return name
}
