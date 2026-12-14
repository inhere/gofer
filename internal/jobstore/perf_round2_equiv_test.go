package jobstore

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"github.com/gookit/goutil/testutil/assert"
)

// perf round 2 (gofer-9bhs): the 「自上次打开」 counts and the by-type event read were table
// scans (a function around ended_at; no index on job_events.type). The old queries are kept
// here as references; the new ones must answer the same on odd data and use the indexes.

const refOutcomesSelect = `SELECT
  COALESCE(SUM(CASE WHEN status='done' THEN 1 ELSE 0 END),0),
  COALESCE(SUM(CASE WHEN status IN ('failed','timeout') THEN 1 ELSE 0 END),0),
  COALESCE(SUM(CASE WHEN json_valid(commits_json) AND json_type(commits_json)='array' THEN json_array_length(commits_json) ELSE 0 END),0)
  FROM jobs WHERE COALESCE(ended_at,0) >= ? AND COALESCE(ended_at,0) > 0`

func refJobOutcomes(t testing.TB, s *Store, since int64, projects []string, scoped bool) JobOutcomeCounts {
	t.Helper()
	var out JobOutcomeCounts
	if scoped && len(projects) == 0 {
		return out
	}
	q, args := refOutcomesSelect, []any{since}
	if scoped {
		q += ` AND project_key IN (` + strings.TrimSuffix(strings.Repeat("?,", len(projects)), ",") + `)`
		for _, p := range projects {
			args = append(args, p)
		}
	}
	assert.NoErr(t, s.db.QueryRow(q, args...).Scan(&out.Done, &out.Failed, &out.Commits))
	return out
}

func refListJobEventsByType(t testing.TB, s *Store, eventType string, sinceAt int64) []JobEvent {
	t.Helper()
	// The old query text, unchanged: the planner now picks the index for it, so the reference
	// ignores the index to stay a real table scan.
	q := selectEventCols + " NOT INDEXED WHERE type = ?"
	args := []any{eventType}
	if sinceAt > 0 {
		q += " AND at >= ?"
		args = append(args, sinceAt)
	}
	q += " ORDER BY seq DESC"
	rows, err := s.db.Query(q, args...)
	assert.NoErr(t, err)
	defer rows.Close()
	var out []JobEvent
	for rows.Next() {
		ev, err := scanEvent(rows)
		assert.NoErr(t, err)
		out = append(out, ev)
	}
	assert.NoErr(t, rows.Err())
	return out
}

func TestJobOutcomesSinceMatchesCoalesceScan(t *testing.T) {
	s := openTest(t)
	rng := rand.New(rand.NewSource(7))
	statuses := []string{"done", "failed", "timeout", "cancelled", "running", "queued"}
	commits := []string{`["a"]`, `["a","b","c"]`, `[]`, `{"x":1}`, `not json`, `""`}
	for i := 0; i < 300; i++ {
		rec := sampleJob(fmt.Sprintf("j%03d", i), []string{"alpha", "beta", "gamma", ""}[rng.Intn(4)], int64(i))
		rec.Status = statuses[rng.Intn(len(statuses))]
		rec.CommitsJSON = commits[rng.Intn(len(commits))]
		// ended_at: unset (NULL/0), then a coarse grid so ties on the boundary happen.
		switch rng.Intn(4) {
		case 0:
			rec.EndedAt = 0
		default:
			rec.EndedAt = int64(rng.Intn(20)) * 10
		}
		assert.NoErr(t, s.UpsertJob(rec))
	}
	// A row whose ended_at is NULL (not 0): a hand-made row, the column has no NOT NULL.
	_, err := s.db.Exec(`INSERT INTO jobs (id, project_key, agent, runner, status, exit_code, result_dir, request_json, started_at, ended_at, updated_at)
	  VALUES ('null-end','alpha','claude','local','done',0,'/r','{}',1,NULL,1)`)
	assert.NoErr(t, err)

	projectSets := [][]string{nil, {}, {"alpha"}, {"alpha", "beta"}, {"nope"}, {"alpha", ""}}
	for _, since := range []int64{-5, 0, 1, 10, 55, 100, 190, 191, 1000} {
		assert.Eq(t, refJobOutcomes(t, s, since, nil, false), mustOutcomes(t, s, since))
		for _, ps := range projectSets {
			want := refJobOutcomes(t, s, since, ps, true)
			got, err := s.JobOutcomesSinceProjects(since, ps)
			assert.NoErr(t, err)
			assert.Eq(t, want, got, fmt.Sprintf("since=%d projects=%v", since, ps))
		}
	}
}

func mustOutcomes(t testing.TB, s *Store, since int64) JobOutcomeCounts {
	t.Helper()
	got, err := s.JobOutcomesSince(since)
	assert.NoErr(t, err)
	return got
}

func TestListJobEventsByTypeMatchesScan(t *testing.T) {
	s := openTest(t)
	rng := rand.New(rand.NewSource(3))
	types := []string{"job.child_wake_failed", "job.status", "job.other"}
	for i := 0; i < 400; i++ {
		_, err := s.db.Exec(`INSERT INTO job_events(job_id,type,detail_json,at) VALUES (?,?,?,?)`,
			fmt.Sprintf("j%d", rng.Intn(30)), types[rng.Intn(len(types))], `{"n":1}`, int64(rng.Intn(50)))
		assert.NoErr(t, err)
	}
	for _, ty := range append(types, "absent") {
		for _, since := range []int64{-1, 0, 1, 25, 49, 50, 1000} {
			want := refListJobEventsByType(t, s, ty, since)
			got, err := s.ListJobEventsByType(ty, since)
			assert.NoErr(t, err)
			assert.Eq(t, len(want), len(got), fmt.Sprintf("%s since=%d", ty, since))
			for i := range want {
				assert.Eq(t, want[i], got[i])
			}
		}
	}
}

func planOf(t testing.TB, s *Store, q string, args ...any) string {
	t.Helper()
	rows, err := s.db.Query(`EXPLAIN QUERY PLAN `+q, args...)
	assert.NoErr(t, err)
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		assert.NoErr(t, rows.Scan(&id, &parent, &unused, &detail))
		plan = append(plan, detail)
	}
	assert.NoErr(t, rows.Err())
	return strings.Join(plan, "\n")
}

func TestPerfRound2PlansUseIndexes(t *testing.T) {
	s := openTest(t)
	// The planner needs a populated table to prefer an index over a scan on its own: seed a
	// little and ANALYZE, like production's statistics.
	for i := 0; i < 200; i++ {
		rec := sampleJob(fmt.Sprintf("j%03d", i), "alpha", int64(i))
		rec.Status, rec.EndedAt = "done", int64(1000+i)
		assert.NoErr(t, s.UpsertJob(rec))
		_, err := s.db.Exec(`INSERT INTO job_events(job_id,type,detail_json,at) VALUES (?,?,?,?)`, rec.ID, "job.status", "{}", int64(i))
		assert.NoErr(t, err)
	}
	_, err := s.db.Exec(`ANALYZE`)
	assert.NoErr(t, err)

	plan := planOf(t, s, strings.ReplaceAll(refOutcomesSelect, "COALESCE(ended_at,0)", "ended_at"), int64(1100))
	if !strings.Contains(plan, "idx_jobs_ended") || strings.Contains(plan, "SCAN jobs") {
		t.Errorf("outcomes: idx_jobs_ended not used:\n%s", plan)
	}
	// The query text the store actually runs, not a copy of it.
	if !strings.Contains(outcomesSinceSQL, "ended_at >= ? AND ended_at > 0") || strings.Contains(outcomesSinceSQL, "COALESCE(ended_at") {
		t.Errorf("outcomesSinceSQL wraps ended_at in a function: %s", outcomesSinceSQL)
	}
	plan = planOf(t, s, outcomesSinceSQL, int64(1100))
	if !strings.Contains(plan, "idx_jobs_ended") || strings.Contains(plan, "SCAN jobs") {
		t.Errorf("outcomes (store text): idx_jobs_ended not used:\n%s", plan)
	}
	plan = planOf(t, s, outcomesSinceSQL+` AND project_key IN (?,?)`, int64(1100), "alpha", "beta")
	if !strings.Contains(plan, "idx_jobs_ended") || strings.Contains(plan, "SCAN jobs") {
		t.Errorf("outcomes in projects: idx_jobs_ended not used:\n%s", plan)
	}
	plan = planOf(t, s, listJobEventsByTypeSQL(true), "job.child_wake_failed", int64(100))
	if !strings.Contains(plan, "idx_job_events_type") || strings.Contains(plan, "SCAN job_events") {
		t.Errorf("events by type: idx_job_events_type not used:\n%s", plan)
	}
}

// BenchmarkPerfRound2 compares the old and new queries on ~40k wide jobs and 400k events.
func BenchmarkPerfRound2(b *testing.B) {
	s, err := Open(b.TempDir() + "/gofer.db")
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = s.Close() })
	const now = int64(1_800_000_000)
	rng := rand.New(rand.NewSource(1))
	wide := strings.Repeat("x", 6000)
	tx, err := s.db.Begin()
	if err != nil {
		b.Fatal(err)
	}
	for i := 0; i < 40000; i++ {
		end := now - int64(rng.Intn(120*86400))
		st := []string{"done", "done", "done", "failed", "cancelled", "timeout"}[rng.Intn(6)]
		if _, err := tx.Exec(`INSERT INTO jobs (id, project_key, agent, runner, status, exit_code, result_dir, request_json, commits_json, started_at, ended_at, updated_at)
		 VALUES (?, ?, 'claude','local',?,0,'/r',?,?,?,?,?)`, fmt.Sprintf("job-%06d", i), fmt.Sprintf("p%d", rng.Intn(8)), st, wide, `["a1","b2"]`, end-60, end, end); err != nil {
			b.Fatal(err)
		}
	}
	for i := 0; i < 400000; i++ {
		ty := "job.status"
		if i%5000 == 0 {
			ty = "job.child_wake_failed"
		}
		if _, err := tx.Exec(`INSERT INTO job_events(job_id,type,detail_json,at) VALUES (?,?,?,?)`,
			fmt.Sprintf("job-%06d", i%40000), ty, `{"x":1}`, now-int64(rng.Intn(120*86400))); err != nil {
			b.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		b.Fatal(err)
	}
	if _, err := s.db.Exec(`ANALYZE`); err != nil {
		b.Fatal(err)
	}
	since := now - 86400
	b.Run("outcomes-old", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			refJobOutcomes(b, s, since, nil, false)
		}
	})
	b.Run("outcomes-new", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			if _, err := s.JobOutcomesSince(since); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("events-old", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			refListJobEventsByType(b, s, "job.child_wake_failed", now-72*3600)
		}
	})
	b.Run("events-new", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			if _, err := s.ListJobEventsByType("job.child_wake_failed", now-72*3600); err != nil {
				b.Fatal(err)
			}
		}
	})
}
