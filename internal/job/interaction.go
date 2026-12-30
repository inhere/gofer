package job

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/inhere/gofer/internal/jobstore"
)

// Interaction error sentinels. The interaction methods wrap these (via
// fmt.Errorf("%w: ...")) so the HTTP layer can map each failure to a stable
// status code with errors.Is, without string-matching the message.
var (
	// ErrUnknownJob — no job with the given id is tracked. HTTP: 404.
	ErrUnknownJob = errors.New("unknown job")
	// ErrUnknownInteraction — the job has no interaction with the given id. HTTP: 404.
	ErrUnknownInteraction = errors.New("unknown interaction")
	// ErrJobTerminal — the job already reached a terminal state, so there is no
	// live agent to consume an interaction/answer. HTTP: 409. Do not confuse with
	// ErrJobNotTerminal (derive operations require the source job to be terminal).
	ErrJobTerminal = errors.New("job is terminal")
	// ErrInteractionState — answering an interaction that is not pending (already
	// answered/cancelled). HTTP: 400.
	ErrInteractionState = errors.New("interaction not pending")
	// ErrInvalidInteraction — the create payload failed basic validation (bad type
	// or empty prompt). HTTP: 400.
	ErrInvalidInteraction = errors.New("invalid interaction")
)

// answered_by source tags (监督分层升级路由 P3.2, design §10). The answer path stamps one
// onto interactions.answered_by so an audit can tell apart L0/L1·L2/L3 应答来源.
const (
	// answeredByHuman — L3: a web/CLI answer with no driver identity.
	answeredByHuman = "human"
	// answeredByAutoPrefix — L0: the built-in rule answerer; the policy name follows
	// (auto:<policy>, e.g. auto:choice).
	answeredByAutoPrefix = "auto:"
	// answeredByPush is a user action performed from an authenticated Web Push
	// notification. The action token binds the human caller separately; this field
	// records the transport/source without pretending it was a normal bearer request.
	answeredByPush = "push"
)

// InteractionOption is one selectable option for a choice/confirmation — or, for a
// permission interaction, one option the ACP agent offered (GATE-01 §1).
type InteractionOption struct {
	Value string `json:"value"`
	Label string `json:"label,omitempty"`
	// ID is the ACP optionId of a permission interaction's option. It mirrors Value
	// (the answer token every generic path — web button, CLI, MCP, the answer guard —
	// already round-trips) so a consumer that speaks ACP can address the option by its
	// protocol id. "" for non-permission interactions.
	ID string `json:"id,omitempty"`
	// Kind is the ACP option kind (allow_once|allow_always|reject_once|reject_always)
	// the approval card groups its buttons by. "" for non-permission interactions.
	Kind string `json:"kind,omitempty"`
	// Description is an optional one-line explanation shown under the option (gofer_ask).
	Description string `json:"description,omitempty"`
}

// InteractionToolCall is the tool call a permission interaction is about: the agent's
// ACP toolCall, reduced to what an approver needs to judge it (GATE-01 §1).
type InteractionToolCall struct {
	ID        string   `json:"id"`
	Title     string   `json:"title,omitempty"`
	Kind      string   `json:"kind,omitempty"`
	Locations []string `json:"locations,omitempty"`
	// RawInputSummary is the agent's rawInput, summarised and capped (the full input
	// can be megabytes; an approver needs the shape, not the payload).
	RawInputSummary string `json:"raw_input_summary,omitempty"`
}

// Interaction is one running-job interaction event (plan §P9). Persisted (SP4)
// as a single upserted row in the SQLite interactions table (the latest snapshot
// per id wins); the live in-memory state in jobEntry is authoritative while the
// job is tracked.
type Interaction struct {
	ID         string              `json:"id"`
	JobID      string              `json:"job_id"`
	Type       string              `json:"type"` // question | choice | confirmation | permission
	Prompt     string              `json:"prompt"`
	Options    []InteractionOption `json:"options,omitempty"`
	Status     string              `json:"status"` // pending | answered | cancelled
	Answer     string              `json:"answer,omitempty"`
	CreatedAt  int64               `json:"created_at"`
	AnsweredAt int64               `json:"answered_at,omitempty"`
	// ToolCall and PolicyHint describe a type=permission interaction (GATE-01 §1): the
	// tool call awaiting approval and the policy that stopped it ("ask: kind=edit").
	// Both are absent on every other interaction type.
	ToolCall   *InteractionToolCall `json:"tool_call,omitempty"`
	PolicyHint string               `json:"policy_hint,omitempty"`
	// ExpiresAt is the unix-second deadline of a type=permission interaction — when the
	// approval gate stops waiting and applies on_timeout. 0 = no deadline (every other
	// interaction type, and a request the runner raised without one).
	ExpiresAt int64 `json:"expires_at,omitempty"`
	// AnsweredBy 记录"谁应答了该 interaction"（监督分层升级路由 P3.2, design §10 审计区分）：
	// auto:<policy>(L0 内置规则器) / agent:<id>(L1 owner / L2 sup) / human(L3 web/CLI)。
	// "" 表示尚未应答或未归因（内部 relay）。gofer_get_interactions / 查询接口可见。
	AnsweredBy string `json:"answered_by,omitempty"`
	// NeedsHuman 标记该 interaction 已被通用 sup 判为高危/拿不准、显式留给人处理（事件驱动按需
	// 派发 y5wt）：1=留给人。0=未标记。interaction 仍 pending（待人应答）。
	NeedsHuman int64 `json:"needs_human,omitempty"`
	// Multi / AllowOther / Recommended extend a choice interaction (gofer_ask): several
	// options may be picked (the answer is then a JSON array of the picked labels), free
	// text outside the options is accepted, and one option is the asker's recommendation.
	// Optional and additive; persisted inside the options column (see interaction_ext.go).
	Multi       bool   `json:"multi,omitempty"`
	AllowOther  bool   `json:"allow_other,omitempty"`
	Recommended string `json:"recommended,omitempty"`
}

// Interaction status values.
const (
	InteractionPending   = "pending"
	InteractionAnswered  = "answered"
	InteractionCancelled = "cancelled"
)

// Interaction type values.
const (
	InteractionTypeQuestion     = "question"
	InteractionTypeChoice       = "choice"
	InteractionTypeConfirmation = "confirmation"
	// InteractionTypePermission is an approval gate request (GATE-01 §1): an ACP
	// session/request_permission parked until a human picks one of the agent's own
	// options. It carries ToolCall + PolicyHint and is answered with an option id.
	InteractionTypePermission = "permission"
)

// interactionRec is the in-process record for one interaction: the persisted
// Interaction value plus a channel closed once it is answered/cancelled, which
// wakes any WaitAnswer caller. It is mutated only under the owning jobEntry.mu.
type interactionRec struct {
	data Interaction
	// answered is closed exactly once when the interaction leaves pending; closing
	// (not sending) lets any number of WaitAnswer callers observe it.
	answered chan struct{}
	// expiry fires cancelInteraction at the deadline of an interaction raised with one
	// (gofer_ask); stopped as soon as the interaction leaves pending. nil otherwise.
	expiry *time.Timer
}

// InteractionInput is the create-interaction payload (Type/Prompt/Options, plus the
// approval detail of a type=permission interaction).
type InteractionInput struct {
	Type    string
	Prompt  string
	Options []InteractionOption
	// ToolCall / PolicyHint are carried onto a type=permission interaction (GATE-01
	// §1) and ignored by every other type.
	ToolCall   *InteractionToolCall
	PolicyHint string
	// ExpiresAt is the permission interaction's answer deadline (unix seconds, 0 =
	// none) — the callers' own deadline, carried through so answerers can show it.
	ExpiresAt int64
	// Multi / AllowOther / Recommended: see Interaction.
	Multi       bool
	AllowOther  bool
	Recommended string
}

// CreateInteraction raises a new interaction on a LIVE job: it records a pending
// Interaction, flips the job status to pending_interaction and persists. Errors
// if the job is unknown or already terminal.
func (s *Service) CreateInteraction(jobID string, in InteractionInput) (Interaction, error) {
	// Basic payload validation up front (before touching any job state): an empty
	// Type defaults to question; otherwise it must be a known interaction type.
	// Prompt must be non-empty after trimming whitespace. choice/confirmation
	// SHOULD carry options but it is not enforced here (the caller may add them
	// later, and a confirmation often implies yes/no without explicit options).
	in.Type = strings.TrimSpace(in.Type)
	if in.Type == "" {
		in.Type = InteractionTypeQuestion
	}
	switch in.Type {
	case InteractionTypeQuestion, InteractionTypeChoice, InteractionTypeConfirmation, InteractionTypePermission:
	default:
		return Interaction{}, fmt.Errorf("%w: unknown type %q", ErrInvalidInteraction, in.Type)
	}
	if strings.TrimSpace(in.Prompt) == "" {
		return Interaction{}, fmt.Errorf("%w: prompt must not be empty", ErrInvalidInteraction)
	}

	if err := validateInteractionExt(in); err != nil {
		return Interaction{}, err
	}

	entry := s.entry(jobID)
	if entry == nil {
		return Interaction{}, s.notLiveErr(jobID, "create")
	}

	entry.mu.Lock()
	// Refuse to raise an interaction on a job that already reached a terminal
	// state: there is no live agent left to consume the answer.
	if IsTerminal(entry.result.Status) {
		status := entry.result.Status
		entry.mu.Unlock()
		return Interaction{}, fmt.Errorf("%w: job %q (%s): cannot create interaction", ErrJobTerminal, jobID, status)
	}
	snap := entry.result
	it := Interaction{
		ID:          RandomSuffix(),
		JobID:       jobID,
		Type:        in.Type,
		Prompt:      in.Prompt,
		Options:     in.Options,
		Status:      InteractionPending,
		CreatedAt:   s.nowFn().Unix(),
		ToolCall:    in.ToolCall,
		PolicyHint:  in.PolicyHint,
		ExpiresAt:   in.ExpiresAt,
		Multi:       in.Multi,
		AllowOther:  in.AllowOther,
		Recommended: in.Recommended,
	}

	var outcome interactionHookOutcome
	if s.canDecideInteraction(snap, it) {
		entry.mu.Unlock()
		hookCtx, hookCancel := s.entryHookContext(entry)
		outcome = s.decideInteraction(hookCtx, snap, it)
		hookCancel()
		entry.mu.Lock()
		if IsTerminal(entry.result.Status) {
			status := entry.result.Status
			entry.mu.Unlock()
			return Interaction{}, fmt.Errorf("%w: job %q (%s): cannot create interaction", ErrJobTerminal, jobID, status)
		}
	}

	if outcome.answered {
		it.Status = InteractionAnswered
		it.Answer = outcome.answer
		it.AnsweredBy = outcome.by
		it.AnsweredAt = s.nowFn().Unix()
		ch := make(chan struct{})
		close(ch)
		rec := &interactionRec{data: it, answered: ch}
		entry.interactions = append(entry.interactions, rec)
		out := rec.data
		entry.mu.Unlock()

		if len(outcome.records) > 0 {
			s.recordDecisions(jobID, outcome.records)
		}
		if err := s.meta.UpsertInteraction(toInteractionRecord(out)); err != nil {
			slog.Warn("upsert auto-answered interaction", "job_id", jobID, "interaction_id", out.ID, "err", err)
		}
		return out, nil
	}

	rec := &interactionRec{data: it, answered: make(chan struct{})}
	entry.interactions = append(entry.interactions, rec)
	s.armInteractionExpiry(rec, jobID)
	// A pending interaction blocks the agent; surface that in the job status so
	// the UI/poller can prompt the user. The terminal guard above plus the lock
	// shared with finish() guarantee we never override a terminal status here.
	entry.result.Status = StatusPendingInteraction
	// AUTO-05: an agent waiting for a human is not stalled — suspend the silence clock
	// before the waiter can be observed (same critical section as the status flip).
	s.pauseStall(entry)
	snap = entry.result
	out := rec.data
	entry.mu.Unlock()

	if len(outcome.records) > 0 {
		s.recordDecisions(jobID, outcome.records)
	}
	// Persist outside callers' view of the lock: the job snapshot and the pending
	// interaction row, both into the SQLite metadata store (best-effort —
	// 失败不阻断创建，但记 warning，避免 DB 与内存态静默漂移)。
	if err := s.persist(snap); err != nil {
		slog.Warn("persist pending-interaction snapshot", "job_id", jobID, "err", err)
	}
	if err := s.meta.UpsertInteraction(toInteractionRecord(out)); err != nil {
		slog.Warn("upsert created interaction", "job_id", jobID, "interaction_id", out.ID, "err", err)
	}

	// E13: record the interaction.created lifecycle event after persistence.
	s.recordEvent(jobID, EventInteractionCreated, map[string]any{
		"interaction_id": out.ID,
		"type":           out.Type,
		"prompt":         out.Prompt,
	})

	return out, nil
}

// toInteractionRecord projects a job Interaction onto the neutral
// jobstore.InteractionRecord written to SQLite. Options are marshalled to
// OptionsJSON (empty options -> empty string, so the column stays NULL/empty).
func toInteractionRecord(it Interaction) jobstore.InteractionRecord {
	optsJSON := encodeInteractionOptions(it)
	var tcJSON string
	if it.ToolCall != nil {
		if b, err := json.Marshal(it.ToolCall); err == nil {
			tcJSON = string(b)
		}
	}
	return jobstore.InteractionRecord{
		ID:           it.ID,
		JobID:        it.JobID,
		Type:         it.Type,
		Prompt:       it.Prompt,
		OptionsJSON:  optsJSON,
		Status:       it.Status,
		Answer:       it.Answer,
		CreatedAt:    it.CreatedAt,
		AnsweredAt:   it.AnsweredAt,
		AnsweredBy:   it.AnsweredBy,
		NeedsHuman:   it.NeedsHuman,
		ToolCallJSON: tcJSON,
		PolicyHint:   it.PolicyHint,
		ExpiresAt:    it.ExpiresAt,
	}
}

// fromInteractionRecord rebuilds a job Interaction from a persisted
// jobstore.InteractionRecord. OptionsJSON is unmarshalled back into Options (an
// empty string yields nil Options); an unparseable blob leaves Options nil rather
// than failing the read.
func fromInteractionRecord(rec jobstore.InteractionRecord) Interaction {
	opts, ext := DecodeInteractionOptions(rec.OptionsJSON)
	var tc *InteractionToolCall
	if rec.ToolCallJSON != "" {
		var got InteractionToolCall
		// An unparseable blob leaves ToolCall nil rather than failing the read,
		// mirroring the OptionsJSON handling above.
		if err := json.Unmarshal([]byte(rec.ToolCallJSON), &got); err == nil {
			tc = &got
		}
	}
	return Interaction{
		ID:         rec.ID,
		JobID:      rec.JobID,
		Type:       rec.Type,
		Prompt:     rec.Prompt,
		Options:    opts,
		Status:     rec.Status,
		Answer:     rec.Answer,
		CreatedAt:  rec.CreatedAt,
		AnsweredAt: rec.AnsweredAt,
		AnsweredBy: rec.AnsweredBy,
		NeedsHuman: rec.NeedsHuman,
		ToolCall:   tc,
		PolicyHint: rec.PolicyHint,
		ExpiresAt:  rec.ExpiresAt,

		Multi:       ext.Multi,
		AllowOther:  ext.AllowOther,
		Recommended: ext.Recommended,
	}
}

// GetInteractions returns the job's interactions (latest snapshot per id, in
// creation order). When the job is still in memory (live) the in-process state is
// authoritative — it carries the pending-channel state WaitAnswer relies on.
// Otherwise (evicted after finishing, or never tracked in this process) it falls
// back to the SQLite interactions table via ListInteractions, which surfaces the
// terminal job's answered history. An unknown job yields an empty slice.
func (s *Service) GetInteractions(jobID string) ([]Interaction, error) {
	if entry := s.entry(jobID); entry != nil {
		entry.mu.Lock()
		defer entry.mu.Unlock()
		out := make([]Interaction, 0, len(entry.interactions))
		for _, rec := range entry.interactions {
			out = append(out, rec.data) // value copy: never leak *interactionRec
		}
		return out, nil
	}
	recs, err := s.meta.ListInteractions(jobID)
	if err != nil {
		return nil, err
	}
	out := make([]Interaction, 0, len(recs))
	for _, rec := range recs {
		out = append(out, fromInteractionRecord(rec))
	}
	return out, nil
}

// GetPersistedInteractions returns a job's interactions, preferring the live
// in-memory state and falling back to the SQLite interactions table when the job
// is not tracked in this process (evicted/after a restart). The SQLite store is a
// single global DB, so base is no longer needed (kept in the signature to avoid
// touching callers); this simply delegates to GetInteractions.
func (s *Service) GetPersistedInteractions(_ string, jobID string) ([]Interaction, error) {
	return s.GetInteractions(jobID)
}

// ListPendingInteractions returns the pending interactions across all ACTIVE jobs
// (E25 监督发现): the data-plane read straight from the metadata store, filtered to
// non-terminal jobs (jobstore JOINs jobs). Each carries its job_id so the caller
// can route an answer/escalation. It reads the DB (not the in-memory entries) so it
// is consistent across the whole serve, not just jobs live in this process.
func (s *Service) ListPendingInteractions() ([]Interaction, error) {
	recs, err := s.meta.ListPendingInteractions()
	if err != nil {
		return nil, err
	}
	out := make([]Interaction, 0, len(recs))
	for _, rec := range recs {
		out = append(out, fromInteractionRecord(rec))
	}
	return out, nil
}

// ReconcileOrphanInteractions flips pending interactions of already-terminal jobs
// to cancelled (crash-recovery backstop for finish()'s in-memory reconciliation,
// 复审 #4). Returns the rows fixed. Serve calls it once at startup.
func (s *Service) ReconcileOrphanInteractions() (int, error) {
	return s.meta.ReconcileOrphanInteractions(s.nowFn().Unix())
}

// ReconcileOrphanJobs resolves the jobs left non-terminal (queued/running) in the
// store by a serve that died / restarted mid-flight — their in-memory orchestration
// (dispatch entry / worker sink) did not survive. Two outcomes (RECOV-01):
//
//   - worker job: HELD in `recovering` with recovering_since stamped, because the
//     worker process may still be running it and reconnect within the recovery
//     window. "Worker job" covers both a non-empty worker_id and a runner=worker
//     row whose worker_id is empty (the D4 default-worker fallback is resolved at
//     dispatch time, so such a row is classified by its runner). The new serve's hub
//     ADOPTS the row when the same worker process reconnects and reports it in
//     `inflight` (R4); the one-shot window only ends whatever nobody claimed.
//   - local/peer job: failed, as before — no in-process registry entry survived, so
//     nothing could ever finish it and it would hang "running" forever.
//
// Mirrors ReconcileOrphanInteractions; serve calls it once at startup, before new
// work is accepted (the in-memory map is empty, so no live job is touched). Returns
// the rows resolved (held + failed).
func (s *Service) ReconcileOrphanJobs() (int, error) {
	runners := s.workerRunnerNames()
	records, err := s.meta.ClaimLocalSessionsForRecovery(s.nowFn().Unix())
	if err != nil {
		return 0, err
	}
	// F11: recover the session id of the jobs about to be failed BEFORE the flip, so a
	// job this restart orphaned is still resumable.
	s.captureOrphanSessions(runners)
	orphans, err := s.meta.ReconcileOrphanJobs(s.nowFn().Unix(), orphanedJobErrorPrefix+" serve restarted while job was non-terminal", runners)
	if err != nil {
		return len(records), err
	}
	// The orphans just failed may have left pending interactions behind; the startup
	// sweep ran before them.
	_, _ = s.meta.ReconcileOrphanInteractions(s.nowFn().Unix())
	for _, rec := range records {
		s.expireStaleInteractions(rec.ID, rec.ResultDir)
		if startErr := s.resumeLocalSession(rec); startErr != nil {
			s.failLocalSessionRecovery(rec.ID, startErr)
		}
	}
	return len(records) + orphans, nil
}

// captureOrphanSessions re-scans the logs of the jobs a reconcile is about to fail
// and back-fills the session id they never got to persist (F11). A serve restart kills
// finish(), so the terminal capture (captureSession) never ran: for an omp job — whose
// session id exists only in its ndjson stream — the row went to `failed` with an empty
// session_id and `job resume` could not continue the work, even though the id had been
// sitting in the log the whole time. The scan is the same one the terminal path runs
// (scanSessionFromLogs), just earlier and for every candidate. Worker jobs are not
// candidates: their logs live on the worker and their rows go to the recovery window
// (RECOV-01), not to `failed`.
//
// Best-effort by design: a failed list, scan or write only warns. The reconcile MUST
// still run — a session id is a convenience, the terminal state is the contract.
func (s *Service) captureOrphanSessions(workerRunners []string) {
	cands, err := s.meta.ListOrphanSessionCandidates(workerRunners)
	if err != nil {
		slog.Warn("orphan session scan: list candidates", "err", err)
		return
	}
	for _, c := range cands {
		sid, _, by := s.scanSessionFromLogs(c.Agent, c.ResultDir, c.Interactive)
		if sid == "" {
			continue
		}
		written, err := s.meta.SetJobSessionID(c.JobID, sid)
		if err != nil {
			slog.Warn("orphan session scan: persist", "job_id", c.JobID, "agent", c.Agent, "err", err)
			continue
		}
		if !written {
			continue // another writer captured an id first; no duplicate event.
		}
		s.recordEvent(c.JobID, EventJobSessionCaptured, map[string]any{
			"agent": c.Agent, "by": by, "source": "orphan_scan",
		})
	}
}

// workerRunnerNames lists the configured runner keys of type=worker — the runners
// whose jobs may still be running on a worker process after a serve restart, so
// ReconcileOrphanJobs holds them for the recovery window even when their worker_id
// column is empty. Resolved from the SAME cfg snapshot the rest of the service uses.
func (s *Service) workerRunnerNames() []string {
	cfg := s.config()
	out := make([]string, 0, len(cfg.Runners))
	for name := range cfg.Runners {
		if isWorkerRunner(cfg, name) {
			out = append(out, name)
		}
	}
	return out
}

// FailRecoveringJobs fails every job still held in `recovering` — RECOV-01's
// one-shot window (armed by serve after ReconcileOrphanJobs, or by the hub for a live
// disconnect) elapsed without the worker proving it still runs the job, so the job
// can never reach a real terminal state. reason (RECOV-01 uses "worker lost: ...")
// is what CLI/web then show as the job's error. Best-effort at the caller: serve logs
// a failure and carries on. Returns the rows failed.
func (s *Service) FailRecoveringJobs(reason string) (int, error) {
	// A session being re-dispatched onto a restarted worker process is owned by its
	// execute, which waits for the process and ends the job itself; failing the row here
	// would leave a live entry behind a terminal row.
	return s.meta.FailRecoveringJobsExcept(s.nowFn().Unix(), reason, s.redispatchingJobIDs())
}

// MarkInteractionNeedsHuman flags a pending interaction as "punted to a human" by the通用
// sup (高危/拿不准, 事件驱动按需派发 y5wt). Like MarkInteractionEscalated it updates the live
// in-memory rec when the job is still tracked here (so a later upsert preserves the flag
// instead of resetting it to 0), and always writes the DB row so the cross-process demand
// read sees it.
// The interaction stays pending — a human answers it via web/CLI later.
func (s *Service) MarkInteractionNeedsHuman(jobID, interactionID string) error {
	if entry := s.entry(jobID); entry != nil {
		entry.mu.Lock()
		if rec := findInteraction(entry.interactions, interactionID); rec != nil {
			rec.data.NeedsHuman = 1
		}
		entry.mu.Unlock()
	}
	return s.meta.MarkInteractionNeedsHuman(jobID, interactionID)
}

// MarkInteractionNeedsHumanBy marks an interaction as needing a human and records
// the authenticated caller that punted it. The metadata update remains the same
// operation as MarkInteractionNeedsHuman so MCP/agent callers can keep using the
// original unattributed path.
func (s *Service) MarkInteractionNeedsHumanBy(jobID, interactionID, callerID string) error {
	if err := s.MarkInteractionNeedsHuman(jobID, interactionID); err != nil {
		return err
	}
	if _, ok := s.interactionSnapshot(jobID, interactionID); !ok {
		return nil
	}
	s.recordEvent(jobID, EventInteractionPunted, map[string]any{
		"interaction_id": interactionID,
		"caller_id":      callerID,
	})
	return nil
}

// AnswerInteraction marks a pending interaction answered WITHOUT attribution — the
// internal / relay path (worker→local resume, peer-http relay) where the answer was already
// decided upstream, so answered_by stays "". For an ATTRIBUTED answer (web / CLI / MCP)
// use AnswerInteractionByHuman; for the L0 rule answerer use AnswerInteractionAuto.
func (s *Service) AnswerInteraction(jobID, interactionID, answer string) (Interaction, error) {
	return s.AnswerInteractionIf(jobID, interactionID, answer, "", "")
}

// AnswerInteractionByHuman answers an interaction as a web/CLI human operator.
// It stamps the server-authenticated
// caller id without an agent: prefix. Empty caller ids retain the legacy "human"
// attribution for allow_empty_token / anonymous deployments.
func (s *Service) AnswerInteractionByHuman(jobID, interactionID, answer, callerID string) (Interaction, error) {
	by := callerID
	if by == "" {
		by = answeredByHuman
	}
	return s.AnswerInteractionIf(jobID, interactionID, answer, by, "")
}

// AnswerInteractionByPush answers through a one-time Web Push action token. Token
// validation and option binding live in internal/notify/webpush; the authoritative
// pending->answered transition and waiter wake-up remain owned here.
func (s *Service) AnswerInteractionByPush(jobID, interactionID, answer string) (Interaction, error) {
	return s.AnswerInteractionIf(jobID, interactionID, answer, answeredByPush, "")
}

// AnswerInteractionAuto answers an interaction as the L0 built-in rule answerer
// (监督分层升级路由 P3.2). It is NEVER gated (the rule answerer has its own decide() gate)
// and stamps answered_by=auto:<policy> (e.g. auto:choice). policy names the rule that fired.
func (s *Service) AnswerInteractionAuto(jobID, interactionID, answer, policy string) (Interaction, error) {
	return s.AnswerInteractionIf(jobID, interactionID, answer, answeredByAutoPrefix+policy, "")
}

// interactionSnapshot returns the current snapshot of one interaction (live or persisted),
// or ok=false when the job/interaction is unknown. Used by the gate to read the immutable
// type/prompt/options BEFORE the answer (no lock held; type/prompt/options never change after
// creation, so this read is race-free for gating).
func (s *Service) interactionSnapshot(jobID, interactionID string) (Interaction, bool) {
	list, err := s.GetInteractions(jobID)
	if err != nil {
		return Interaction{}, false
	}
	for _, it := range list {
		if it.ID == interactionID {
			return it, true
		}
	}
	return Interaction{}, false
}

// InteractionSnapshot is interactionSnapshot for the entry layer: the current view of one
// interaction of a job, so a handler can compare a 「等我」 card's fingerprint with the row
// before writing (jobstore.InteractionFingerprint). ok=false means job or interaction unknown.
func (s *Service) InteractionSnapshot(jobID, interactionID string) (Interaction, bool) {
	return s.interactionSnapshot(jobID, interactionID)
}

// AnswerInteractionIf marks a pending interaction answered only while its card
// fingerprint matches expect ("" = no condition), returning (snapshot,
// jobstore.ErrStaleCard) with zero side effects when stale. For live jobs the
// fingerprint check runs under entry.mu BEFORE the terminal-job guard; for
// evicted/non-live jobs it falls back to interactionSnapshot so stale cards
// against finished jobs still return 409 stale_card.
func (s *Service) AnswerInteractionIf(jobID, interactionID, answer, by, expect string) (Interaction, error) {
	entry := s.entry(jobID)
	if entry == nil {
		if expect != "" {
			if cur, ok := s.interactionSnapshot(jobID, interactionID); ok && interactionCardFingerprint(cur) != expect {
				return cur, jobstore.ErrStaleCard
			}
		}
		return Interaction{}, s.notLiveErr(jobID, "answer")
	}

	entry.mu.Lock()
	rec := findInteraction(entry.interactions, interactionID)
	if rec != nil && expect != "" && interactionCardFingerprint(rec.data) != expect {
		cur := rec.data
		entry.mu.Unlock()
		return cur, jobstore.ErrStaleCard
	}
	// A terminal job has no live agent waiting on the answer; reject so the
	// caller knows it has no effect.
	if IsTerminal(entry.result.Status) {
		status := entry.result.Status
		entry.mu.Unlock()
		return Interaction{}, fmt.Errorf("%w: job %q (%s): cannot answer interaction", ErrJobTerminal, jobID, status)
	}

	if rec == nil {
		entry.mu.Unlock()
		return Interaction{}, fmt.Errorf("%w: %q for job %q", ErrUnknownInteraction, interactionID, jobID)
	}
	if rec.data.Status != InteractionPending {
		st := rec.data.Status
		entry.mu.Unlock()
		return Interaction{}, fmt.Errorf("%w: interaction %q (%s)", ErrInteractionState, interactionID, st)
	}

	if verr := validateInteractionAnswer(rec.data, answer); verr != nil {
		entry.mu.Unlock()
		return Interaction{}, verr
	}

	stopInteractionExpiry(rec)
	rec.data.Status = InteractionAnswered
	rec.data.Answer = answer
	rec.data.AnsweredAt = s.nowFn().Unix()
	rec.data.AnsweredBy = by
	out := rec.data

	// Only return the job to running when no other interaction is still pending
	// AND the job is currently parked in pending_interaction (don't resurrect a
	// job whose status drifted for another reason).
	var resumeSnap *JobResult
	if !hasPendingInteraction(entry.interactions) && entry.result.Status == StatusPendingInteraction {
		entry.result.Status = StatusRunning
		// AUTO-05: the agent is expected to work again — restart the silence clock with
		// a fresh window (the time spent waiting for the answer does not count).
		s.resumeStall(entry)
		snap := entry.result
		resumeSnap = &snap
	}
	entry.mu.Unlock()

	// Persist the answered snapshot first; then, if we resumed, the running job
	// snapshot — both into the SQLite metadata store (best-effort，失败记 warning)。
	if err := s.meta.UpsertInteraction(toInteractionRecord(out)); err != nil {
		slog.Warn("upsert answered interaction", "job_id", jobID, "interaction_id", out.ID, "err", err)
	}
	if resumeSnap != nil {
		if err := s.persist(*resumeSnap); err != nil {
			slog.Warn("persist resumed-running snapshot", "job_id", jobID, "err", err)
		}
	}
	// E13: record the interaction.answered lifecycle event after persistence.
	s.recordEvent(jobID, EventInteractionAnswered, map[string]any{
		"interaction_id": out.ID,
		"answer":         out.Answer,
		"answered_by":    out.AnsweredBy,
	})
	// Wake any WaitAnswer caller. Closing under no lock is fine: the channel is
	// closed exactly once (the pending->answered transition is single-shot).
	close(rec.answered)

	return out, nil
}

// WaitAnswer blocks until the interaction is answered/cancelled or ctx is done,
// returning the final Interaction. Used by in-process wrappers/tests.
func (s *Service) WaitAnswer(ctx context.Context, jobID, interactionID string) (Interaction, error) {
	entry := s.entry(jobID)
	if entry == nil {
		// The job already finished and left memory: its interactions were reconciled
		// (answered or cancelled) and persisted, so a caller that started waiting just
		// after the end gets that final state rather than "unknown job".
		if list, err := s.GetInteractions(jobID); err == nil {
			for _, it := range list {
				if it.ID == interactionID && it.Status != InteractionPending {
					return it, nil
				}
			}
		}
		return Interaction{}, fmt.Errorf("%w: %q", ErrUnknownJob, jobID)
	}

	entry.mu.Lock()
	rec := findInteraction(entry.interactions, interactionID)
	if rec == nil {
		ready := entry.inFlightHooks[interactionID]
		if ready == nil {
			entry.mu.Unlock()
			return Interaction{}, fmt.Errorf("%w: %q for job %q", ErrUnknownInteraction, interactionID, jobID)
		}
		entry.mu.Unlock()
		select {
		case <-ready:
		case <-ctx.Done():
			return Interaction{}, ctx.Err()
		}
		entry.mu.Lock()
		rec = findInteraction(entry.interactions, interactionID)
		if rec == nil {
			term, status := IsTerminal(entry.result.Status), entry.result.Status
			entry.mu.Unlock()
			if term {
				return Interaction{}, fmt.Errorf("%w: job %q (%s): interaction %q ended before answering", ErrJobTerminal, jobID, status, interactionID)
			}
			return Interaction{}, fmt.Errorf("%w: %q for job %q", ErrUnknownInteraction, interactionID, jobID)
		}
	}
	ch := rec.answered
	// Already resolved: return immediately without blocking.
	if rec.data.Status != InteractionPending {
		out := rec.data
		entry.mu.Unlock()
		return out, nil
	}
	entry.mu.Unlock()

	select {
	case <-ch:
		entry.mu.Lock()
		out := rec.data
		entry.mu.Unlock()
		return out, nil
	case <-ctx.Done():
		return Interaction{}, ctx.Err()
	}
}

// cancelInteraction closes a pending interaction WITHOUT an answer: the requester
// gave up (the approval gate's deadline passed, or the job's context ended) so no
// human decision is coming, and leaving the row pending would park the job status on
// a question nobody is waiting for. The cancelled snapshot is persisted and any
// WaitAnswer caller is woken, exactly like finish()'s terminal reconciliation. An
// already-answered interaction is left alone (the answer won; the requester's timeout
// is a no-op), and a terminal/unknown job is a no-op too — finish() has already
// reconciled its rows.
func (s *Service) cancelInteraction(jobID, interactionID string) error {
	entry := s.entry(jobID)
	if entry == nil {
		return s.notLiveErr(jobID, "cancel")
	}

	entry.mu.Lock()
	rec := findInteraction(entry.interactions, interactionID)
	if rec == nil {
		entry.mu.Unlock()
		return fmt.Errorf("%w: %q for job %q", ErrUnknownInteraction, interactionID, jobID)
	}
	if rec.data.Status != InteractionPending {
		entry.mu.Unlock()
		return nil
	}
	stopInteractionExpiry(rec)
	rec.data.Status = InteractionCancelled
	rec.data.AnsweredAt = s.nowFn().Unix()
	out := rec.data

	// Mirror answerInteraction: only return the job to running when nothing else is
	// pending AND it is parked on an interaction (never revive a terminal/drifted job).
	var resumeSnap *JobResult
	if !IsTerminal(entry.result.Status) && !hasPendingInteraction(entry.interactions) &&
		entry.result.Status == StatusPendingInteraction {
		entry.result.Status = StatusRunning
		// AUTO-05: same as an answer — the waiter is gone and the agent is expected to
		// run again, with a fresh silence window.
		s.resumeStall(entry)
		snap := entry.result
		resumeSnap = &snap
	}
	entry.mu.Unlock()

	if err := s.meta.UpsertInteraction(toInteractionRecord(out)); err != nil {
		slog.Warn("upsert cancelled interaction", "job_id", jobID, "interaction_id", out.ID, "err", err)
	}
	if resumeSnap != nil {
		if err := s.persist(*resumeSnap); err != nil {
			slog.Warn("persist resumed-running snapshot", "job_id", jobID, "err", err)
		}
	}
	s.recordEvent(jobID, EventInteractionAnswered, map[string]any{
		"interaction_id": out.ID,
		"status":         InteractionCancelled,
	})
	close(rec.answered)
	return nil
}

// interactionCardFingerprint computes the optimistic-lock fingerprint of an Interaction.
func interactionCardFingerprint(it Interaction) string {
	return jobstore.InteractionFingerprint(jobstore.InteractionRecord{Status: it.Status, CreatedAt: it.CreatedAt})
}

// findInteraction returns the rec with the given id, or nil. Caller holds mu.
func findInteraction(recs []*interactionRec, id string) *interactionRec {
	for _, rec := range recs {
		if rec.data.ID == id {
			return rec
		}
	}
	return nil
}

// hasPendingInteraction reports whether any interaction is still pending. Caller
// holds mu.
func hasPendingInteraction(recs []*interactionRec) bool {
	for _, rec := range recs {
		if rec.data.Status == InteractionPending {
			return true
		}
	}
	return false
}

// notLiveErr is the error for an interaction op (create/answer/inject) on a job
// not tracked in memory. It consults the metadata store so the result is
// deterministic: a job present in the DB but absent from memory was evicted
// after finishing (SP3), so it is terminal (ErrJobTerminal — no live agent);
// otherwise it is genuinely unknown (ErrUnknownJob). Without this DB check the
// in-memory terminal guard would race finish()'s eviction and report 409 or 404
// unpredictably for the same finished job.
func (s *Service) notLiveErr(jobID, action string) error {
	if _, ok, _ := s.meta.GetJob(jobID); ok {
		return fmt.Errorf("%w: job %q: cannot %s interaction", ErrJobTerminal, jobID, action)
	}
	return fmt.Errorf("%w: %q", ErrUnknownJob, jobID)
}
