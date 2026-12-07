package jobstore

import (
	"bytes"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gookit/goutil/x/assert"
)

// captureSlog routes the default logger into a buffer for the test and restores it after.
func captureSlog(t *testing.T) *lockedBuf {
	t.Helper()
	buf := &lockedBuf{}
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return buf
}

type lockedBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// slowHolder is a named function so the log's caller field can be asserted.
func slowHolder(s *Store, locked chan<- struct{}, release <-chan struct{}) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	close(locked)
	<-release
}

func TestWriteLockLogsSlowWaitAndHold(t *testing.T) {
	prevW, prevH := lockWaitSlow, lockHoldSlow
	lockWaitSlow, lockHoldSlow = 20*time.Millisecond, 20*time.Millisecond
	t.Cleanup(func() { lockWaitSlow, lockHoldSlow = prevW, prevH })
	logs := captureSlog(t)
	s := openTest(t)

	locked, release := make(chan struct{}), make(chan struct{})
	go slowHolder(s, locked, release)
	<-locked
	got := make(chan struct{})
	go func() {
		s.writeMu.Lock()
		s.writeMu.Unlock()
		close(got)
	}()
	time.Sleep(80 * time.Millisecond) // the waiter must really wait past the threshold
	close(release)
	<-got

	out := logs.String()
	assert.StrContains(t, out, "store.lock_wait_slow")
	assert.StrContains(t, out, "store.lock_hold_slow")
	assert.StrContains(t, out, "holder=jobstore.slowHolder")
	assert.StrContains(t, out, "caller=jobstore.TestWriteLockLogsSlowWaitAndHold")
}

func TestWriteLockFastPathIsSilent(t *testing.T) {
	logs := captureSlog(t)
	s := openTest(t)
	for i := 0; i < 50; i++ {
		s.writeMu.Lock()
		s.writeMu.Unlock()
	}
	assert.False(t, strings.Contains(logs.String(), "store.lock_"))
}

// TestHotQueriesUseIndexes pins the access path of the queries behind the slow routes: a
// workflow's step-jobs, one status newest first, the child of a workflow step. Each used to scan
// the whole table.
func TestHotQueriesUseIndexes(t *testing.T) {
	s := openTest(t)
	cases := []struct{ query, index string }{
		{`SELECT id FROM jobs WHERE workflow_id = 'w' ORDER BY step_index ASC, id ASC`, "idx_jobs_workflow_id"},
		{`SELECT id FROM jobs WHERE status = 'needs_review' ORDER BY started_at DESC, id DESC LIMIT 500`, "idx_jobs_status_started"},
		{`SELECT id FROM workflows WHERE parent_workflow_id = 'w' AND parent_step_index = 1 ORDER BY created_at DESC, rowid DESC LIMIT 1`, "idx_workflows_parent"},
	}
	for _, tc := range cases {
		rows, err := s.db.Query("EXPLAIN QUERY PLAN " + tc.query)
		assert.NoErr(t, err)
		var plan []string
		for rows.Next() {
			var id, parent, notused int
			var detail string
			assert.NoErr(t, rows.Scan(&id, &parent, &notused, &detail))
			plan = append(plan, detail)
		}
		assert.NoErr(t, rows.Err())
		_ = rows.Close()
		assert.StrContains(t, strings.Join(plan, "; "), tc.index)
	}
}
