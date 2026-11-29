package jobstore

import (
	"fmt"
	"strings"

	"github.com/inhere/gofer/internal/util"
)

// SubmittedBySessionTag mirrors job.TagSubmittedBySession (job imports jobstore, so the
// constant cannot be shared by import; a sessionrelay test pins the two together).
const SubmittedBySessionTag = "submitted_by_session:"

// likeEscaper escapes the LIKE wildcards of a value matched with ESCAPE '\'.
var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

// CountActiveJobsBySourceSession counts the jobs this one session submitted
// (jobs.source_session_id, or the submitted_by_session:<sid> tag the server stamps on a
// user-credential submit that carries X-Gofer-Session-Id: a plain `job run` from the
// session never sets source_session_id) that are still in flight and started at or after
// `since` (unix seconds; 0 = no lower bound). It never looks at the caller, so another terminal session sharing the same
// caller does not count. A resident session job (one carrying session state)
// parked in awaiting_input is excluded: it is itself waiting for a person, not
// work someone is watching. An empty sessionID counts nothing.
func (s *Store) CountActiveJobsBySourceSession(sessionID string, since int64) (int, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return 0, nil
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(supervisedJobStatuses)), ",")
	q := `SELECT COUNT(*) FROM jobs WHERE (source_session_id = ? OR tags_json LIKE ? ESCAPE '\') AND started_at >= ? AND status IN (` + placeholders + `)
AND NOT (status = 'awaiting_input' AND COALESCE(session_state_json,'') <> '')`
	args := make([]any, 0, util.CapSum(len(supervisedJobStatuses), 3))
	// The tag is a quoted JSON element, so a longer id sharing the prefix cannot match. The
	// LIKE only runs on rows already narrowed by started_at (idx_jobs_started) and the few
	// in-flight statuses, so it costs a scan of the recent active window, not of the table.
	args = append(args, sessionID, `%"`+likeEscaper.Replace(SubmittedBySessionTag+sessionID)+`"%`, since)
	for _, st := range supervisedJobStatuses {
		args = append(args, st)
	}
	var n int
	if err := s.db.QueryRow(q, args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("jobstore: count active jobs by source session: %w", err)
	}
	return n, nil
}
