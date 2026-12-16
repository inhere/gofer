package work

import (
	"log/slog"

	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/jobstore"
)

// heldLettersScanLimit bounds one item's held-letter scan. An item is recorded for one
// held letter; the limit only keeps a malformed store from turning this into a full scan.
const heldLettersScanLimit = 50

// withdrawHeldLetters cancels the letters still held on a capture-box item once the item has
// left the box (gofer-p72e). A held letter only waits for a person to decide where it goes;
// dropping, archiving or dispatching its item IS that decision, so a letter left held would keep
// the mailbox's 「待指派」 count up until its delivery deadline turned it expired.
//
// Only held letters are touched: a letter the box SENT for the item (dispatch to a session) is
// pending / delivered and stays as it is. Like noteMailState this is best effort — the item has
// already moved; a failure is logged, never returned. The reverse direction (cancelling the
// letter drops its item, mail.Service.CancelMail) finds the item no longer captured and stops,
// so the two never loop.
func (s *Service) withdrawHeldLetters(prevStatus string, w jobstore.WorkItem, by string) {
	if s == nil || s.store == nil || prevStatus != jobstore.WorkCaptured || w.Status == jobstore.WorkCaptured {
		return
	}
	rows, err := s.store.ListMail(jobstore.ListMailOpts{
		CaptureItemID: w.ID, States: []string{jobstore.MailHeld}, Limit: heldLettersScanLimit,
	})
	if err != nil {
		slog.Warn("work.held_mail_withdraw_failed", "event", "work.held_mail_withdraw_failed", "item", w.ID, "err", err)
		return
	}
	lang := s.lang(w.ProjectKey)
	for _, m := range rows {
		_, changed, err := s.store.CancelMail(m.ID, i18n.T(lang, "work.journal.mail_withdrawn_reason", "item", w.ID))
		if err != nil {
			slog.Warn("work.held_mail_withdraw_failed", "event", "work.held_mail_withdraw_failed", "item", w.ID, "mail", m.ID, "err", err)
			continue
		}
		if !changed {
			continue // delivered or cancelled meanwhile
		}
		if _, err := s.store.AppendWorkJournal(w.ID, jobstore.WorkJournalNote,
			i18n.T(lang, "work.journal.mail_withdrawn", "id", m.ID), by); err != nil {
			slog.Warn("work.journal_failed", "event", "work.journal_failed", "id", w.ID, "err", err)
		}
	}
}
