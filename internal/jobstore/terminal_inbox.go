package jobstore

import "fmt"

// ListTerminalInboxJobs returns the newest limit jobs of status projected onto the narrow
// column set needed by inbox.TerminalCards / job.HumanSubmitted. Skipping the ~70 wide
// JSON / log-summary columns (rendered_command, result_json, commits_json, usage_json, ...)
// and checking follow-up lineage in SQL avoids reading megabytes of SQLite overflow pages
// and eliminates the N+1 source_job_id lookups on every /v1/today and /v1/inbox read.
func (s *Store) ListTerminalInboxJobs(status string, limit int, requireNoFollowup bool) ([]JobRecord, error) {
	if limit <= 0 {
		limit = DefaultListLimit
	}
	const baseSQL = `WITH recent AS (
	SELECT
		id,
		project_key,
		status,
		COALESCE(channel, '') AS channel,
		COALESCE(source_session_id, '') AS source_session_id,
		COALESCE(auto_resume_attempt, 0) AS auto_resume_attempt,
		COALESCE(fell_back_from, '') AS fell_back_from,
		COALESCE(auto_resumed_by, '') AS auto_resumed_by,
		COALESCE(fell_back_to, '') AS fell_back_to,
		COALESCE(tags_json, '') AS tags_json,
		started_at,
		COALESCE(ended_at, 0) AS ended_at,
		COALESCE(error, '') AS error,
		COALESCE(schedule_id, '') AS schedule_id,
		COALESCE(result_decision, '') AS result_decision,
		CASE WHEN request_json LIKE '%notify_session%' THEN COALESCE(request_json, '') ELSE '' END AS request_json
	FROM jobs
	WHERE status = ?
	ORDER BY started_at DESC, id DESC
	LIMIT ?
)
SELECT
	id, project_key, status, channel, source_session_id,
	auto_resume_attempt, fell_back_from, auto_resumed_by, fell_back_to,
	tags_json, started_at, ended_at, error, schedule_id, result_decision, request_json
FROM recent
WHERE ended_at > 0`

	query := baseSQL
	if requireNoFollowup {
		query += ` AND auto_resumed_by = '' AND fell_back_to = '' AND NOT EXISTS (SELECT 1 FROM jobs nxt WHERE nxt.source_job_id = recent.id)`
	}

	rows, err := s.db.Query(query, status, limit)
	if err != nil {
		return nil, fmt.Errorf("jobstore: list terminal inbox jobs: %w", err)
	}
	defer rows.Close()

	out := make([]JobRecord, 0, limit)
	for rows.Next() {
		var r JobRecord
		if err := rows.Scan(
			&r.ID, &r.ProjectKey, &r.Status, &r.Channel, &r.SourceSessionID,
			&r.AutoResumeAttempt, &r.FellBackFrom, &r.AutoResumedBy, &r.FellBackTo,
			&r.TagsJSON, &r.StartedAt, &r.EndedAt, &r.Error, &r.ScheduleID, &r.ResultDecision, &r.RequestJSON,
		); err != nil {
			return nil, fmt.Errorf("jobstore: scan terminal inbox job: %w", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("jobstore: iterate terminal inbox jobs: %w", err)
	}
	return out, nil
}
