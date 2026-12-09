package guest

import (
	"strings"
	"sync"
	"time"
)

// hub is the in-process notifier of new messages and state changes (D15: not pushhub, which has
// no per-visitor isolation). A waiter takes the channel of its key, re-checks its condition and
// blocks on the channel; a notify closes the channel and installs a fresh one. Keys are
// "<group>|<member>" for one member's conversation and "<group>|*" for the owner side of a group.
type hub struct {
	mu   sync.Mutex
	chs  map[string]chan struct{}
	conn map[string]int // "<group>|<member>|<kind>" -> open connections
	grp  map[string]int // "<group>" -> open visitor connections
	own  map[string]int // "<group>|<caller>" -> open owner polls
}

func newHub() *hub {
	return &hub{chs: map[string]chan struct{}{}, conn: map[string]int{}, grp: map[string]int{}, own: map[string]int{}}
}

func hubKey(group, member string) string { return group + "|" + member }

// watch returns the channel that will be closed by the next notify of the key.
func (h *hub) watch(key string) <-chan struct{} {
	h.mu.Lock()
	defer h.mu.Unlock()
	ch, ok := h.chs[key]
	if !ok {
		ch = make(chan struct{})
		h.chs[key] = ch
	}
	return ch
}

func (h *hub) notify(keys ...string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, k := range keys {
		if ch, ok := h.chs[k]; ok {
			close(ch)
			delete(h.chs, k)
		}
	}
}

// notifyGroup wakes every waiter of a group (a state change: close, kick, leave, delete).
func (h *hub) notifyGroup(group string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for k, ch := range h.chs {
		if strings.HasPrefix(k, group+"|") {
			close(ch)
			delete(h.chs, k)
		}
	}
}

// ConnKind is a kind of visitor connection with its own quota.
type ConnKind string

const (
	ConnPoll   ConnKind = "poll"
	ConnSocket ConnKind = "ws"
)

// acquire registers one connection of a member; it fails with ErrRateLimited above the member's
// quota of that kind or the group's total (members x 3). The returned func releases it (idempotent).
func (h *hub) acquire(group, member string, kind ConnKind, l Limits) (func(), error) {
	perMember := l.PollsPerMember
	if kind == ConnSocket {
		perMember = l.SocketsPerMember
	}
	key := group + "|" + member + "|" + string(kind)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.conn[key] >= perMember || h.grp[group] >= l.MaxMembers*3 {
		return nil, ErrRateLimited
	}
	h.conn[key]++
	h.grp[group]++
	var once sync.Once
	return func() {
		once.Do(func() {
			h.mu.Lock()
			defer h.mu.Unlock()
			h.conn[key]--
			h.grp[group]--
			if h.conn[key] <= 0 {
				delete(h.conn, key)
			}
			if h.grp[group] <= 0 {
				delete(h.grp, group)
			}
		})
	}, nil
}

// acquireOwner registers one owner-side long poll (per caller per group).
func (h *hub) acquireOwner(group, caller string, max int) (func(), error) {
	key := group + "|" + caller
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.own[key] >= max {
		return nil, ErrRateLimited
	}
	h.own[key]++
	var once sync.Once
	return func() {
		once.Do(func() {
			h.mu.Lock()
			defer h.mu.Unlock()
			if h.own[key]--; h.own[key] <= 0 {
				delete(h.own, key)
			}
		})
	}, nil
}

// keyed is a set of mutexes by key (per group, per member).
type keyed struct {
	mu sync.Mutex
	m  map[string]*keyedMu
}

type keyedMu struct {
	sync.Mutex
	refs int
}

func newKeyed() *keyed { return &keyed{m: map[string]*keyedMu{}} }

// lock takes the mutex of key and returns the unlock func; entries are dropped when unused.
func (k *keyed) lock(key string) func() {
	k.mu.Lock()
	e := k.m[key]
	if e == nil {
		e = &keyedMu{}
		k.m[key] = e
	}
	e.refs++
	k.mu.Unlock()
	e.Lock()
	return func() {
		e.Unlock()
		k.mu.Lock()
		if e.refs--; e.refs == 0 {
			delete(k.m, key)
		}
		k.mu.Unlock()
	}
}

// limiter is a small fixed-window counter: at most n events per window per key.
type limiter struct {
	mu     sync.Mutex
	window time.Duration
	hits   map[string][]time.Time
}

func newLimiter(window time.Duration) *limiter {
	return &limiter{window: window, hits: map[string][]time.Time{}}
}

func (l *limiter) allow(key string, n int, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	cut := now.Add(-l.window)
	kept := l.hits[key][:0]
	for _, t := range l.hits[key] {
		if t.After(cut) {
			kept = append(kept, t)
		}
	}
	if len(kept) >= n {
		l.hits[key] = kept
		return false
	}
	l.hits[key] = append(kept, now)
	return true
}

// gc drops keys with no recent hit (called by the sweep).
func (l *limiter) gc(now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	cut := now.Add(-l.window)
	for k, ts := range l.hits {
		if len(ts) == 0 || !ts[len(ts)-1].After(cut) {
			delete(l.hits, k)
		}
	}
}
