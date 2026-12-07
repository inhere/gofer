package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/gookit/rux/v2"

	"github.com/inhere/gofer/internal/authz"
	"github.com/inhere/gofer/internal/job"
	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/sessionrelay"
)

// decisionView is the HTTP projection of a plan_decisions row (decision
// channel, Part C §C3). Options is the options_json column DESERIALISED at the
// view layer: nil/empty means free-text answer. Timestamps are unix seconds
// (web multiplies by 1000 for display).
type decisionView struct {
	ID         string   `json:"id"`
	PlanID     string   `json:"plan_id,omitempty"`
	Title      string   `json:"title"`
	Question   string   `json:"question"`
	Options    []string `json:"options,omitempty"`
	Answer     string   `json:"answer,omitempty"`
	State      string   `json:"state"`
	TimeoutSec int64    `json:"timeout_sec"`
	AskedAt    int64    `json:"asked_at"`
	AnsweredAt int64    `json:"answered_at,omitempty"`
	AnsweredBy string   `json:"answered_by,omitempty"`
	// SessionID / Kind identify a session-relay turn (SESS-01, kind="relay");
	// both empty for a plain gofer_ask_human decision.
	SessionID string `json:"session_id,omitempty"`
	Kind      string `json:"kind,omitempty"`
	// ReleasedBy marks a relay turn closed WITHOUT an answer (SR-A5,
	// "user_returned"): the human came back to the keyboard, so the wait ended
	// instead of being answered. Empty for answered / timed-out turns.
	ReleasedBy string `json:"released_by,omitempty"`
	// Detail is the JSON audit blob of a NON-turn delivery (design §9.1 A):
	// {"path":"tmux","job_id":"…"} for a reply typed into a terminal by the
	// session relay. Empty for real turns.
	Detail  string `json:"detail,omitempty"`
	AckedAt int64  `json:"acked_at,omitempty"`
	// AskKey / RepeatCount: the agent's question key and how many times it asked it
	// (repeats fold into this card; 0 when the ask had no key).
	AskKey      string `json:"ask_key,omitempty"`
	RepeatCount int    `json:"repeat_count,omitempty"`
	AckedBy     string `json:"acked_by,omitempty"`
	// NeedsReply: the agent flagged this relay turn as needing a person's reply.
	// ReleasedAt: unix second a turn was closed without an answer.
	NeedsReply bool  `json:"needs_reply,omitempty"`
	ReleasedAt int64 `json:"released_at,omitempty"`
	// Permission is the parsed detail of a terminal permission prompt
	// (kind="permission"): tool, readable summary, redacted input, the
	// "always allow" choices. nil for every other kind.
	Permission *sessionrelay.PermissionDetail `json:"permission,omitempty"`
	// Attachments are the images the answer was sent with (workbench attachments).
	Attachments []attachmentRefView `json:"attachments,omitempty"`
}

func toDecisionView(d jobstore.PlanDecision) decisionView {
	v := decisionView{
		ID: d.ID, PlanID: d.PlanID, Title: d.Title, Question: d.Question,
		Answer: d.Answer, State: d.State, TimeoutSec: d.TimeoutSec,
		AskedAt: d.AskedAt, AnsweredAt: d.AnsweredAt, AnsweredBy: d.AnsweredBy,
		SessionID: d.SessionID, Kind: d.Kind, ReleasedBy: d.ReleasedBy, Detail: d.Detail,
		AckedAt: d.AckedAt, AckedBy: d.AckedBy,
		NeedsReply: d.NeedsReply, ReleasedAt: d.ReleasedAt,
		AskKey: d.AskKey, RepeatCount: d.RepeatCount,
	}
	if d.Kind == jobstore.DecisionKindPermission {
		p := sessionrelay.ParsePermissionDetail(d.Detail)
		v.Permission = &p
	}
	if d.OptionsJSON != "" {
		// options_json is written only by InsertDecision from validated input;
		// a malformed blob degrades to free-text rather than failing the read.
		_ = json.Unmarshal([]byte(d.OptionsJSON), &v.Options)
	}
	return v
}

// decisionAnsweredNotifier is the job service's DecisionAnsweredSender: the "your plan's
// decision was answered" notice goes into the plan's supervisor session through the
// session relay's messenger (job cannot import sessionrelay, G022). A server without a
// relay is a store-only server: it has no sessions, so the notice has nowhere to go.
type decisionAnsweredNotifier struct{ relay *sessionrelay.Service }

func (d decisionAnsweredNotifier) NotifyDecisionAnswered(ctx context.Context, n job.DecisionAnsweredNotice) error {
	if d.relay == nil {
		return errors.New("decision answer notice: this server has no session relay")
	}
	return d.relay.NotifyDecisionAnswered(ctx, sessionrelay.DecisionAnsweredNotice{
		TargetSession: n.TargetSession, DecisionID: n.DecisionID, PlanID: n.PlanID,
		Title: n.Title, Answer: n.Answer, AnsweredBy: n.AnsweredBy,
	})
}

// askDecisionReq is the POST /v1/decisions body. PlanID is optional (empty =
// global question); Options empty = free-text answer. TimeoutSec is clamped
// authoritatively by jobstore.InsertDecision (plan HIGH-2).
type askDecisionReq struct {
	PlanID     string   `json:"plan_id,omitempty"`
	Title      string   `json:"title"`
	Question   string   `json:"question"`
	Options    []string `json:"options,omitempty"`
	TimeoutSec int64    `json:"timeout_sec,omitempty"`
	// Key is the agent's own question identifier: asking the same key again for the
	// same todo (or job) counts a repeat on the original card instead of a new one.
	// JobID names the asking job for callers that are not job credentials.
	Key   string `json:"key,omitempty"`
	JobID string `json:"job_id,omitempty"`
}

// handleAskDecision raises an OPEN decision (D1: single ask entry, plan_id in
// body). A non-empty plan_id must reference an existing plan (L2: 404 on a
// dangling one).
func (s *Server) handleAskDecision(c *rux.Context) {
	var body askDecisionReq
	if err := c.BindJSON(&body); err != nil {
		writeError(c, http.StatusBadRequest, "invalid request body", err.Error())
		return
	}
	if strings.TrimSpace(body.Title) == "" {
		writeError(c, http.StatusBadRequest, "title required", "a decision requires a title")
		return
	}
	if strings.TrimSpace(body.Question) == "" {
		writeError(c, http.StatusBadRequest, "question required", "a decision requires a question")
		return
	}
	planID := strings.TrimSpace(body.PlanID)
	// A decision with no plan belongs to no project: outside a restricted caller's ceiling.
	// (A job's ask_human with no plan is the job's own question: its project is the job's,
	// which the ceiling already admitted.)
	if (planID != "" || callerKindFromCtx(c) != callerKindJob) && !s.requireResourceScope(c, "plan", planID) {
		return
	}
	if planID != "" {
		if _, ok, err := s.jobs.Meta().GetPlan(planID); err != nil {
			writeError(c, http.StatusInternalServerError, "get plan failed", err.Error())
			return
		} else if !ok {
			writeError(c, http.StatusNotFound, "unknown plan", "no plan with id "+planID)
			return
		}
	}
	var optionsJSON string
	if len(body.Options) > 0 {
		raw, err := json.Marshal(body.Options)
		if err != nil {
			writeError(c, http.StatusBadRequest, "invalid options", err.Error())
			return
		}
		optionsJSON = string(raw)
	}
	askJobID := strings.TrimSpace(body.JobID)
	if jc, ok := jobCallerFromCtx(c); ok && jc.JobID != "" {
		askJobID = jc.JobID
	}
	d, err := s.jobs.AskDecision(job.AskDecisionInput{
		PlanID: planID, Title: body.Title, Question: body.Question,
		OptionsJSON: optionsJSON, TimeoutSec: body.TimeoutSec,
		Key: body.Key, JobID: askJobID,
	})
	if err != nil {
		writeError(c, http.StatusInternalServerError, "ask decision failed", err.Error())
		return
	}
	c.JSON(http.StatusOK, toDecisionView(d))
}

// handleListDecisions lists decisions with optional ?state= / ?plan_id=
// filters (bell / PlanDetail discovery).
func (s *Server) handleListDecisions(c *rux.Context) {
	state := strings.TrimSpace(c.Query("state"))
	if state != "" && !jobstore.ValidDecisionState(state) {
		writeError(c, http.StatusBadRequest, "invalid state",
			"state must be one of OPEN|ANSWERED|EXPIRED")
		return
	}
	list, err := s.jobs.Meta().ListDecisions(state, strings.TrimSpace(c.Query("plan_id")))
	if err != nil {
		writeError(c, http.StatusInternalServerError, "list decisions failed", err.Error())
		return
	}
	list = scopeRowsByKind(s, c, "decision", list, func(d *jobstore.PlanDecision) string { return d.ID })
	out := make([]decisionView, 0, len(list))
	for _, d := range list {
		out = append(out, toDecisionView(*d))
	}
	c.JSON(http.StatusOK, map[string]any{"decisions": out})
}

// handleGetDecision returns one decision (MCP polling path).
func (s *Server) handleGetDecision(c *rux.Context) {
	id := c.Param("id")
	d, ok, err := s.jobs.Meta().GetDecision(id)
	if err != nil {
		writeError(c, http.StatusInternalServerError, "get decision failed", err.Error())
		return
	}
	if !ok {
		writeError(c, http.StatusNotFound, "unknown decision", "no decision with id "+id)
		return
	}
	c.JSON(http.StatusOK, toDecisionView(d))
}

type answerDecisionReq struct {
	Answer string `json:"answer"`
	// Expect is the card's fingerprint (see stale_card.go); empty = no condition.
	Expect string `json:"expect,omitempty"`
}

// handleAnswerDecision records the human answer. Error mapping deliberately
// splits 404/409 (plan M5, NOT the interaction precedent): unknown id → 404
// (via GetDecision first); known but already answered/expired → 409 (the
// conditional UPDATE affecting 0 rows).
//
// The permission is decided after the row is read, because it depends on the row's KIND
// (see mayAnswerDecision): a relay turn is speech into a terminal session
// (`session.reply.others`), every other decision is a 代答 (`interaction.answer`).
func (s *Server) handleAnswerDecision(c *rux.Context) {
	id := c.Param("id")
	var body answerDecisionReq
	if err := c.BindJSON(&body); err != nil {
		writeError(c, http.StatusBadRequest, "invalid request body", err.Error())
		return
	}
	if strings.TrimSpace(body.Answer) == "" {
		writeError(c, http.StatusBadRequest, "answer required", "answering requires a non-empty answer")
		return
	}
	prev, ok, err := s.jobs.Meta().GetDecision(id)
	if err != nil {
		writeError(c, http.StatusInternalServerError, "get decision failed", err.Error())
		return
	}
	if !ok {
		writeError(c, http.StatusNotFound, "unknown decision", "no decision with id "+id)
		return
	}
	if prev.Kind == jobstore.DecisionKindPermission {
		// Only the session's owner answers a tool permission, with a structured answer.
		writeError(c, http.StatusConflict, "permission prompt",
			"answer it through POST /v1/sessions/"+prev.SessionID+"/permissions/"+id+"/answer")
		return
	}
	if !s.mayAnswerDecision(c, prev) {
		s.writePermissionDenied(c, decisionAnswerPerms(prev)...)
		return
	}
	if body.Expect != "" && jobstore.DecisionFingerprint(prev) != body.Expect {
		s.writeStaleCard(c, "answer decision", jobstore.DecisionFingerprint(prev))
		return
	}
	ok, err = s.jobs.AnswerDecision(c.Req.Context(), id, body.Answer, decisionAnswerer(c), body.Expect)
	if err != nil {
		if s.staleOr(c, err, "answer decision", jobstore.DecisionFingerprint(prev)) {
			return
		}
		writeError(c, http.StatusInternalServerError, "answer decision failed", err.Error())
		return
	}
	if !ok {
		writeError(c, http.StatusConflict, "decision not open",
			"decision "+id+" is already answered or expired")
		return
	}
	d, _, err := s.jobs.Meta().GetDecision(id)
	if err != nil {
		writeError(c, http.StatusInternalServerError, "reload decision failed", err.Error())
		return
	}
	// A relay turn answered from the bell: the waiting session goes back to running.
	if s.relay != nil {
		s.relay.OnAnswered(d)
	}
	c.JSON(http.StatusOK, toDecisionView(d))
}

// mayAnswerDecision is the rule POST /v1/decisions/{id}/answer declares —
// `InHandler(interaction.answer, session.reply.others, deny)`. Answering a decision is a
// 代答 (design §1: `interaction.answer`「非中继类决策」), which is not about the resource —
// any holder answers any decision — EXCEPT a relay turn, which is 中继类决策回答 and IS
// speech into a terminal session (design §1: `session.reply.others`), so it follows the
// session rule of authz_session_rules.go.
func (s *Server) mayAnswerDecision(c *rux.Context, d jobstore.PlanDecision) bool {
	if d.Kind != jobstore.DecisionKindRelay {
		return s.can(c, authz.PermInteractionAnswer)
	}
	owner, ok := s.terminalSessionOwner(d.SessionID)
	if !ok {
		// The turn names a session nobody can resolve here (the row is gone, or this server
		// has no relay service): nobody can be shown to be its owner, so only the permission
		// answers — fail closed rather than treat a vanished session as ownerless.
		return s.can(c, authz.PermSessionReplyOthers)
	}
	return s.mayReplyToSession(c, owner)
}

// decisionAnswerPerms names the permission(s) the answer of this row needs, for the 403
// body. It is the same division mayAnswerDecision applies.
func decisionAnswerPerms(d jobstore.PlanDecision) []string {
	if d.Kind == jobstore.DecisionKindRelay {
		return []string{authz.PermSessionReplyOthers}
	}
	return []string{authz.PermInteractionAnswer}
}

// terminalSessionOwner resolves the owner (the caller stamped at registration) of the
// terminal session a relay turn belongs to. ok=false means the session cannot be resolved
// here — an unknown id, or a server built without a job store, hence without a relay service.
func (s *Server) terminalSessionOwner(sid string) (string, bool) {
	if s.relay == nil || sid == "" {
		return "", false
	}
	a, err := s.relay.Session(sid)
	if err != nil {
		return "", false
	}
	return a.CallerID, true
}

// decisionAnswerer is the answered_by stamped on a decision: the authenticated caller
// id of a person (a configured user token; "human" for an anonymous allow_empty_token
// deployment, like an interaction answer), or `job:<id>` when a job's own credential
// answered — the WORK-06 journal tells a person's answer (a milestone) from an agent's.
func decisionAnswerer(c *rux.Context) string {
	id := callerFromCtx(c)
	switch callerKindFromCtx(c) {
	case callerKindJob:
		return "job:" + id
	case callerKindWorker:
		return "worker:" + id
	}
	if id == "" {
		return "human"
	}
	return id
}
