package jobstore

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/gookit/goutil/x/assert"
)

func TestListTerminalInboxJobs(t *testing.T) {
	t.Parallel()
	s, err := Open(filepath.Join(t.TempDir(), "jobs.db"))
	assert.NoErr(t, err)
	defer s.Close()

	seed := func(r JobRecord) {
		t.Helper()
		if r.ProjectKey == "" {
			r.ProjectKey = "demo"
		}
		if r.Agent == "" {
			r.Agent = "claude"
		}
		if r.Runner == "" {
			r.Runner = "local"
		}
		if r.Channel == "" {
			r.Channel = "cli"
		}
		if r.ResultDir == "" {
			r.ResultDir = t.TempDir()
		}
		assert.NoErr(t, s.UpsertJob(r))
	}

	seed(JobRecord{ID: "j-plain-fail", Status: "failed", StartedAt: 100, EndedAt: 110, Error: "boom", RequestJSON: `{"prompt":"` + strings.Repeat("x", 4096) + `"}`})
	seed(JobRecord{ID: "j-notify-fail", Status: "failed", StartedAt: 101, EndedAt: 111, Error: "boom", RequestJSON: `{"notify_session":"sess-1","prompt":"hi"}`})
	seed(JobRecord{ID: "j-autoresumed", Status: "failed", StartedAt: 102, EndedAt: 112, Error: "boom", AutoResumedBy: "j-next"})
	seed(JobRecord{ID: "j-fellback", Status: "failed", StartedAt: 103, EndedAt: 113, Error: "boom", FellBackTo: "j-fb"})
	seed(JobRecord{ID: "j-followed", Status: "failed", StartedAt: 104, EndedAt: 114, Error: "boom"})
	seed(JobRecord{ID: "j-followup", Status: "done", StartedAt: 105, EndedAt: 115, SourceJobID: "j-followed"})
	seed(JobRecord{ID: "j-unended", Status: "failed", StartedAt: 106, EndedAt: 0, Error: "boom"})
	seed(JobRecord{ID: "j-done", Status: "done", StartedAt: 107, EndedAt: 117, ScheduleID: "sch-1"})
	_, err = s.db.Exec(`UPDATE jobs SET result_decision = 'skip' WHERE id = 'j-done'`)
	assert.NoErr(t, err)

	t.Run("failed with requireNoFollowup drops continued and keeps notify_session", func(t *testing.T) {
		got, err := s.ListTerminalInboxJobs("failed", 100, true)
		assert.NoErr(t, err)
		assert.Eq(t, 2, len(got))
		assert.Eq(t, "j-notify-fail", got[0].ID)
		assert.Contains(t, got[0].RequestJSON, `"notify_session":"sess-1"`)
		assert.Eq(t, "j-plain-fail", got[1].ID)
		assert.Eq(t, "", got[1].RequestJSON) // wide non-notify request_json is not materialized
		assert.Eq(t, "boom", got[1].Error)
	})

	t.Run("done preserves schedule and result decision fields", func(t *testing.T) {
		got, err := s.ListTerminalInboxJobs("done", 100, false)
		assert.NoErr(t, err)
		assert.Eq(t, 2, len(got))
		assert.Eq(t, "j-done", got[0].ID)
		assert.Eq(t, "sch-1", got[0].ScheduleID)
		assert.Eq(t, "skip", got[0].ResultDecision)
	})

	t.Run("query plan uses idx_jobs_status_started and idx_jobs_source_job_id", func(t *testing.T) {
		rows, err := s.db.Query(`EXPLAIN QUERY PLAN
WITH recent AS (
	SELECT id, ended_at, COALESCE(auto_resumed_by,'') AS auto_resumed_by, COALESCE(fell_back_to,'') AS fell_back_to
	FROM jobs WHERE status = 'failed' ORDER BY started_at DESC, id DESC LIMIT 100
)
SELECT id FROM recent WHERE ended_at > 0 AND auto_resumed_by = '' AND fell_back_to = ''
AND NOT EXISTS (SELECT 1 FROM jobs nxt WHERE nxt.source_job_id = recent.id)`)
		assert.NoErr(t, err)
		defer rows.Close()
		var plan []string
		for rows.Next() {
			var id, parent, notused int
			var detail string
			assert.NoErr(t, rows.Scan(&id, &parent, &notused, &detail))
			plan = append(plan, detail)
		}
		joined := strings.Join(plan, "\n")
		assert.Contains(t, joined, "idx_jobs_status_started")
		assert.Contains(t, joined, "idx_jobs_source_job_id")
	})
}
