package work

import (
	"log/slog"

	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/jobstore"
)

// Wrapping a work item up when its flow ends (plan 2026-12-02 batch 26 §0.1): a flow that has
// reached done and whose linked issues are all closed needs no person to close the item — gofer
// does it, and the journal says so as `system:stage`. An item whose status a person (or a
// session's own report) set is left alone, and so is one with no issue link: the flow only
// speaks for the item when the tracker says the work is over.

// stageCloseBy is the journal actor when gofer closes an item because its flow finished.
const stageCloseBy = "system:stage"

// AutoCloseStageDone applies the rule to one item whose flow has just finished (the stage
// service's settle hook). It never blocks the flow's own write: an error is logged.
func (s *Service) AutoCloseStageDone(id string) { s.closeIfFlowSettled(id) }

// AutoCloseOnIssueClosed applies the same rule to the open items that link issueID, which has
// just been written closed in the tracker mirror (the store's TrackerIssueClosedHook): the
// other order of the rule, a flow that finished before its issue was closed. An item whose flow
// is not done, or that still links an open issue, is left alone by the rule itself.
func (s *Service) AutoCloseOnIssueClosed(issueID string) {
	items, err := s.store.WorkItemsLinkedToIssue(issueID)
	if err != nil {
		slog.Warn("work.issue_closed_lookup_failed", "event", "work.issue_closed_lookup_failed", "issue", issueID, "err", err)
		return
	}
	for _, w := range items {
		s.closeIfFlowSettled(w.ID)
	}
}

// closeIfFlowSettled closes an open, auto-status item when its flow is done and every issue it
// is linked to is closed. Anything else is not its business and nothing is written.
func (s *Service) closeIfFlowSettled(id string) {
	w, ok, err := s.store.GetWorkItem(id)
	if err != nil || !ok {
		return
	}
	if w.StatusSource != jobstore.WorkSourceAuto || jobstore.WorkStatusFinal(w.Status) || w.Status == jobstore.WorkCaptured || w.MergedInto != "" {
		return
	}
	ws, found, err := s.store.GetWorkStage(id)
	if err != nil || !found || ws.Status != jobstore.StageDone {
		return
	}
	issues, ok := s.store.AllLinkedIssuesClosed(id)
	if !ok {
		return
	}
	st, src := jobstore.WorkDone, jobstore.WorkSourceAuto
	p := jobstore.WorkItemPatch{Status: &st, StatusSource: &src, Quiet: true}
	if _, _, err := s.store.UpdateWorkItem(id, p, 0, stageCloseBy); err != nil {
		slog.Warn("work.stage_close_failed", "event", "work.stage_close_failed", "id", id, "err", err)
		return
	}
	lang := s.lang(w.ProjectKey)
	if _, err := s.store.AppendWorkJournal(id, jobstore.WorkJournalStatus,
		i18n.T(lang, "work.journal.stage_close", "done", joinLocalized(lang, "work.journal.completion_join", issueLines(lang, issues)),
			"label", i18n.T(lang, "work.journal.completion_label_done")), stageCloseBy); err != nil {
		slog.Warn("work.journal_failed", "event", "work.journal_failed", "id", id, "err", err)
	}
}

// issueLines renders each issue as the journal says it ("issue <id> is closed").
func issueLines(lang i18n.Lang, issues []string) []string {
	out := make([]string, 0, len(issues))
	for _, issue := range issues {
		out = append(out, i18n.T(lang, "work.journal.completion_issue", "ref", issue))
	}
	return out
}
