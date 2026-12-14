package tracker

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
)

// lockTTL is how long a lock may go without a refresh before a contender may reclaim
// it. A var so tests can shorten it (and with it lockRenewInterval).
var lockTTL = 30 * time.Second

// lockRenewInterval is how often a holder refreshes its lock: a third of the TTL, so a
// live holder is never more than a third of the way to looking expired.
func lockRenewInterval() time.Duration {
	if interval := lockTTL / 3; interval > 0 {
		return interval
	}
	return time.Millisecond
}

// lockWait is how long AcquireLock waits on a busy lock; a var so tests can shorten it.
var lockWait = 10 * time.Second

// lockGOOS and openLockExcl are test seams for the Windows contention path below.
var (
	lockGOOS     = runtime.GOOS
	openLockExcl = func(path string) (*os.File, error) {
		return os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	}
)

// lockContended reports whether an exclusive create failed because another process
// holds — or is just releasing — the lock. On Windows a lock file whose removal is
// still pending (another process deleted it while a third had it open to check
// staleness) answers the create with "Access is denied", not "exists"; that is the
// same busy lock and must be retried, not reported (gofer-r7am, seen in a full
// Windows run of TestTrackerLockContention).
func lockContended(err error) (contended, readable bool) {
	if errors.Is(err, os.ErrExist) {
		return true, true
	}
	if lockGOOS == "windows" && errors.Is(err, os.ErrPermission) {
		return true, false
	}
	return false, false
}

type lockBody struct {
	PID  int    `json:"pid"`
	Host string `json:"host"`
	At   string `json:"at"`
	// Seq makes every acquisition's body unique, even two in one process within the
	// clock's resolution (coarse on Windows): waiters tell a new holder by the body,
	// and Release only removes the exact body it wrote.
	Seq uint64 `json:"seq,omitempty"`
}

var lockSeq atomic.Uint64

type Lock struct {
	path string
	body []byte
	stop chan struct{}
	done chan struct{}
	// once makes Release idempotent: a second call must not close stop twice.
	once sync.Once
}

var errLockChanged = errors.New("tracker lock ownership changed")

func (s *Store) AcquireLock() (*Lock, error) {
	path := filepath.Join(s.Dir, ".local", "lock")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	host, err := os.Hostname()
	if err != nil {
		return nil, err
	}
	body, err := json.Marshal(lockBody{PID: os.Getpid(), Host: host, At: Now(), Seq: lockSeq.Add(1)})
	if err != nil {
		return nil, err
	}
	body = append(body, '\n')
	// The deadline bounds how long one holder may keep the lock, not the whole wait:
	// every time the waiter sees a different holder the lock is making progress, so
	// the wait restarts. A fixed overall deadline let a waiter that kept losing the
	// race to a re-acquiring holder report "busy" on a live lock (gofer-rgnw).
	deadline := time.Now().Add(lockWait)
	var seen []byte
	for {
		f, err := openLockExcl(path)
		if err == nil {
			if _, err = f.Write(body); err == nil {
				err = f.Sync()
			}
			closeErr := f.Close()
			if err == nil {
				err = closeErr
			}
			if err != nil {
				os.Remove(path)
				return nil, err
			}
			l := &Lock{path: path, body: body, stop: make(chan struct{}), done: make(chan struct{})}
			go l.renew()
			return l, nil
		}
		contended, readable := lockContended(err)
		if !contended {
			return nil, err
		}
		if !readable {
			// A pending delete: nothing to inspect, just wait for it to go.
			if time.Now().After(deadline) {
				return nil, fmt.Errorf("tracker lock busy: %s", path)
			}
			time.Sleep(10 * time.Millisecond)
			continue
		}
		stale, old, err := staleLock(path)
		if err == nil && !bytes.Equal(old, seen) {
			seen = old
			deadline = time.Now().Add(lockWait)
		}
		if err == nil && stale {
			if removeErr := removeMatchingLock(path, old); removeErr != nil && !errors.Is(removeErr, errLockChanged) {
				return nil, fmt.Errorf("reclaim expired tracker lock: %w", removeErr)
			}
			continue
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("tracker lock busy: %s", path)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// staleLock reports whether the lock at path may be reclaimed, with its content.
//
// A lock expires only when nothing about it was refreshed for lockTTL: both the
// acquisition time in the body and the file's own mtime — which the holder's renewer
// keeps moving — must be older. Taking the newer of the two can only make a lock look
// younger than its content claims, so a clock that runs ahead (another machine sharing
// the tracker) delays a reclaim instead of stealing a live lock.
func staleLock(path string) (bool, []byte, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return false, nil, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return false, data, err
	}
	last := info.ModTime()
	var body lockBody
	if json.Unmarshal(data, &body) == nil {
		if at, err := time.Parse(time.RFC3339Nano, body.At); err == nil && at.After(last) {
			last = at
		}
	}
	return time.Since(last) > lockTTL, data, nil
}

// renew refreshes the lock file for as long as the lock is held.
//
// The holder's own goroutine may sit in a slow write or be off the CPU for longer than
// lockTTL — on a loaded Windows runner a 100-iteration contention test once took 89s —
// and a contender then reclaimed the lock as expired while its owner was still inside
// the critical section. The owner's Release failed with errLockChanged, and two writers
// could interleave (gofer-8jw3).
//
// Only the file's mtime is touched, never its content: a refresh cannot be mistaken for
// a new owner, and one that lands on a lock another process has taken in the meantime
// only makes that live lock look younger. A crashed or stopped holder stops refreshing,
// so its lock still expires lockTTL after its last refresh.
func (l *Lock) renew() {
	defer close(l.done)
	ticker := time.NewTicker(lockRenewInterval())
	defer ticker.Stop()
	for {
		select {
		case <-l.stop:
			return
		case <-ticker.C:
			now := time.Now()
			// Best effort: a refresh that fails only costs the holder grace time.
			_ = os.Chtimes(l.path, now, now)
		}
	}
}

func (l *Lock) Release() error {
	l.once.Do(func() { close(l.stop) })
	<-l.done
	return removeMatchingLock(l.path, l.body)
}

// A contender may be reading the file when Windows attempts removal. Retry only
// that local sharing window, checking ownership again before every attempt.
func removeMatchingLock(path string, expected []byte) error {
	deadline := time.Now().Add(time.Second)
	for {
		current, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err == nil && !bytes.Equal(current, expected) {
			return errLockChanged
		}
		if err == nil {
			err = os.Remove(path)
			if err == nil || errors.Is(err, os.ErrNotExist) {
				return nil
			}
		}
		if time.Now().After(deadline) {
			return err
		}
		time.Sleep(5 * time.Millisecond)
	}
}
