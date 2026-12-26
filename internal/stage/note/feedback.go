package stagenote

import (
	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/msgprefix"
)

// FeedbackLine is the turn a session gets when a review sends the flow back with the
// annotations of the round: what happened, then the structured summary. It carries the
// stage system prefix.
func FeedbackLine(lang i18n.Lang, workItemID, step, summary string) string {
	body := i18n.T(lang, "stage.review.feedback", "work", workItemID, "step", step)
	return msgprefix.FormatIn(lang, msgprefix.Stage, "", body+"\n"+summary)
}
