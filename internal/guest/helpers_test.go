package guest

import (
	"context"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/inhere/gofer/internal/guest/guesttest"
	"github.com/inhere/gofer/internal/jobstore"
)

type env struct {
	t      *testing.T
	svc    *Service
	store  *jobstore.Store
	owners *guesttest.Owners
	mailer *guesttest.Mailer
	clock  *atomic.Int64 // unix seconds
	dir    string
}

func (e *env) advance(d time.Duration) { e.clock.Add(int64(d / time.Second)) }

// newEnv builds a service over a fresh store with a fake clock, an owner "alice" owning session
// "sess-1", and a recording mailer that also writes the letters as mail rows.
func newEnv(t *testing.T) *env {
	t.Helper()
	dir := t.TempDir() // first: cleanups run last-in-first-out, so the store closes before it is removed
	store, err := jobstore.Open(filepath.Join(dir, "gofer.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	e := &env{t: t, store: store, dir: dir, owners: guesttest.NewOwners().Allow("alice", "sess-1"),
		mailer: &guesttest.Mailer{Store: store}, clock: &atomic.Int64{}}
	e.clock.Store(1_800_000_000)
	now := func() time.Time { return time.Unix(e.clock.Load(), 0) }
	store.SetClock(now)
	e.svc = New(Config{Store: store, Mailer: e.mailer, Owners: e.owners, Dir: dir, Now: now,
		Scan: func(text string) []string {
			if strings.Contains(text, "SECRET-VALUE") {
				return []string{"test-secret"}
			}
			return nil
		}})
	return e
}

func (e *env) open(title string) (Group, string) {
	e.t.Helper()
	g, invite, err := e.svc.Open(context.Background(), OpenInput{Owner: "alice", Project: "demo", SessionID: "sess-1", Title: title})
	if err != nil {
		e.t.Fatalf("Open: %v", err)
	}
	return g, invite
}

func (e *env) join(g Group, invite, name string) (Member, string) {
	e.t.Helper()
	m, tok, err := e.svc.Join(context.Background(), g.ID, invite, name, "test-client", "10.0.0."+name)
	if err != nil {
		e.t.Fatalf("Join(%s): %v", name, err)
	}
	return m, tok
}

func (e *env) auth(g Group, tok string) (Group, Member) {
	e.t.Helper()
	gg, m, err := e.svc.Authenticate(context.Background(), g.ID, tok)
	if err != nil {
		e.t.Fatalf("Authenticate: %v", err)
	}
	return gg, m
}
