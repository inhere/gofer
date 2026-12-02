package stage

import (
	"sync"
	"time"
)

// The 「等我」 list is read by every today / inbox / seat view, and a flow's cards need git
// (ancestry of a commit, a file at a commit). The helpers below keep that work from being redone
// per request and from being run by several requests at once.

// memoCap bounds a memo's entry count: past it the map is dropped and refilled, so a long-lived
// server never grows it without limit.
const memoCap = 1024

// memo is a small concurrency-safe map with an optional entry lifetime. ttl 0 keeps entries
// until the cap resets the map (for facts that never change).
type memo[K comparable, V any] struct {
	mu sync.Mutex
	m  map[K]memoEntry[V]
}

type memoEntry[V any] struct {
	v  V
	at time.Time
}

func (c *memo[K, V]) get(k K, now time.Time, ttl time.Duration) (v V, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, found := c.m[k]
	if !found || (ttl > 0 && now.Sub(e.at) >= ttl) {
		return v, false
	}
	return e.v, true
}

func (c *memo[K, V]) put(k K, v V, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil || len(c.m) >= memoCap {
		c.m = map[K]memoEntry[V]{}
	}
	c.m[k] = memoEntry[V]{v: v, at: now}
}

// flight runs one computation per key at a time: a caller that arrives while the same key is
// being computed waits for that run and shares its answer instead of starting its own. It caches
// nothing once the run is over, so every later call sees fresh facts.
type flight[V any] struct {
	mu    sync.Mutex
	calls map[string]*flightCall[V]
}

type flightCall[V any] struct {
	done chan struct{}
	// shared counts the callers that joined this run instead of starting their own.
	shared int
	v      V
	err    error
}

func (f *flight[V]) do(key string, fn func() (V, error)) (V, error) {
	f.mu.Lock()
	if c, ok := f.calls[key]; ok {
		c.shared++
		f.mu.Unlock()
		<-c.done
		return c.v, c.err
	}
	if f.calls == nil {
		f.calls = map[string]*flightCall[V]{}
	}
	c := &flightCall[V]{done: make(chan struct{})}
	f.calls[key] = c
	f.mu.Unlock()

	defer func() {
		f.mu.Lock()
		delete(f.calls, key)
		f.mu.Unlock()
		close(c.done)
	}()
	c.v, c.err = fn()
	return c.v, c.err
}

type ancestryKey struct{ dir, anc, desc string }

type repoCmdKey struct{ dir, rel, rev string }

type repoCmdVal struct{ cmd, source string }

type verifyRepoKey struct{ project, commit string }

// factTTL is how long a read that may change (a file at a commit that git could not read a
// moment ago, which repository holds a commit) is kept.
const factTTL = time.Minute
