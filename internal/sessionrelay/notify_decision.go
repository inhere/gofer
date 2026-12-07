package sessionrelay

// notify_decision.go tells a plan's supervisor session that a person answered one of
// the plan's decision cards (gofer-rge0). It rides the same session messenger the job
// end notice uses (SendMessage + OperatorGofer), so the receiving session reads gofer's
// own text under a system prefix instead of a person's "[来自 web，…]" message.
//
// There is no watch to claim here, unlike NotifyJobEnded: the at-most-once record is
// the decision's own OPEN → ANSWERED transition, which happens exactly once. The
// caller (job.Service) only gets here on that transition, so a duplicate / expired /
// released answer never reaches this function at all.

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/msgprefix"
)

// DecisionAnsweredNotice is the answered snapshot one notice is rendered from: the
// narrow projection the relay needs (the caller owns the plan and the decision row).
type DecisionAnsweredNotice struct {
	// TargetSession is the plan's supervisor session; empty is an error (a caller
	// without a target must not call this at all).
	TargetSession string
	DecisionID    string
	PlanID        string
	Title         string
	Answer        string
	// AnsweredBy is the caller id the answer was stamped with ("alice", "human",
	// "job:<id>", …), said out loud so the supervisor knows who decided.
	AnsweredBy string
}

// FormatDecisionAnsweredNotice renders the one-line notice IN LANG: gofer's system
// prefix, the card it belongs to, the answer, and who gave it. It says out loud that
// it is a system notification, because the receiving session's rules tell it that a
// prefixed message of this shape is gofer speaking, not the person typing.
func FormatDecisionAnsweredNotice(lang i18n.Lang, n DecisionAnsweredNotice) string {
	var b strings.Builder
	b.WriteString(msgprefix.PrefixIn(lang, msgprefix.DecisionAnswered, ""))
	b.WriteString(strings.TrimSpace(n.DecisionID))
	if title := oneLine(n.Title); title != "" {
		b.WriteString(" ")
		b.WriteString(title)
	}
	b.WriteString(" → ")
	b.WriteString(oneLine(n.Answer))
	b.WriteString(" ")
	b.WriteString(i18n.T(lang, "sessionrelay.notice.decision_answered_tail",
		"by", strings.TrimSpace(n.AnsweredBy), "plan", strings.TrimSpace(n.PlanID)))
	return b.String()
}

// oneLine flattens a multi-line title / answer: the notice is ONE line (a session
// reads it as a single delivered message, and a newline would look like an
// instruction of its own).
func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// NotifyDecisionAnswered tells a plan's supervisor session that a person answered one
// of the plan's decisions, through the messenger. Every outcome is logged and the
// error is returned for the caller to record as a warning: the answer itself is
// already stored, and a notice must never influence it.
func (s *Service) NotifyDecisionAnswered(ctx context.Context, n DecisionAnsweredNotice) error {
	target := strings.TrimSpace(n.TargetSession)
	decID := strings.TrimSpace(n.DecisionID)
	if target == "" || decID == "" {
		return fmt.Errorf("%w: a decision answer notice needs a target session and a decision id", ErrInvalidInput)
	}
	lang := i18n.Default
	if a, ok, err := s.store.GetAgentSession(target); err != nil {
		return fmt.Errorf("read notification target: %w", err)
	} else if ok {
		lang = s.lang(a.ProjectKey)
	}
	n.TargetSession, n.DecisionID = target, decID
	text := FormatDecisionAnsweredNotice(lang, n)
	// gofer speaks (OperatorGofer); the delivery job a message starts is bounded by the
	// session's OWN owner, exactly like the job end notice.
	if _, err := s.SendMessage(ctx, target, text, OperatorGofer, s.sessionOwner(target)); err != nil {
		return fmt.Errorf("send decision answer notification: %w", err)
	}
	slog.Info("sessionrelay: decision answer notification delivered",
		"event", "sessionrelay.decision_answered_notified", "session_id", target, "decision_id", decID)
	return nil
}
