package job

import (
	"encoding/json"
	"log/slog"
	"net/url"
	"strings"
	"time"

	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/notify"
)

// deliverySink is the narrow write side recordEvent uses to enqueue E14 webhook
// deliveries, satisfied by *jobstore.Store. Like eventSink it is an interface so
// tests can observe/inject the enqueue path. Production uses s.meta.
type deliverySink interface {
	InsertDelivery(d jobstore.Delivery) (int64, error)
}

// MaxEventDetailBytes caps a recorded event's detail_json. A detail larger than
// this is dropped (the event is still recorded with an empty detail) so a
// pathological payload never bloats the stream — events are an audit trail, not a
// data channel.
const MaxEventDetailBytes = 8 * 1024

// eventSink is the narrow write side recordEvent uses, satisfied by
// *jobstore.Store. It exists so tests can inject a failing sink and prove
// recordEvent is best-effort (never affects the job's terminal state). Production
// always uses s.meta.
type eventSink interface {
	InsertJobEvent(e jobstore.JobEvent) (int64, error)
}

// JobEventObserver receives the events a REMOTE executor mirrors to the machine that
// submitted the job (SUP-01 G). The worker client installs one (see
// worker.Client) so the events its local job service records for a DISPATCHED job
// ride the hub connection back to the host job, which would otherwise never see
// them. It must never block the job: an implementation is a bounded queue that
// drops on overflow.
type JobEventObserver func(jobID, eventType string, detail map[string]any)

// mirroredEventTypes is the WHITELIST of event types a worker mirrors up (SUP-01 G):
// exactly the ones raised on the EXECUTING machine that the host cannot observe or
// reconstruct — the approval gate's request/answer/timeout, the verify step's
// start/finish, and the acp runner's turn summary (the host never sees the agent's
// session/update stream). The job's own lifecycle (submitted/running/terminal/cancelled)
// is deliberately absent: the HUB records those for the host job itself, so mirroring
// them would double every row and every notification.
var mirroredEventTypes = map[string]bool{
	EventJobPermissionRequested: true,
	EventJobPermissionAnswered:  true,
	EventJobPermissionTimedOut:  true,
	// gofer-ji7m: the turn clock paused for an approval wait and resumed with the answer.
	// Raised on the executing machine (the runner owns the clock), and a "did this turn's
	// budget get paused, and why" read from the hub would be blind without them.
	EventJobTurnTimeoutPaused:  true,
	EventJobTurnTimeoutResumed: true,
	EventJobACPSummary:         true,
	EventJobTurnStarted:        true,
	EventJobTurnEnded:          true,
	EventJobAwaitingInput:      true,
	EventJobVerifyStarted:      true,
	EventJobVerifyFinished:     true,
	// Raised by the worker client (not the job service) when its replay buffer overflowed;
	// listed so the mirrored vocabulary stays in one place.
	EventJobEventsLost: true,
	// SEC-01: the allowance is resolved on the machine that SPAWNS the child, which for
	// a dispatched job is the worker — the host would otherwise never learn that this
	// job ran with a variable its denylist would have stripped, which is exactly the
	// fact the job detail exists to show.
	EventJobEnvAllowed: true,
	// The same-directory lock is taken on the executing machine, so a job queued for it
	// there (first start or a session's next turn) looks merely "queued" on the host
	// without these; the host has no lock event of its own for a remote job.
	EventJobWaitingDir:     true,
	EventJobDirWait:        true,
	EventJobDirWaitTimeout: true,
	// Raised by the worker's own Submit (before the job runs) about things only the
	// executing machine can see: its checkout's rule file, the worktree it created.
	// The hub reports job.rules_skipped itself only for a worker too old to mirror.
	EventJobRulesSkipped:  true,
	EventJobWorktreeLinks: true,
}

// job.session_captured is filtered by source below: the host's PTY relay owns
// banner events, while a worker's store-scan candidate is otherwise invisible
// to the host job's source label.
//
// Known, accepted gap: a non-interactive worker job ends up with the session id on the
// host row but no job.session_captured event of its own (the host never scans the
// worker's log — captureSession runs only on the machine that executed the job, and
// captureOutcomes returns early for a remote outcome). Mirroring would close it at the
// cost of the duplicate above; nobody has asked for the row yet.

// SetEventObserver installs (or with nil, clears) the mirror observer. It is called
// once by the worker client before it starts running jobs; recordEvent reads it on
// every event, so the two are ordered by the atomic swap rather than by a lock the
// event path would have to take.
func (s *Service) SetEventObserver(fn JobEventObserver) {
	if fn == nil {
		s.eventObserver.Store(nil)
		return
	}
	s.eventObserver.Store(&fn)
}

// notifyEventObserver hands one just-recorded, whitelisted event to the observer
// (best-effort: no observer, or a panicking one, never affects the job).
func (s *Service) notifyEventObserver(jobID, eventType, detailJSON string) {
	if !mirroredEventTypes[eventType] && eventType != EventJobSessionCaptured {
		return
	}
	fn := s.eventObserver.Load()
	if fn == nil {
		return
	}
	var detail map[string]any
	if detailJSON != "" {
		if json.Unmarshal([]byte(detailJSON), &detail) != nil {
			detail = nil
		}
	}
	// The hub's pty relay owns banner events. Only a worker's store-scan
	// candidate is invisible there and needs mirroring for the web source label.
	if eventType == EventJobSessionCaptured && detail["source"] != "store" {
		return
	}
	(*fn)(jobID, eventType, detail)
}

// AddEventObserver registers an ADDITIONAL in-process observer that sees EVERY
// recorded event (JOB-09). SetEventObserver keeps its original single-slot,
// whitelist-filtered meaning for the worker mirror; this is the multi-subscriber
// seam the wakeup matcher hangs on, because a wakeup subscribes to event types the
// mirror deliberately never carries (job.terminal, interaction.answered, …). The
// slice is copied under observersMu, so registering one never races a recording.
func (s *Service) AddEventObserver(fn JobEventObserver) {
	if fn == nil {
		return
	}
	s.observersMu.Lock()
	s.observers = append(s.observers, fn)
	s.observersMu.Unlock()
}

// EventTap receives EVERY recorded event with its durable row (seq included), for
// the browser push hub (Q2). It runs synchronously on the recording goroutine, so an
// implementation must only enqueue: a slow tap would stall recordEvent.
type EventTap func(scope string, ev jobstore.JobEvent)

// SetEventTap installs (nil clears) the single push tap. Unlike AddEventObserver it
// is handed the seq and the raw detail string, which the hub forwards verbatim.
func (s *Service) SetEventTap(fn EventTap) {
	if fn == nil {
		s.eventTap.Store(nil)
		return
	}
	s.eventTap.Store(&fn)
}

func (s *Service) tapEvent(scope string, ev jobstore.JobEvent) {
	if fn := s.eventTap.Load(); fn != nil {
		(*fn)(scope, ev)
	}
}

// notifyEventObservers hands one just-recorded event to every registered observer
// (best-effort, like notifyEventObserver: a subscriber must never affect the job).
func (s *Service) notifyEventObservers(jobID, eventType, detailJSON string) {
	s.observersMu.RLock()
	obs := s.observers
	s.observersMu.RUnlock()
	if len(obs) == 0 {
		return
	}
	var detail map[string]any
	if detailJSON != "" {
		if json.Unmarshal([]byte(detailJSON), &detail) != nil {
			detail = nil
		}
	}
	for _, fn := range obs {
		fn(jobID, eventType, detail)
	}
}

// recordEvent appends one append-only lifecycle event for a job (E13, design
// §5.2). It is BEST-EFFORT: a marshal failure, an oversized detail or a write
// error only logs a warning — it MUST NOT panic and MUST NOT influence the job's
// terminal state (the same iron rule as captureOutcomes). detail must not carry
// secrets (SR403); callers pass only descriptive metadata.
//
// detail is marshalled to JSON; a nil detail or a payload exceeding
// MaxEventDetailBytes records an empty detail rather than failing.
// RecordJobEvent records an event on a JOB's timeline from a write path that is not the
// job's own execution (the schedule webhook, AUTO-02b): the same table row and the same
// webhook fan-out as the internal recordEvent, exposed because the HTTP layer knows
// something the job does not.
func (s *Service) RecordJobEvent(jobID, eventType string, detail map[string]any) {
	s.recordEvent(jobID, eventType, detail)
}

func (s *Service) recordEvent(jobID, eventType string, detail any) {
	s.recordEventSeq(jobID, eventType, detail, 0)
}

// workerEventSink is the de-duplicating write side for worker-mirrored events
// (protocol v30), satisfied by *jobstore.Store like eventSink.
type workerEventSink interface {
	InsertWorkerJobEvent(e jobstore.JobEvent, seq int64) (int64, bool, error)
}

// recordWorkerEvent records one event a worker mirrored for a job this server
// dispatched (or adopted), de-duplicated by the worker's per-job sequence number: a
// replay after a reconnect (seq already applied) inserts nothing and triggers no
// webhook, observer or push. See jobstore.InsertWorkerJobEvent.
func (s *Service) recordWorkerEvent(jobID, eventType string, detail any, workerSeq int64) {
	s.recordEventSeq(jobID, eventType, detail, workerSeq)
}

// WorkerEventSeq returns the highest worker event sequence applied for the job (0 =
// none / unknown): the cursor the hub echoes in the reconnect ack.
func (s *Service) WorkerEventSeq(jobID string) int64 {
	n, err := s.meta.WorkerEventSeq(jobID)
	if err != nil {
		slog.Warn("worker event seq", "job_id", jobID, "err", err)
		return 0
	}
	return n
}

// recordEventSeq is recordEvent's body. workerSeq > 0 routes the insert through the
// de-duplicating path and reports "not applied" as a silent no-op.
func (s *Service) recordEventSeq(jobID, eventType string, detail any, workerSeq int64) {
	var dj string
	if detail != nil {
		if b, err := json.Marshal(detail); err == nil && len(b) <= MaxEventDetailBytes {
			dj = string(b)
		}
	}
	sink := s.events
	if sink == nil {
		sink = s.meta
	}
	at := s.nowFn().Unix()
	ev := jobstore.JobEvent{
		JobID:  jobID,
		Type:   eventType,
		Detail: dj,
		At:     at,
	}
	var seq int64
	var err error
	if workerSeq > 0 {
		var ws workerEventSink = s.meta
		if custom, ok := sink.(workerEventSink); ok {
			ws = custom
		}
		var applied bool
		seq, applied, err = ws.InsertWorkerJobEvent(ev, workerSeq)
		if err == nil && !applied {
			slog.Debug("recordEvent: worker event replay skipped", "job_id", jobID, "type", eventType, "worker_seq", workerSeq)
			return
		}
	} else {
		seq, err = sink.InsertJobEvent(ev)
	}
	if err != nil {
		slog.Warn("recordEvent: insert job event", "job_id", jobID, "type", eventType, "err", err)
		return
	}
	// E14: now that the event is durably persisted with its seq, enqueue a webhook
	// delivery for each subscribed target (best-effort — an enqueue failure only
	// warns and never affects the job's terminal state, same iron rule as above).
	s.enqueueDeliveries(seq, jobID, eventType, dj, at)
	// SUP-01 G: a mirrorable event also goes to the observer (the worker client's
	// connection pump) so the hub that dispatched this job learns about it too.
	s.notifyEventObserver(jobID, eventType, dj)
	// JOB-09: the in-process subscribers (the wakeup event matcher) see every event.
	s.notifyEventObservers(jobID, eventType, dj)
	s.tapEvent(jobID, jobstore.JobEvent{Seq: seq, JobID: jobID, Type: eventType, Detail: dj, At: at})
	s.signalJob(jobID)
}

// RecordScopedEvent appends one event on behalf of a NON-JOB scope (XFER-01 X2):
// a transfer's audit event is recorded under the synthetic id `xfer:<id>` and then
// runs through the SAME pipeline a job event does — the durable log, the E14 webhook
// enqueue (matched by projectKey, which a scope id cannot resolve back to a project
// on its own) and the mirror observer. It is the seam internal/xfer's EventSink is
// wired to at assembly, so a transfer subscriber sees xfer.put|xfer.get without the
// xfer package knowing anything about notifications or jobs.
//
// Best-effort exactly like recordEvent: a failed audit/notification write must never
// affect the transfer.
func (s *Service) RecordScopedEvent(scope, eventType, projectKey string, detail map[string]any) {
	var dj string
	if detail != nil {
		if b, err := json.Marshal(detail); err == nil && len(b) <= MaxEventDetailBytes {
			dj = string(b)
		}
	}
	sink := s.events
	if sink == nil {
		sink = s.meta
	}
	at := s.nowFn().Unix()
	seq, err := sink.InsertJobEvent(jobstore.JobEvent{
		JobID:  scope,
		Type:   eventType,
		Detail: dj,
		At:     at,
	})
	if err != nil {
		slog.Warn("RecordScopedEvent: insert job event", "scope", scope, "type", eventType, "err", err)
		return
	}
	s.enqueueScopedDeliveries(seq, scope, projectKey, eventType, dj, at)
	s.notifyEventObserver(scope, eventType, dj)
	s.notifyEventObservers(scope, eventType, dj)
	s.tapEvent(scope, jobstore.JobEvent{Seq: seq, JobID: scope, Type: eventType, Detail: dj, At: at})
	s.signalJob(scope)
}

// enqueueDeliveries inserts one pending delivery per subscribed webhook and event
// hook for a just-recorded event (E14, design §5.6; AUTO-04). It is BEST-EFFORT:
// every failure (no config, unknown job, enqueue write error) only warns and never
// affects the job. Matching: the global notification config selects webhooks
// subscribed to this event type AND project; the per-project notify_enabled gate
// (default on) can suppress the project's webhooks — but not its event hooks, which
// follow their own enabled / projects filter. Enqueued rows are pending with
// next_retry_at=now so the sweeper picks them up immediately.
func (s *Service) enqueueDeliveries(seq int64, jobID, eventType, detailJSON string, at int64) {
	cfg := s.config()
	if cfg == nil || (!hasWebhooks(cfg) && len(cfg.Server.EventHooks) == 0 && !hasDesktopChannel(cfg)) {
		return // nothing configured — nothing to enqueue (zero behaviour change)
	}
	// Resolve the job's project (and per-project gate). Get falls back to the meta
	// store, so a finished/evicted job still resolves. An unknown job (should not
	// happen — we just recorded its event) is skipped.
	jr, ok := s.Get(jobID)
	if !ok {
		return
	}
	// A manually ended session is not news for a PERSON; it is still an event an
	// automation hook (an audit log, a sync script) wants to see. This covers the
	// desktop popup too: it is the most person-facing channel of all.
	//
	// A scheduled run that reported skip (design 2026-12-04 R3) told nobody anything new:
	// its terminal is history, not news, for webhooks and the desktop; hooks still see it.
	//
	// session.awaiting_reply is recorded for the timeline and for hooks, but it is not
	// pushed here: the person is told once, from the waiting-notice scan, with the same
	// words on every channel (internal/waitnotice).
	if !(eventType == EventJobTerminal && jr.Session && jr.SessionEndReason == "manual_end") && eventType != EventSessionAwaitingReply &&
		!(eventType == EventJobTerminal && IsSkippedScheduleRun(jr)) {
		s.enqueueWebhookDeliveries(cfg, seq, jobID, jr.ProjectKey, eventType, detailJSON, at)
		s.notifyDesktopJobEvent(cfg, jr, eventType, detailJSON, at)
	}
	s.enqueueHookDeliveries(cfg, seq, jobID, jr.ProjectKey, eventType, at)
}

// enqueueScopedDeliveries is the project-keyed half of enqueueDeliveries: one pending
// delivery per subscribed webhook / event hook for a just-recorded event. It serves
// both a job event (the project resolved from the job row) and a NON-JOB scope such
// as a transfer (XFER-01 X2), whose id cannot be resolved by the job store at all.
// Every failure only warns — an enqueue must never affect what it reports on.
func (s *Service) enqueueScopedDeliveries(seq int64, jobID, projectKey, eventType, detailJSON string, at int64) {
	cfg := s.config()
	if cfg == nil {
		return
	}
	s.enqueueWebhookDeliveries(cfg, seq, jobID, projectKey, eventType, detailJSON, at)
	s.enqueueHookDeliveries(cfg, seq, jobID, projectKey, eventType, at)
}

// hasWebhooks reports whether any webhook target is configured at all.
func hasWebhooks(cfg *config.Config) bool {
	return cfg != nil && cfg.Server.Notification != nil && len(cfg.Server.Notification.Webhooks) > 0
}

// hasDesktopChannel reports whether the desktop (OS notification) channel is on —
// the third destination an event can have besides webhooks and event hooks, and one
// that needs no target row, so it is checked separately in the cheap early-out.
func hasDesktopChannel(cfg *config.Config) bool {
	return cfg != nil && cfg.Server.Notification != nil && cfg.Server.Notification.Desktop.IsEnabled()
}

// enqueueWebhookDeliveries enqueues the WEBHOOK half of an event: subject to the
// notification pause switches and the per-project notify_enabled gate.
func (s *Service) enqueueWebhookDeliveries(cfg *config.Config, seq int64, jobID, projectKey, eventType, detailJSON string, at int64) {
	if !hasWebhooks(cfg) {
		return // no notification configured — nothing to enqueue (zero behaviour change)
	}
	if proj, ok := cfg.Projects[projectKey]; ok && !proj.IsNotifyEnabled() {
		return // project opted out of notification
	}
	targets := notify.MatchWebhooks(cfg.Server.Notification, eventType, projectKey)
	if len(targets) == 0 {
		return
	}
	sink := s.deliveryStore()
	for _, w := range targets {
		delivery := jobstore.Delivery{
			EventSeq:    seq,
			JobID:       jobID,
			Target:      w.URL,
			Status:      jobstore.DeliveryPending,
			NextRetryAt: at, // due now
			CreatedAt:   at,
		}
		if eventType == EventSessionAwaitingReply || eventType == EventInteractionCreated || eventType == EventJobAwaitingApproval {
			if body, ok := s.renderImmediateNotification(w, jobID, eventType, detailJSON, at); ok {
				delivery.Body, delivery.EventType = string(body), eventType
			}
		}
		if _, err := sink.InsertDelivery(delivery); err != nil {
			slog.Warn("enqueueDeliveries: insert delivery", "job_id", jobID, "type", eventType, "target", w.URL, "err", err)
		}
	}
}

// enqueueHookDeliveries enqueues the EVENT HOOK half of an event (AUTO-04): one row
// per matching hook, target "hook:<name>". The body is NOT pre-rendered: like a
// generic webhook, it is rebuilt from the event at run time, so the hook's stdin is
// byte-for-byte the generic webhook body.
func (s *Service) enqueueHookDeliveries(cfg *config.Config, seq int64, jobID, projectKey, eventType string, at int64) {
	hooks := notify.MatchEventHooks(cfg.Server.EventHooks, eventType, projectKey)
	if len(hooks) == 0 {
		return
	}
	sink := s.deliveryStore()
	for _, h := range hooks {
		if _, err := sink.InsertDelivery(jobstore.Delivery{
			EventSeq:    seq,
			JobID:       jobID,
			Target:      h.Target(),
			Status:      jobstore.DeliveryPending,
			NextRetryAt: at, // due now
			CreatedAt:   at,
		}); err != nil {
			slog.Warn("enqueueDeliveries: insert hook delivery", "job_id", jobID, "type", eventType, "hook", h.Name, "err", err)
		}
	}
}

// deliverySink is the store deliveries are inserted into (a test may swap it).
func (s *Service) deliveryStore() deliverySink {
	if s.deliveries != nil {
		return s.deliveries
	}
	return s.meta
}

func (s *Service) renderImmediateNotification(w config.WebhookConfig, jobID, eventType, detailJSON string, at int64) ([]byte, bool) {
	if notify.NormalizeKind(w.Kind) == notify.KindGeneric {
		return nil, false
	}
	result, ok := s.Get(jobID)
	if !ok {
		return nil, false
	}
	msg, ok := s.immediateMessage(result, eventType, detailJSON, at)
	if !ok {
		return nil, false
	}
	limit := config.DefaultMaxTextRunes
	if cfg := s.config(); cfg != nil && cfg.Server.Notification != nil {
		limit = w.EffectiveMaxTextRunes(cfg.Server.Notification.EffectiveMaxTextRunes())
	}
	body, err := notify.RenderMessageWithLimit(w.Kind, msg, w.Keyword, limit)
	return body, err == nil
}

// immediateMessage renders an event's notification message NOW, from the live job as a
// person will see it when the notification arrives (by the time a delivery is posted
// the job may already have moved on). It is the shared body of the IM adapters and the
// desktop channel (gofer-3wce): the three "a person must act" shapes first, then a
// plain job headline for everything else an operator subscribed to (job.needs_review …).
//
// The renderer's keyword is a per-webhook field (gofer-map1), so it stays with the
// CALLER (renderImmediateNotification): this function only builds the Message.
func (s *Service) immediateMessage(result JobResult, eventType, detailJSON string, at int64) (notify.Message, bool) {
	// Background text: the job's project language, else the server's.
	lang := s.notifyLang(result.ProjectKey)
	switch eventType {
	case EventJobAwaitingApproval:
		// gofer-9b1b: rendered NOW, from the held job as the approver will see it — by
		// the time the sweeper posts it the job may already be approved and running.
		return s.approvalIMMessage(lang, result, eventType, at), true
	case EventSessionAwaitingReply:
		var d struct {
			Turn    int    `json:"turn_no"`
			Idle    int64  `json:"idle_deadline_at"`
			Agent   string `json:"agent"`
			Project string `json:"project"`
			Title   string `json:"title"`
			Preview string `json:"reply_preview"`
		}
		_ = json.Unmarshal([]byte(detailJSON), &d)
		if d.Title == "" {
			d.Title = deliveryFirstNonEmpty(result.Title, result.ID)
		}
		if d.Agent == "" {
			d.Agent = result.Agent
		}
		if d.Project == "" {
			d.Project = result.ProjectKey
		}
		idle := ""
		if d.Idle > 0 {
			idle = time.Unix(d.Idle, 0).In(time.Local).Format("15:04")
		}
		link := s.webURL("/jobs/" + result.ID)
		if result.SessionID != "" {
			link = s.webURL("/workbench?thread=s:" + url.QueryEscape(result.SessionID))
		}
		return notify.SessionAwaitingReplyMessage(lang, eventType, d.Title, d.Preview, d.Turn, d.Agent, d.Project, config.RunnerDisplayName(result.Runner), idle, link, at), true
	case EventInteractionCreated:
		var d struct {
			InteractionID string `json:"interaction_id"`
			Prompt        string `json:"prompt"`
		}
		_ = json.Unmarshal([]byte(detailJSON), &d)
		options := []string{}
		if list, err := s.GetInteractions(result.ID); err == nil {
			for _, it := range list {
				if it.ID == d.InteractionID {
					for _, option := range it.Options {
						options = append(options, deliveryFirstNonEmpty(option.Label, option.Value))
					}
					if it.ToolCall != nil && it.ToolCall.Title != "" {
						d.Prompt = it.ToolCall.Title
					}
					break
				}
			}
		}
		return notify.InteractionMessage(lang, eventType, d.Prompt, options, s.webURL("/jobs/"+result.ID), at), true
	}
	return s.jobHeadlineMessage(lang, result, eventType, at), true
}

// jobHeadlineMessage is the fallback notification for an event with no dedicated
// shape: who/what/where, plus the job page as the click target.
func (s *Service) jobHeadlineMessage(lang i18n.Lang, result JobResult, eventType string, at int64) notify.Message {
	title := deliveryFirstNonEmpty(result.Title, result.ID)
	return notify.Message{
		EventType: eventType,
		Title:     i18n.T(lang, "notify.job.headline", "label", jobEventLabel(lang, eventType), "title", title),
		Text:      jobHeadlineText(result),
		Link:      s.webURL("/jobs/" + result.ID),
		LinkLabel: i18n.T(lang, "notify.common.link_job"),
		At:        at,
		Lang:      lang,
	}
}

// jobHeadlineText is the one-line "who / what / where" body of a job event: the
// project, the agent and the machine it runs on, then the job id. The machine is
// part of it because with more than one worker "a job of mine finished" is not
// actionable until you know which machine ran it (gofer-okz3 ④); the built-in
// runner reads as `server` (G043). Unknown fields drop their segment instead of
// leaving a dangling separator.
func jobHeadlineText(result JobResult) string {
	parts := make([]string, 0, 4)
	if result.ProjectKey != "" {
		parts = append(parts, "project "+result.ProjectKey)
	}
	if result.Agent != "" {
		parts = append(parts, "agent "+result.Agent)
	}
	if runner := config.RunnerDisplayName(result.Runner); runner != "" {
		parts = append(parts, "runner "+runner)
	}
	parts = append(parts, "job "+result.ID)
	return strings.Join(parts, " · ")
}

// jobEventLabel names a job event for a person (a notification title). An event with
// no label of its own keeps its wire name — better a raw type than no notification.
func jobEventLabel(lang i18n.Lang, eventType string) string {
	switch eventType {
	case EventJobNeedsReview:
		return i18n.T(lang, "notify.job.label_needs_review")
	case EventJobAwaitingApproval:
		return i18n.T(lang, "notify.job.label_awaiting_approval")
	case EventInteractionCreated:
		return i18n.T(lang, "notify.job.label_interaction")
	case EventSessionAwaitingReply:
		return i18n.T(lang, "notify.job.label_session_reply")
	}
	return eventType
}

// GetDelivery returns a single outbound notification delivery by id (GOFER_DELIVERY_ID),
// covering both job-backed and non-job (session / work) deliveries.
func (s *Service) GetDelivery(id int64) (jobstore.Delivery, bool, error) {
	if s.meta == nil {
		return jobstore.Delivery{}, false, nil
	}
	return s.meta.GetDelivery(id)
}

// ListDeliveriesByJob returns a job's webhook deliveries (E14) for the read-only
// deliveries view, forwarding to the metadata store.
func (s *Service) ListDeliveriesByJob(jobID string) ([]jobstore.Delivery, error) {
	return s.meta.ListDeliveriesByJob(jobID)
}

// ListJobEvents returns a job's append-only lifecycle events in seq order (E13),
// forwarding to the metadata store. sinceSeq > 0 returns only events after that
// cursor (the HTTP ?since / SSE incremental path). It does not consult in-memory
// state: events are durable-only (recordEvent writes them straight to the DB).
func (s *Service) ListJobEvents(jobID string, sinceSeq int64) ([]jobstore.JobEvent, error) {
	return s.meta.ListJobEvents(jobID, sinceSeq)
}

// ListScopedEventsDesc returns a NON-JOB scope's events newest first (LEAD-02): the
// plan event area walks the stream backwards from a `before` seq cursor. The scope id is
// the synthetic one the recorders use (PlanEventScope / AgentEventScope / …), the same
// id RecordScopedEvent writes under.
func (s *Service) ListScopedEventsDesc(scope string, before int64, limit int) ([]jobstore.JobEvent, error) {
	return s.meta.ListJobEventsDesc(scope, before, limit)
}
