package job

// decision_answer.go is the answering half of the decision channel (gofer-rge0): when
// a PERSON answers a plan's decision card, the plan's supervisor session is told — the
// same way it is told that a job it dispatched ended (gofer-3db4). Without it the
// supervisor asked a question, the human answered on the web, and nobody ever told it.
//
// The write itself stays in jobstore (AnswerDecisionIf is the single収口 point: the
// conditional UPDATE gated on state='OPEN'). This file owns the consequence that must
// run exactly once per real transition, which is why it lives here and not in the HTTP
// handler (G021): every answering face — HTTP (CLI `plan answer`, the web card, MCP
// polling a decision it asked) — goes through one call to AnswerDecision.
//
// Delivery lives in internal/sessionrelay (the session messenger is its domain), so the
// host injects it as a narrow seam: job must not import sessionrelay (G022), and the
// same wiring style is used for the stage / team notes.

import (
	"context"
	"log/slog"
	"strings"
	"time"
)

// DecisionAnsweredNotice is what the plan's supervisor session is told about an
// answered decision. It is a plain value so the sender seam can be implemented by
// another package without job importing it.
type DecisionAnsweredNotice struct {
	// TargetSession is the plan's supervisor session ("" never reaches the sender).
	TargetSession string
	DecisionID    string
	PlanID        string
	Title         string
	Answer        string
	// AnsweredBy is the caller id the answer was stamped with (a person's id, "human",
	// "job:<id>"), so the supervisor can see WHO decided.
	AnsweredBy string
}

// DecisionAnsweredSender speaks the "your plan's decision was answered" notice into a
// session. sessionrelay implements it with the session messenger.
type DecisionAnsweredSender interface {
	NotifyDecisionAnswered(ctx context.Context, n DecisionAnsweredNotice) error
}

// decisionNoticeTimeout bounds the detached notice delivery. It is a side channel: it
// gets the messenger's own window (sessionrelay's messenger timeout is 90s) and then
// gives up rather than lingering.
const decisionNoticeTimeout = 3 * time.Minute

// SetDecisionAnsweredSender injects the notice delivery (nil = no notice; tests and a
// store-only service leave it unset).
func (s *Service) SetDecisionAnsweredSender(snd DecisionAnsweredSender) { s.decisionAnswered = snd }

// AnswerDecision records a human answer to a decision and, when the answer really moved
// the row from OPEN to ANSWERED, tells the plan's supervisor session (best-effort).
// expect is the card fingerprint ("" = no condition); a stale card returns
// jobstore.ErrStaleCard with nothing written, exactly as AnswerDecisionIf does.
//
// An expired / released / already answered decision affects no row, so nothing is
// notified — the transition is the at-most-once record, there is no second one to send.
func (s *Service) AnswerDecision(ctx context.Context, id, answer, answeredBy, expect string) (bool, error) {
	ok, err := s.meta.AnswerDecisionIf(id, answer, answeredBy, expect)
	if err != nil || !ok {
		return ok, err
	}
	s.notifyDecisionAnswered(ctx, id)
	return true, nil
}

// notifyDecisionAnswered delivers the notice for a freshly answered decision. Every
// reason not to send is decided BEFORE anything is dispatched: a notice is a side
// channel, so each of them is silent by design (nothing to tell, the supervisor already
// knows), and only a send that STARTS and then fails is logged.
func (s *Service) notifyDecisionAnswered(ctx context.Context, id string) {
	if s.decisionAnswered == nil {
		return
	}
	n, ok := s.decisionNoticeFor(id)
	if !ok {
		return
	}
	// Detached on purpose: the messenger can block for its whole window (90s), and the
	// answer's response must not wait for it. The context is taken off the caller's
	// cancellation for the same reason — the request ends before the notice does.
	base := context.Background()
	if ctx != nil {
		base = context.WithoutCancel(ctx)
	}
	// GoBackground (not a bare go): Drain / Shutdown wait for it before the store closes (G051).
	s.GoBackground(func() {
		ctx, cancel := context.WithTimeout(base, decisionNoticeTimeout)
		defer cancel()
		if err := s.decisionAnswered.NotifyDecisionAnswered(ctx, n); err != nil {
			// GR109: best-effort. The answer is stored; failing to announce it must not
			// change that, so this is a Warn and never an error the caller sees.
			slog.Warn("decision answer notice: send", "decision_id", n.DecisionID,
				"session_id", n.TargetSession, "err", err)
		}
	})
}

// decisionNoticeFor decides whether an answered decision is announced, and to whom. It
// is the whole rule, kept apart from the delivery so it can be tested without a
// messenger (and so a "nothing to send" answer never starts a goroutine):
//
//   - a plain PLAN decision only — a relay turn (Kind set) already speaks into its own
//     session through the relay, and a decision with no plan has no supervisor;
//   - the plan's notify switch must be ON and it must have a supervisor session, the
//     same rule a dispatched job follows (gofer-3db4);
//   - the supervisor must not be the answerer itself.
func (s *Service) decisionNoticeFor(id string) (DecisionAnsweredNotice, bool) {
	d, ok, err := s.meta.GetDecision(id)
	if err != nil {
		slog.Warn("decision answer notice: read decision", "decision_id", id, "err", err)
		return DecisionAnsweredNotice{}, false
	}
	if !ok || d.PlanID == "" || d.Kind != "" {
		return DecisionAnsweredNotice{}, false
	}
	plan, ok, err := s.meta.GetPlan(d.PlanID)
	if err != nil {
		slog.Warn("decision answer notice: read plan", "decision_id", id, "plan_id", d.PlanID, "err", err)
		return DecisionAnsweredNotice{}, false
	}
	if !ok {
		return DecisionAnsweredNotice{}, false
	}
	target := notifyTargetForPlan(plan)
	if target == "" {
		return DecisionAnsweredNotice{}, false
	}
	if s.decisionAnsweredBySupervisor(d.AnsweredBy, target) {
		return DecisionAnsweredNotice{}, false
	}
	return DecisionAnsweredNotice{
		TargetSession: target, DecisionID: d.ID, PlanID: d.PlanID,
		Title: d.Title, Answer: d.Answer, AnsweredBy: d.AnsweredBy,
	}, true
}

// decisionAnsweredBySupervisor reports whether the answer came from the plan's own
// supervisor session. answeredBy is the id stamped on the decision (httpapi's
// decisionAnswerer): a person's caller id, "human" for an anonymous deployment, or
// "job:<id>" when a job's own credential answered — that job is resolved to the session
// it runs in, because that is the session the notice would land in.
func (s *Service) decisionAnsweredBySupervisor(answeredBy, supervisor string) bool {
	by := strings.TrimSpace(answeredBy)
	if by == "" || supervisor == "" {
		return false
	}
	if by == supervisor {
		return true
	}
	id := strings.TrimPrefix(by, "job:")
	rec, ok, err := s.meta.GetJob(id)
	if err != nil || !ok {
		return false
	}
	return rec.ID == supervisor || rec.SessionID == supervisor
}
