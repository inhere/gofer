package jobstore

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/gookit/goutil/x/assert"
)

// TestPlanWatchRoundTripAndRelease: a watch note survives a write/read, pausing again
// replaces it, and releasing the pause drops the reason and the deadline.
func TestPlanWatchRoundTripAndRelease(t *testing.T) {
	s := openTest(t)
	assert.NoErr(t, s.InsertPlan(Plan{PlanID: "plan-w", Status: PlanOpen, CreatedAt: 1, UpdatedAt: 1}))

	assert.NoErr(t, s.SetPlanWatch("plan-w", "watch the rollout", 5000))
	p, _, _ := s.GetPlan("plan-w")
	assert.True(t, p.Paused)
	assert.Eq(t, "watch the rollout", p.PausedReason)
	assert.Eq(t, int64(5000), p.PausedUntil)

	assert.NoErr(t, s.SetPlanWatch("plan-w", "", 9000))
	p, _, _ = s.GetPlan("plan-w")
	assert.Eq(t, "", p.PausedReason)
	assert.Eq(t, int64(9000), p.PausedUntil)

	assert.NoErr(t, s.SetPlanPaused("plan-w", false))
	p, _, _ = s.GetPlan("plan-w")
	assert.False(t, p.Paused)
	assert.Eq(t, "", p.PausedReason)
	assert.Eq(t, int64(0), p.PausedUntil)
}

// TestListPlansWatchDue: only a paused plan with a passed deadline that is not done or
// archived is due.
func TestListPlansWatchDue(t *testing.T) {
	s := openTest(t)
	for _, id := range []string{"due", "future", "nodeadline", "done", "released"} {
		assert.NoErr(t, s.InsertPlan(Plan{PlanID: id, Status: PlanOpen, CreatedAt: 1, UpdatedAt: 1}))
	}
	assert.NoErr(t, s.SetPlanWatch("due", "r", 100))
	assert.NoErr(t, s.SetPlanWatch("future", "r", 900))
	assert.NoErr(t, s.SetPlanWatch("nodeadline", "r", 0))
	assert.NoErr(t, s.SetPlanWatch("done", "r", 100))
	assert.NoErr(t, s.SetPlanStatus("done", PlanDone, -1))
	assert.NoErr(t, s.SetPlanWatch("released", "r", 100))
	assert.NoErr(t, s.SetPlanPaused("released", false))

	got, err := s.ListPlansWatchDue(500, 0)
	assert.NoErr(t, err)
	assert.Eq(t, 1, len(got))
	assert.Eq(t, "due", got[0].PlanID)
}

// TestPlanWatchColumnsMigrateOnOldDB: a database built from a release that has no watch
// columns gains them on open and takes a watch note.
func TestPlanWatchColumnsMigrateOnOldDB(t *testing.T) {
	ddl, err := os.ReadFile(filepath.Join("testdata", "schema-v0.223.0.sql"))
	assert.NoErr(t, err)
	path := filepath.Join(t.TempDir(), "gofer.db")
	raw, err := sql.Open("sqlite", path)
	assert.NoErr(t, err)
	_, err = raw.Exec(string(ddl))
	assert.NoErr(t, err)
	_, err = raw.Exec(`INSERT INTO plans (plan_id, status, created_at, updated_at) VALUES ('old','open',1,1)`)
	assert.NoErr(t, err)
	assert.NoErr(t, raw.Close())

	s, err := Open(path)
	assert.NoErr(t, err)
	t.Cleanup(func() { _ = s.Close() })
	p, ok, err := s.GetPlan("old")
	assert.NoErr(t, err)
	assert.True(t, ok)
	assert.Eq(t, "", p.PausedReason)
	assert.Eq(t, int64(0), p.PausedUntil)
	assert.NoErr(t, s.SetPlanWatch("old", "later", 77))
	p, _, _ = s.GetPlan("old")
	assert.Eq(t, int64(77), p.PausedUntil)
}
