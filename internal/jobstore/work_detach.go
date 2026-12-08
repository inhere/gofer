package jobstore

import (
	"fmt"
	"strings"

	"github.com/inhere/gofer/internal/i18n"
)

// A work item that ends (done / dropped) lets its sessions go: the current ones move to `past`,
// and their later activity no longer reaches it. The move lives here because every writer of a
// final status goes through UpdateWorkItem (a person's patch, a report, the capture box's
// dispatch, the flow's own close), so one place keeps them all honest — a session still current
// on a finished item is exactly what made a week-old item read as "in progress".

// WorkNoWorkHintKey is the work_kv key that tells one session it has just lost its work item:
// ending the item detaches it and leaves the marker, which the session's next turn reads once
// (internal/stage) to say it is on no work item now. Nothing is created automatically.
func WorkNoWorkHintKey(sid string) string { return "no-work-hint:" + strings.TrimSpace(sid) }

// detachSessionsOnFinal moves the item's current sessions to `past`, journals each move (as
// gofer's own act) and leaves every detached session the marker above. Called with writeMu held,
// right after the write that ended the item.
func (s *Store) detachSessionsOnFinal(q execer, id string, now int64) error {
	rows, err := q.Query(`SELECT session_id FROM work_item_sessions WHERE work_item_id = ? AND role = 'current' ORDER BY attached_at, session_id`, id)
	if err != nil {
		return fmt.Errorf("jobstore: list current work sessions: %w", err)
	}
	var sids []string
	for rows.Next() {
		var sid string
		if err := rows.Scan(&sid); err != nil {
			rows.Close()
			return err
		}
		sids = append(sids, sid)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	if len(sids) == 0 {
		return nil
	}
	if _, err := q.Exec(`UPDATE work_item_sessions SET role='past', detached_at=? WHERE work_item_id=? AND role='current'`, now, id); err != nil {
		return fmt.Errorf("jobstore: detach work sessions: %w", err)
	}
	lang := s.workLang(id)
	for _, sid := range sids {
		if _, err := s.appendWorkJournalOn(q, id, WorkJournalLink,
			i18n.T(lang, "jobstore.work.journal.unlink_session", "sid", shortSID(sid)), "system", now, ""); err != nil {
			return err
		}
		if _, err := q.Exec(`INSERT INTO work_kv(k, v) VALUES (?,?) ON CONFLICT(k) DO UPDATE SET v = excluded.v`,
			WorkNoWorkHintKey(sid), id); err != nil {
			return fmt.Errorf("jobstore: record no-work hint: %w", err)
		}
	}
	return nil
}
