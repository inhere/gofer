package work

import (
	"log/slog"
	"strings"

	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/jobstore"
)

// A work item follows its goal, not the session it happens to be on: once every issue it links is
// closed the goal is met, and what a session does next is somebody else's work. The item then keeps
// the status it has instead of being derived into active / needs me turn after turn, and the journal
// says so once. It stays open until its flow settles (closeIfFlowSettled closes it then), and 「等我」
// keeps the stranded-flow card of a flow still in the middle (stage.WaitOrphan).

// issuesSettledKey is the work_kv marker of "this item was already told that its issues are closed".
// Its value is the issue set together with the status then: linking another issue, or a status that
// moved on, makes the next settling news again; an item whose issue is open again loses the mark.
func issuesSettledKey(id string) string { return "issues_settled:" + id }

// noteIssuesSettled reports whether the item must keep its status as it is because every issue it
// links is closed, and journals that once (per issue set and status). Only a status the sessions
// would otherwise move — active or needs me — is worth telling: any other status is not derived
// from them in the first place.
func (s *Service) noteIssuesSettled(w jobstore.WorkItem) bool {
	issues, all := s.store.AllLinkedIssuesClosed(w.ID)
	if !all {
		if v, err := s.store.GetWorkKV(issuesSettledKey(w.ID)); err == nil && v != "" {
			_ = s.store.SetWorkKV(issuesSettledKey(w.ID), "")
		}
		return false
	}
	lang := s.lang(w.ProjectKey)
	list := joinLocalized(lang, "work.journal.completion_join", issues)
	mark := w.Status + "|" + list
	v, err := s.store.GetWorkKV(issuesSettledKey(w.ID))
	if err != nil || v == mark {
		return true // a store that cannot answer still keeps the item where it is
	}
	if err := s.store.SetWorkKV(issuesSettledKey(w.ID), mark); err != nil {
		slog.Warn("work.issue_settled_mark_failed", "event", "work.issue_settled_mark_failed", "id", w.ID, "err", err)
		return true
	}
	if st := strings.TrimSpace(w.Status); st != jobstore.WorkActive && st != jobstore.WorkNeedsMe {
		return true
	}
	if _, err := s.store.AppendWorkJournal(w.ID, jobstore.WorkJournalNote,
		i18n.T(lang, "work.journal.issues_settled", "issues", list), "system"); err != nil {
		slog.Warn("work.journal_failed", "event", "work.journal_failed", "id", w.ID, "err", err)
	}
	return true
}
