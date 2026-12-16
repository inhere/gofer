// Package work is the work-item domain service (W1, design 2026-10-05): the layer
// above terminal sessions that records "what the human is doing", derives its status
// from the sessions, tracks reminders and produces the daily digest. It depends only on
// jobstore/config/notify; the entry layers (httpapi, mcpserver, commands) consume it
// and never the other way round (G022).
package work

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/notify"
	"github.com/inhere/gofer/internal/runner"
	"github.com/inhere/gofer/internal/util"
)

// Notifier is the outbound seam (job.Service implements it): the service knows WHEN a
// reminder is due, not about webhooks or config.
type Notifier interface {
	NotifyWork(eventType, projectKey, title, text, link, linkLabel string) int
	WebURL(path string) string
}

// JobState is what the status mapping needs to know about a linked job.
type JobState struct {
	Status             string
	PendingInteraction bool
	// PlanID is the plan the job belongs to ("" = none); an open decision of that plan
	// makes the work item "needs me" too (X2).
	PlanID string
}

// JobProbe looks up linked jobs' states in one call (job.Service via an adapter).
type JobProbe interface {
	JobStates(ids []string) map[string]JobState
}

const (
	// statusNeedsReview mirrors job.StatusNeedsReview (work must not import job).
	statusNeedsReview = "needs_review"

	// ParkedStaleSec is the "搁置超过 7 天" digest threshold.
	ParkedStaleSec = 7 * 24 * 3600
	// digestWindow keeps a server that comes up late in the day from sending a stale
	// "morning" digest hours after it was due.
	digestWindow = 6 * time.Hour
	// digestKVKey remembers the last date a digest was sent.
	digestKVKey = "digest_last_date"
	// digestRetryEvery spaces the retries of a digest that reached no webhook.
	digestRetryEvery = 30 * time.Minute

	// requestKeepSec is how long a finished request stays on the card.
	requestKeepSec = 24 * 3600

	syncDebounce = 300 * time.Millisecond
	tickEvery    = 30 * time.Second
)

// Service owns the work-item rules on top of the store.
type Service struct {
	store     *jobstore.Store
	notifier  Notifier
	probe     JobProbe
	messenger Messenger
	sayer     SessionSayer
	// transcripts / oneShot are the summarizer's seams (see summarize.go).
	transcripts TranscriptSource
	oneShot     OneShot
	sumMu       sync.Mutex
	sumSessions map[string]bool // sessions with a tidy-up in flight
	reqInflight map[string]bool // summarize requests with a tidy-up in flight
	cfgFn       func() config.WorkConfig
	// bgCfgFn reads server.background_agents (the unified session rotation thresholds
	// and the budget hard stops of the background agents); nil = the defaults.
	bgCfgFn func() config.BackgroundAgentsConfig
	nowFn   func() time.Time
	// settings is the extension-settings seam the noise rules read (noise.go); nil = the
	// registry defaults.
	settings Settings
	// promptMu guards prompts, the last prompt beat per session (see firstReportOf).
	promptMu sync.Mutex
	prompts  map[string]promptMark
	// dueHook is told when a reminder / park deadline came due and was announced (W2b: the
	// steward notes it as an event).
	dueHook func(w jobstore.WorkItem, reason string, at int64)
	// languageFor answers the language of the text gofer generates for an item of a
	// project: the project's language, else the server's (config.LanguageFor, design
	// 2026-10-27-i18n-design.md §3). nil = the DEPRECATED default.
	languageFor func(project string) i18n.Lang

	dirty chan struct{}
	// dirtyAll / dirtySessions record WHAT asked for a re-sync while the debounce runs:
	// a job / decision / session write re-syncs every open item, a hook heartbeat (which
	// the store does not announce) only the items of that one session.
	pendMu        sync.Mutex
	dirtyAll      bool
	dirtySessions map[string]struct{}

	mu sync.Mutex // serialises Tick (sync + reminders + digest)
	// digestTriedAt is when an unsubscribed digest was last attempted (OBS-13); it throttles
	// the retry (and its warning) to digestRetryEvery instead of once per tick. Guarded by mu.
	digestTriedAt time.Time

	// bg tracks the background work this service starts (auto hand-over, tidy-ups) so
	// tests and shutdown can wait for it.
	bg sync.WaitGroup

	// life guards the shutdown state (Close): once closed, spawn and Run start nothing,
	// closing wakes the loops and cancels bgCtx so in-flight background work returns.
	life    sync.Mutex
	closed  bool
	closing chan struct{}
	bgCtx   context.Context
	bgStop  context.CancelFunc
	runs    sync.WaitGroup // Run loops
}

// closeWait bounds how long Close waits for the background work (var: tests shorten it).
var closeWait = 10 * time.Second

// lifeInit lazily creates the shutdown state. Callers hold s.life.
func (s *Service) lifeInit() {
	if s.closing == nil {
		s.closing = make(chan struct{})
		s.bgCtx, s.bgStop = context.WithCancel(context.Background())
	}
}

// BackgroundContext is the context background tasks run under; Close cancels it.
func (s *Service) BackgroundContext() context.Context {
	s.life.Lock()
	defer s.life.Unlock()
	s.lifeInit()
	return s.bgCtx
}

// spawn runs fn in the background, tracked by WaitIdle and Close. It reports false (and
// runs nothing) once the service is closed.
func (s *Service) spawn(fn func()) bool {
	s.life.Lock()
	if s.closed {
		s.life.Unlock()
		return false
	}
	s.bg.Add(1)
	s.life.Unlock()
	go func() {
		defer s.bg.Done()
		fn()
	}()
	return true
}

// Close stops the Run loops and background tasks and waits for them, at most closeWait;
// it returns an error when something was still running then. Safe to call more than
// once, and before Run ever started. Call it before the store is closed.
func (s *Service) Close() error {
	s.life.Lock()
	s.lifeInit()
	if !s.closed {
		s.closed = true
		close(s.closing)
		s.bgStop()
	}
	s.life.Unlock()
	done := make(chan struct{})
	go func() {
		s.runs.Wait()
		s.bg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-time.After(closeWait):
		return fmt.Errorf("work: background tasks still running after %v", closeWait)
	}
}

// WaitIdle blocks until every background task started so far has finished (tests).
func (s *Service) WaitIdle() { s.bg.Wait() }

// New builds the service over the shared job store.
func New(store *jobstore.Store) *Service {
	s := &Service{store: store, nowFn: time.Now, dirty: make(chan struct{}, 1), dirtySessions: map[string]struct{}{}}
	// The capture box learns what happened to a letter it dispatched to a session from the
	// store's letter transitions (mail_feedback.go).
	s.watchMail()
	return s
}

// SetNotifier injects the notification seam (nil = no notifications).
func (s *Service) SetNotifier(n Notifier) { s.notifier = n }

// SetJobProbe injects the linked-job lookup (nil = jobs never influence the status).
func (s *Service) SetJobProbe(p JobProbe) { s.probe = p }

// SetConfigFn supplies the live work: config block (read on every tick, so a hot
// reload applies to the next one). nil keeps the defaults.
func (s *Service) SetConfigFn(fn func() config.WorkConfig) { s.cfgFn = fn }

// SetBackgroundAgentsFn supplies the live server.background_agents config block (read
// on every tidy-up). nil keeps the defaults.
func (s *Service) SetBackgroundAgentsFn(fn func() config.BackgroundAgentsConfig) { s.bgCfgFn = fn }

// SetDueHook installs the observer of announced reminders / park deadlines (nil = none).
func (s *Service) SetDueHook(fn func(w jobstore.WorkItem, reason string, at int64)) { s.dueHook = fn }

// SetLanguageFor injects the config's language resolution (config.LanguageFor): the
// language of every text this service sends into a session.
func (s *Service) SetLanguageFor(f func(project string) i18n.Lang) { s.languageFor = f }

// lang is the language of the text this service writes for an item of project.
func (s *Service) lang(project string) i18n.Lang {
	if s.languageFor == nil {
		return i18n.Default
	}
	return i18n.Resolve(s.languageFor(project))
}

// SetNow overrides the clock (tests).
func (s *Service) SetNow(fn func() time.Time) {
	if fn != nil {
		s.nowFn = fn
	}
}

// Store exposes the underlying store for the entry layers' simple reads.
func (s *Service) Store() *jobstore.Store { return s.store }

func (s *Service) cfg() config.WorkConfig {
	if s.cfgFn != nil {
		return s.cfgFn()
	}
	return config.WorkConfig{}
}

// ---------------------------------------------------------------- session hooks

// OnHumanPrompt is called when a HUMAN typed a prompt in a session (the hook's title
// is the prompt's first line): the prompt is counted (the short-session rule reads the
// count). It no longer creates a work item: since design 2026-11-01 §4.2 an item is
// explicit — a person creates it, a plan binds it, or a session reports it with `gofer
// work report`. Errors are logged, never returned — the session relay must not fail
// because of work items.
func (s *Service) OnHumanPrompt(a jobstore.AgentSession, prompt string) {
	if s == nil || s.store == nil {
		return
	}
	title := jobstore.FirstLine(prompt, 120)
	if title == "" || !s.firstReportOf(a.SessionID, title) {
		return
	}
	if _, err := s.store.IncrementSessionHumanPrompts(a.SessionID); err != nil {
		slog.Warn("work.prompt_count_failed", "event", "work.prompt_count_failed", "session", a.SessionID, "err", err)
	}
}

// promptDedupeWindow is how long a repeated (session, prompt) pair counts as the same ask:
// the hook retries a beat whose response it never saw, and the relay cannot tell that retry
// from a fresh one any other way. A person typing the very same first line twice inside
// this window is the rare case we accept losing.
const promptDedupeWindow = 10 * time.Second

// promptMark is the last counted prompt of one session.
type promptMark struct {
	title string
	at    time.Time
}

// firstReportOf reports whether this (session, prompt) pair is the first report of that
// ask — false for an immediately repeated beat, so a retried heartbeat cannot inflate the
// prompt count and draft a work item one prompt too early.
func (s *Service) firstReportOf(sid, title string) bool {
	if sid == "" {
		return false
	}
	now := s.nowFn()
	s.promptMu.Lock()
	defer s.promptMu.Unlock()
	if s.prompts == nil {
		s.prompts = map[string]promptMark{}
	}
	if m, ok := s.prompts[sid]; ok && m.title == title && now.Sub(m.at) < promptDedupeWindow {
		return false
	}
	if len(s.prompts) > 512 { // keep the map from growing with every session ever seen
		for k, m := range s.prompts {
			if now.Sub(m.at) >= promptDedupeWindow {
				delete(s.prompts, k)
			}
		}
	}
	s.prompts[sid] = promptMark{title: title, at: now}
	return true
}

// OnSessionBeat is called after a hook heartbeat was applied: the store does not
// announce heartbeats (they are too chatty for the browser), but a Stop / prompt beat
// is exactly what moves a work item between "active" and "needs me", so the service
// re-syncs that session's items shortly (debounced, one session only).
func (s *Service) OnSessionBeat(a jobstore.AgentSession) { s.MarkSessionDirty(a.SessionID) }

// MarkSessionDirty schedules a re-sync of the work items that session belongs to.
func (s *Service) MarkSessionDirty(sid string) {
	if s == nil || sid == "" {
		return
	}
	s.pendMu.Lock()
	s.dirtySessions[sid] = struct{}{}
	s.pendMu.Unlock()
	s.wake()
}

// MarkDirty asks for a status re-sync of every open work item. It never blocks and
// coalesces bursts: serve calls it for every session / job / decision write.
func (s *Service) MarkDirty() {
	if s == nil {
		return
	}
	s.pendMu.Lock()
	s.dirtyAll = true
	s.pendMu.Unlock()
	s.wake()
}

func (s *Service) wake() {
	select {
	case s.dirty <- struct{}{}:
	default:
	}
}

// syncPending drains what MarkDirty / MarkSessionDirty collected.
func (s *Service) syncPending() {
	s.pendMu.Lock()
	all := s.dirtyAll
	sids := s.dirtySessions
	s.dirtyAll = false
	s.dirtySessions = map[string]struct{}{}
	s.pendMu.Unlock()
	if all {
		s.SyncAll()
		return
	}
	for sid := range sids {
		items, err := s.store.ListWorkItems(jobstore.WorkListOpts{SessionID: sid, Limit: 50})
		if err != nil {
			continue
		}
		for _, w := range items {
			if w.StatusSource == jobstore.WorkSourceAuto {
				s.SyncItem(w.ID)
			}
		}
	}
}

// Run drives the debounced sync and the periodic Tick until stop closes.
func (s *Service) Run(stop <-chan struct{}) {
	s.life.Lock()
	if s.closed {
		s.life.Unlock()
		return
	}
	s.lifeInit()
	closing := s.closing
	s.runs.Add(1)
	s.life.Unlock()
	defer s.runs.Done()
	t := time.NewTicker(tickEvery)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-closing:
			return
		case <-s.dirty:
			select {
			case <-time.After(syncDebounce):
			case <-stop:
				return
			case <-closing:
				return
			}
			select { // swallow the burst that arrived during the debounce
			case <-s.dirty:
			default:
			}
			s.syncPending()
		case <-t.C:
			s.Tick(s.nowFn())
		}
	}
}

// ---------------------------------------------------------------- status mapping

// derivedStatus maps the current sessions (and linked jobs) onto a work status.
// ok=false means "no opinion" — an idle / offline / ended session leaves the status
// where it is (design §5: offline only labels the card).
//
// planWait is the (non-empty) description of an open plan decision the item is waiting
// on (see planDecisionWait); it ranks with a pending job interaction.
func derivedStatus(lang i18n.Lang, sessions []jobstore.AgentSession, jobs map[string]JobState, planWait string) (status, reason string, ok bool) {
	running := false
	for _, a := range sessions {
		switch a.State {
		case jobstore.SessionWaitingReply:
			return jobstore.WorkNeedsMe, i18n.T(lang, "work.derived.waiting_reply"), true
		case jobstore.SessionNeedsAttention:
			return jobstore.WorkNeedsMe, i18n.T(lang, "work.derived.needs_attention"), true
		case jobstore.SessionRunning, jobstore.SessionHandedOff:
			running = true
		}
	}
	for _, j := range jobs {
		if j.PendingInteraction {
			return jobstore.WorkNeedsMe, i18n.T(lang, "work.derived.job_interaction"), true
		}
	}
	if planWait != "" {
		return jobstore.WorkNeedsMe, planWait, true
	}
	for _, j := range jobs {
		if j.Status == statusNeedsReview {
			return jobstore.WorkReview, i18n.T(lang, "work.derived.job_review"), true
		}
	}
	if running {
		return jobstore.WorkActive, i18n.T(lang, "work.derived.running"), true
	}
	return "", "", false
}

// linkedJobIDs gathers the jobs a work item should react to: what its current sessions
// watch plus explicit job links.
func (s *Service) linkedJobIDs(id string, sessionIDs []string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(j string) {
		if j != "" && !seen[j] {
			seen[j] = true
			out = append(out, j)
		}
	}
	for _, sid := range sessionIDs {
		if ws, err := s.store.ListSessionJobWatches(sid); err == nil {
			for _, w := range ws {
				add(w.JobID)
			}
		}
	}
	if links, err := s.store.ListWorkLinks(id); err == nil {
		for _, l := range links {
			if l.Kind == jobstore.WorkLinkJob {
				add(l.Ref)
			}
		}
	}
	return out
}

func (s *Service) currentSessions(id string) ([]jobstore.AgentSession, []string, error) {
	rows, err := s.store.ListWorkItemSessions(id)
	if err != nil {
		return nil, nil, err
	}
	var sess []jobstore.AgentSession
	var ids []string
	for _, r := range rows {
		if r.Role != jobstore.WorkSessionCurrent {
			continue
		}
		ids = append(ids, r.SessionID)
		if a, ok, err := s.store.GetAgentSession(r.SessionID); err == nil && ok {
			sess = append(sess, a)
		}
	}
	return sess, ids, nil
}

// SyncItem re-derives one item's status from its sessions. Only an item whose status
// is still owned by `auto` moves (a human's or a report's status wins).
func (s *Service) SyncItem(id string) {
	w, ok, err := s.store.GetWorkItem(id)
	if err != nil || !ok || w.StatusSource != jobstore.WorkSourceAuto || jobstore.WorkStatusFinal(w.Status) || w.Status == jobstore.WorkCaptured || w.MergedInto != "" {
		return
	}
	sess, ids, err := s.currentSessions(id)
	if err != nil {
		return
	}
	// Every linked issue is closed: the goal is met, so the item keeps the status it has instead of
	// following the sessions still running on it (issue_settled.go).
	if s.noteIssuesSettled(w) {
		return
	}
	var jobs map[string]JobState
	if s.probe != nil {
		if jids := s.linkedJobIDs(id, ids); len(jids) > 0 {
			jobs = s.probe.JobStates(jids)
		}
	}
	lang := s.lang(w.ProjectKey)
	status, reason, ok := derivedStatus(lang, sess, jobs, s.planDecisionWait(lang, id, jobs))
	if !ok {
		return
	}
	changed, err := s.store.SetWorkItemAutoStatus(id, status, reason)
	if err != nil {
		slog.Warn("work.sync_failed", "event", "work.sync_failed", "id", id, "err", err)
		return
	}
	if changed && status == jobstore.WorkNeedsMe {
		if cur, found, _ := s.store.GetWorkItem(id); found {
			s.notifyNeedsMe(cur, reason)
		}
	}
}

// SyncAll re-syncs every open auto-status item.
func (s *Service) SyncAll() {
	items, err := s.store.ListWorkItems(WorkListOptsOpen())
	if err != nil {
		return
	}
	for _, w := range items {
		if w.StatusSource == jobstore.WorkSourceAuto {
			s.SyncItem(w.ID)
		}
		s.checkLinkedCompletion(w.ID)
		// A flow that finished before its issue was closed (the tracker sync closes it, which
		// emits no change of its own): the sweep is where that second order is noticed.
		s.closeIfFlowSettled(w.ID)
	}
}

// WorkListOptsOpen lists every open (not done/dropped/merged) item.
func WorkListOptsOpen() jobstore.WorkListOpts { return jobstore.WorkListOpts{Limit: 2000} }

// ---------------------------------------------------------------- writes

var errEmptyReport = errors.New("report needs at least one of goal, status, blocker, next, summary")

// ErrEmptyReport is returned for a report that says nothing.
var ErrEmptyReport = errEmptyReport

// ReportInput is a session's self-report (`gofer work report`, gofer_work_report).
type ReportInput struct {
	Goal    string
	Status  string
	Blocker string
	Next    string
	Summary string
	// By is the journal author ("session:<sid>(<agent>)", "job:<id>", "human:<caller>").
	By string
	// RequestID names the ledger request this report answers (`gofer work report
	// --request <id>`); it must belong to the item.
	RequestID string
}

// Report applies a session's self-report: free-text fields are stored, the status is
// honoured under the human-priority rule (a person's status only yields to an explicit
// `active` — "the blocker is gone"), and one `report` journal line records it.
func (s *Service) Report(id string, in ReportInput) (jobstore.WorkItem, error) {
	in.Goal, in.Status, in.Blocker = strings.TrimSpace(in.Goal), strings.TrimSpace(in.Status), strings.TrimSpace(in.Blocker)
	in.Next, in.Summary = strings.TrimSpace(in.Next), strings.TrimSpace(in.Summary)
	if in.Goal == "" && in.Status == "" && in.Blocker == "" && in.Next == "" && in.Summary == "" {
		return jobstore.WorkItem{}, ErrEmptyReport
	}
	if in.Status != "" && !jobstore.ValidWorkStatus(in.Status) {
		return jobstore.WorkItem{}, fmt.Errorf("%w: invalid status %q", jobstore.ErrWorkInvalid, in.Status)
	}
	cur, ok, err := s.store.GetWorkItem(id)
	if err != nil {
		return jobstore.WorkItem{}, err
	}
	if !ok {
		return jobstore.WorkItem{}, jobstore.ErrWorkItemNotFound
	}
	in.RequestID = strings.TrimSpace(in.RequestID)
	if err := s.checkRequest(id, in.RequestID); err != nil {
		return jobstore.WorkItem{}, err
	}
	lang := s.lang(cur.ProjectKey)
	var p jobstore.WorkItemPatch
	p.Quiet = true
	var notes []string
	if in.Goal != "" {
		p.Goal = &in.Goal
		notes = append(notes, i18n.T(lang, "work.report.goal", "value", in.Goal))
		if cur.Unsorted {
			f := false
			p.Unsorted = &f
		}
	}
	if in.Blocker != "" {
		p.BlockerText = &in.Blocker
		notes = append(notes, i18n.T(lang, "work.report.blocker", "value", in.Blocker))
	}
	if in.Next != "" {
		p.NextStep = &in.Next
		notes = append(notes, i18n.T(lang, "work.report.next", "value", in.Next))
	}
	if in.Summary != "" {
		p.Summary = &in.Summary
		notes = append(notes, i18n.T(lang, "work.report.summary", "value", in.Summary))
	}
	resync := false
	if in.Status != "" {
		switch {
		case cur.Status == jobstore.WorkCaptured:
			// Capture-box items only leave captured through the capture box.
			notes = append(notes, i18n.T(lang, "work.report.status_captured", "status", in.Status))
		case jobstore.WorkStatusFinal(in.Status):
			notes = append(notes, i18n.T(lang, "work.report.status_final", "status", in.Status))
		case in.Status == jobstore.WorkActive:
			// An explicit "unblocked": the human lock is released and the session
			// mapping takes over again.
			a := jobstore.WorkSourceAuto
			p.StatusSource = &a
			if cur.Status != jobstore.WorkActive && cur.StatusSource != jobstore.WorkSourceAuto {
				st := jobstore.WorkActive
				p.Status = &st
			}
			notes = append(notes, i18n.T(lang, "work.report.status_unblocked"))
			resync = true
		case cur.StatusSource == jobstore.WorkSourceHuman:
			notes = append(notes, i18n.T(lang, "work.report.status_human", "status", in.Status))
		default:
			st, src := in.Status, jobstore.WorkSourceReport
			p.Status, p.StatusSource = &st, &src
			notes = append(notes, i18n.T(lang, "work.report.status_set", "status", in.Status))
		}
	}
	by := s.normalizeBy(strings.TrimSpace(in.By))
	if by == "" {
		by = "session"
	}
	w, _, err := s.store.UpdateWorkItem(id, p, 0, by)
	if err != nil {
		return jobstore.WorkItem{}, err
	}
	s.notifyEnteredNeedsMe(cur.Status, w, i18n.T(lang, "work.notify.reported", "by", by))
	if _, err := s.store.AppendWorkJournal(id, jobstore.WorkJournalReport, strings.Join(notes, "\n"), by); err != nil {
		return jobstore.WorkItem{}, err
	}
	s.answerRequest(id, in.RequestID)
	if resync {
		s.SyncItem(id)
		w, _, _ = s.store.GetWorkItem(id)
	}
	return w, nil
}

// Park parks an item: status parked (a person's status), an optional wake-up time and
// a free-text condition ("到货后继续").
func (s *Service) Park(id string, until int64, note, by string) (jobstore.WorkItem, error) {
	by = s.normalizeBy(by)
	prev, _, _ := s.store.GetWorkItem(id)
	st := jobstore.WorkParked
	p := jobstore.WorkItemPatch{Status: &st, ParkUntil: &until, ParkNote: &note}
	w, _, err := s.store.UpdateWorkItem(id, p, 0, by)
	if err == nil {
		s.maybeAutoHandoff(id, prev.Status, w.Status, by)
		s.notifyEnteredNeedsMe(prev.Status, w, i18n.T(s.lang(w.ProjectKey), "work.notify.marked_needs_me", "by", by))
	}
	return w, err
}

// Update applies a patch with the cross-field rules the store does not know: filling
// in the goal of a draft marks it sorted.
func (s *Service) Update(id string, p jobstore.WorkItemPatch, expectedRev int64, by string) (jobstore.WorkItem, error) {
	by = s.normalizeBy(by)
	if p.Goal != nil && strings.TrimSpace(*p.Goal) != "" && p.Unsorted == nil {
		if cur, ok, _ := s.store.GetWorkItem(id); ok && cur.Unsorted {
			f := false
			p.Unsorted = &f
		}
	}
	prev, _, _ := s.store.GetWorkItem(id)
	w, _, err := s.store.UpdateWorkItem(id, p, expectedRev, by)
	if err == nil && p.StatusSource != nil && *p.StatusSource == jobstore.WorkSourceAuto {
		s.SyncItem(id)
		w, _, _ = s.store.GetWorkItem(id)
	}
	if err == nil && p.Status != nil {
		s.maybeAutoHandoff(id, prev.Status, w.Status, by)
		s.notifyEnteredNeedsMe(prev.Status, w, i18n.T(s.lang(w.ProjectKey), "work.notify.marked_needs_me", "by", by))
		s.withdrawHeldLetters(prev.Status, w, by)
	}
	return w, err
}

// ---------------------------------------------------------------- views

// SessionBrief is the slice of a session a work card shows.
type SessionBrief struct {
	SessionID  string `json:"session_id"`
	Role       string `json:"role"`
	Agent      string `json:"agent,omitempty"`
	Runner     string `json:"runner,omitempty"`
	ProjectKey string `json:"project_key,omitempty"`
	Cwd        string `json:"cwd,omitempty"`
	Title      string `json:"title,omitempty"`
	// PeerName is the agent's own session name (Claude Code `name`), copyable as the
	// SendMessage address; empty until the hook reports one.
	PeerName    string `json:"peer_name,omitempty"`
	State       string `json:"state,omitempty"`
	RelayMode   string `json:"relay_mode,omitempty"`
	LastMessage string `json:"last_message,omitempty"`
	LastSeenAt  int64  `json:"last_seen_at,omitempty"`
	// Offline is true when the session's process is gone (offline / ended) or the row no
	// longer exists (Missing).
	Offline bool `json:"offline"`
	Missing bool `json:"missing,omitempty"`
	// Kind is "job" when the id is an ACP persistent / interactive pty session's JOB id
	// (open it at /jobs/<id>); empty for a terminal relay session.
	Kind string `json:"kind,omitempty"`
}

// KindJob marks a SessionBrief whose id is a job id (ACP persistent / pty session).
const KindJob = "job"

// IsJobSession reports whether id is a job id (see SessionBrief.Kind).
func (s *Service) IsJobSession(id string) bool { return s.isJobSession(id) }

// jobBrief describes an ACP / pty session job attached to a work item by its job id.
func jobBrief(rec jobstore.JobRecord, role string) SessionBrief {
	return SessionBrief{
		SessionID: rec.ID, Role: role, Agent: rec.Agent, Runner: rec.Runner, ProjectKey: rec.ProjectKey,
		Cwd: rec.Cwd, State: rec.Status, LastSeenAt: rec.UpdatedAt, Kind: KindJob,
		Offline: jobStatusEnded(rec.Status),
	}
}

func jobStatusEnded(st string) bool {
	switch st {
	case "done", "failed", "cancelled", "timeout", "rejected":
		return true
	}
	return false
}

// ItemView is a work item as the entry layers return it.
type ItemView struct {
	jobstore.WorkItem
	// LastActivityAt shadows the stored value with max(stored, current sessions' last
	// seen), so the card's "last activity" follows the terminals too.
	LastActivityAt int64          `json:"last_activity_at"`
	Due            bool           `json:"due"`
	Sessions       []SessionBrief `json:"sessions"`
	SessionIDs     []string       `json:"session_ids"`
	SessionOffline bool           `json:"session_offline"`
	// Usage is the token usage (main + sub-agents) summed over the item's CURRENT
	// terminal sessions (N2 §A); nil when none of them reported any.
	Usage *runner.Usage       `json:"usage,omitempty"`
	Links []jobstore.WorkLink `json:"links"`
	// FieldSources says who last wrote goal / blocker / next / summary and when.
	FieldSources map[string]jobstore.WorkFieldSource `json:"field_sources"`
	// Requests are the in-flight report / hand-over / tidy-up requests plus the ones that
	// finished within the last day (the card shows what became of them).
	Requests []jobstore.WorkRequest `json:"requests"`
	// Suggestions are the summarizer's pending proposals for fields it may not overwrite.
	Suggestions []jobstore.WorkSuggestion `json:"suggestions"`
	// Milestones are the newest journal milestones (WORK-06, up to 5, oldest first).
	Milestones []jobstore.WorkJournalEntry `json:"milestones"`
	// Health / HealthReason are the N3 lane health (ok | at_risk | stalled | blocked) and
	// why; the reason is empty for ok.
	Health       string `json:"health"`
	HealthReason string `json:"health_reason,omitempty"`
	// LinkedJobs (newest first) and Plans are the linked jobs / plans the health was
	// computed from; internal to the server (the Today lanes reuse them).
	LinkedJobs []jobstore.JobRecord `json:"-"`
	Plans      []jobstore.Plan      `json:"-"`
}

// DetailView adds the journal to the item view; Sessions then holds current AND past.
type DetailView struct {
	ItemView
	Journal []jobstore.WorkJournalEntry `json:"journal"`
	// Notes are the parts of an update that were deliberately not applied (a steward update
	// that asked for a status a person's own status outranks); empty on every other read.
	Notes []string `json:"notes,omitempty"`
	// IssueMirror is the tracker-mirror state of every issue the item links (closed | open |
	// missing) and IssueMirrorHint the sentence that says what to do about a missing one: an
	// issue the mirror does not hold cannot be judged closed, so the item never closes by
	// itself until its repository syncs. The hint is empty when the mirror has them all.
	IssueMirror     []jobstore.LinkedIssueState `json:"issue_mirror,omitempty"`
	IssueMirrorHint string                      `json:"issue_mirror_hint,omitempty"`
}

// MirrorMissing returns the items whose flow reached done but which cannot close by themselves
// because a linked issue is absent from the tracker mirror (the 「等我」 hint card reads this).
func (s *Service) MirrorMissing() ([]jobstore.MirrorMissingItem, error) {
	return s.store.MirrorMissingItems(0)
}

// mirrorHint names the issues the mirror lacks and the repositories that have to sync, in lang.
func mirrorHint(lang i18n.Lang, states []jobstore.LinkedIssueState) string {
	var issues, repos []string
	seen := map[string]bool{}
	for _, st := range states {
		if st.State != jobstore.IssueMirrorMissing {
			continue
		}
		issues = append(issues, st.IssueID)
		if st.TrackerID != "" && !seen[st.TrackerID] {
			seen[st.TrackerID] = true
			repos = append(repos, st.TrackerID)
		}
	}
	if len(issues) == 0 {
		return ""
	}
	if len(repos) == 0 {
		return i18n.T(lang, "work.issue_mirror.unknown_repo", "issues", strings.Join(issues, ", "))
	}
	return i18n.T(lang, "work.issue_mirror.hint", "issues", strings.Join(issues, ", "), "repos", strings.Join(repos, ", "))
}

func brief(a jobstore.AgentSession, role string) SessionBrief {
	msg := a.LastMessage
	if r := []rune(msg); len(r) > 300 {
		msg = string(r[:300]) + "…"
	}
	return SessionBrief{
		SessionID: a.SessionID, Role: role, Agent: a.Agent, Runner: a.Runner, ProjectKey: a.ProjectKey,
		Cwd: a.Cwd, Title: a.Title, PeerName: a.PeerName, State: a.State, RelayMode: a.RelayMode, LastMessage: msg, LastSeenAt: a.LastSeenAt,
		Offline: a.State == jobstore.SessionOffline || a.State == jobstore.SessionEnded,
	}
}

func (s *Service) view(lang i18n.Lang, w jobstore.WorkItem, now int64, includePast bool) (ItemView, error) {
	if lang == "" {
		lang = s.lang(w.ProjectKey)
	}
	rows, err := s.store.ListWorkItemSessions(w.ID)
	if err != nil {
		return ItemView{}, err
	}
	v := ItemView{WorkItem: w, LastActivityAt: w.LastActivityAt, Sessions: []SessionBrief{}, SessionIDs: []string{}}
	curTotal, curOffline := 0, 0
	var usage runner.Usage
	hasUsage := false
	for _, r := range rows {
		current := r.Role == jobstore.WorkSessionCurrent
		if !current && !includePast {
			continue
		}
		a, ok, err := s.store.GetAgentSession(r.SessionID)
		if err != nil {
			return ItemView{}, err
		}
		var b SessionBrief
		if ok {
			b = brief(a, r.Role)
			if su := jobstore.ParseSessionUsage(a.UsageJSON); current && !su.Empty() {
				t := su.Total()
				usage = usage.Plus(t)
				hasUsage = true
			}
		} else if rec, isJob, jerr := s.store.GetJob(r.SessionID); jerr == nil && isJob {
			b = jobBrief(rec, r.Role)
		} else if rec, found, jerr := s.jobBySessionID(r.SessionID); jerr == nil && found {
			b = jobBrief(rec, r.Role)
			b.SessionID = r.SessionID
		} else {
			b = SessionBrief{SessionID: r.SessionID, Role: r.Role, Missing: true, Offline: true}
		}
		if current {
			v.SessionIDs = append(v.SessionIDs, r.SessionID)
			curTotal++
			if b.Offline {
				curOffline++
			}
			if b.LastSeenAt > v.LastActivityAt {
				v.LastActivityAt = b.LastSeenAt
			}
		}
		v.Sessions = append(v.Sessions, b)
	}
	if hasUsage {
		usage.Source = ""
		v.Usage = &usage
	}
	v.SessionOffline = curTotal > 0 && curOffline == curTotal && !jobstore.WorkStatusFinal(w.Status)
	v.Due = !jobstore.WorkStatusFinal(w.Status) && w.Status != jobstore.WorkCaptured && ((w.RemindAt > 0 && w.RemindAt <= now) ||
		(w.Status == jobstore.WorkParked && w.ParkUntil > 0 && w.ParkUntil <= now))
	links, err := s.store.ListWorkLinks(w.ID)
	if err != nil {
		return ItemView{}, err
	}
	v.Links = links
	for i := range v.Links {
		v.Links[i].WorkItemID = ""
	}
	if v.FieldSources, err = s.store.WorkFieldSources(w.ID); err != nil {
		return ItemView{}, err
	}
	if v.Requests, err = s.store.RecentWorkRequests(w.ID, now-requestKeepSec); err != nil {
		return ItemView{}, err
	}
	for i := range v.Requests {
		v.Requests[i].Text = ""
	}
	if v.Suggestions, err = s.store.ListWorkSuggestions(w.ID); err != nil {
		return ItemView{}, err
	}
	s.fillHealth(lang, &v, now)
	return v, nil
}

// List returns the item views for the filter, most recently active first.
func (s *Service) List(o jobstore.WorkListOpts) ([]ItemView, error) {
	return s.ListIn("", o)
}

// ListIn is List with the read-time text (health reasons) in lang; "" renders each item
// in its project's language.
func (s *Service) ListIn(lang i18n.Lang, o jobstore.WorkListOpts) ([]ItemView, error) {
	now := s.nowFn().Unix()
	if o.Now == 0 {
		o.Now = now
	}
	items, err := s.store.ListWorkItems(o)
	if err != nil {
		return nil, err
	}
	out := make([]ItemView, 0, len(items))
	for _, w := range items {
		v, err := s.view(lang, w, now, false)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].LastActivityAt > out[j].LastActivityAt })
	return out, nil
}

// Detail returns one item with its full journal and all sessions.
func (s *Service) Detail(id string, journalLimit int) (DetailView, error) {
	return s.DetailIn("", id, journalLimit)
}

// DetailIn is Detail with the read-time text in lang ("" = the project's language).
func (s *Service) DetailIn(lang i18n.Lang, id string, journalLimit int) (DetailView, error) {
	w, ok, err := s.store.GetWorkItem(id)
	if err != nil {
		return DetailView{}, err
	}
	if !ok {
		return DetailView{}, jobstore.ErrWorkItemNotFound
	}
	v, err := s.view(lang, w, s.nowFn().Unix(), true)
	if err != nil {
		return DetailView{}, err
	}
	j, err := s.store.ListWorkJournal(id, journalLimit, 0)
	if err != nil {
		return DetailView{}, err
	}
	mirror, err := s.store.LinkedIssueStates(id)
	if err != nil {
		return DetailView{}, err
	}
	return DetailView{ItemView: v, Journal: j, IssueMirror: mirror, IssueMirrorHint: mirrorHint(lang, mirror)}, nil
}

// Summary counts for the page header and the badge.
type Summary struct {
	NeedsMe int `json:"needs_me"`
	Due     int `json:"due"`
	Open    int `json:"open"`
	// Captured is the number of capture-box items nobody sorted yet (they are not in Open): the
	// top bar shows a count entry only while it is above zero.
	Captured int `json:"captured"`
}

// Summarize returns the header counts.
func (s *Service) Summarize() (Summary, error) {
	counts, err := s.store.WorkCounts()
	if err != nil {
		return Summary{}, err
	}
	due, err := s.store.ListWorkItems(jobstore.WorkListOpts{Due: true, Now: s.nowFn().Unix()})
	if err != nil {
		return Summary{}, err
	}
	open := 0
	for st, n := range counts {
		if !jobstore.WorkStatusFinal(st) {
			open += n
		}
	}
	captured, err := s.store.CountCapturedWorkItems()
	if err != nil {
		return Summary{}, err
	}
	return Summary{NeedsMe: counts[jobstore.WorkNeedsMe], Due: len(due), Open: open, Captured: captured}, nil
}

// ---------------------------------------------------------------- tick: reminders + digest

// Tick runs one scan: status sync, due reminders, and the daily digest when it is time.
func (s *Service) Tick(now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.SyncAll()
	s.fireReminders(now)
	s.maybeDigest(now)
	s.advanceRequests(now)
	s.scanSummarize(now)
}

func (s *Service) fireReminders(now time.Time) {
	due, err := s.store.ListDueWorkItems(now.Unix())
	if err != nil {
		slog.Warn("work.remind_scan_failed", "event", "work.remind_scan_failed", "err", err)
		return
	}
	for _, w := range due {
		nowUnix := now.Unix()
		remindDue := w.RemindAt > 0 && w.RemindAt <= nowUnix && w.RemindedAt < w.RemindAt
		parkDue := w.Status == jobstore.WorkParked && w.ParkUntil > 0 && w.ParkUntil <= nowUnix && w.RemindedAt < w.ParkUntil
		// Both can be due at once; announce once and record the LATER deadline so
		// neither fires again.
		lang := s.lang(w.ProjectKey)
		reason, at := i18n.T(lang, "work.journal.remind_time"), w.RemindAt
		if parkDue && (!remindDue || w.ParkUntil >= w.RemindAt) {
			reason, at = i18n.T(lang, "work.journal.remind_park"), w.ParkUntil
		}
		if err := s.store.MarkWorkItemReminded(w.ID, at, i18n.T(lang, "work.journal.reminder_sent", "reason", reason)); err != nil {
			slog.Warn("work.remind_mark_failed", "event", "work.remind_mark_failed", "id", w.ID, "err", err)
			continue
		}
		if s.dueHook != nil {
			s.dueHook(w, reason, at)
		}
		if s.notifier == nil {
			continue
		}
		var b strings.Builder
		b.WriteString(reason)
		if w.ParkNote != "" && w.Status == jobstore.WorkParked {
			b.WriteString("\n" + i18n.T(lang, "work.report.park_note", "value", w.ParkNote))
		}
		if w.Goal != "" {
			b.WriteString("\n" + i18n.T(lang, "work.report.goal", "value", w.Goal))
		}
		if w.BlockerText != "" {
			b.WriteString("\n" + i18n.T(lang, "work.report.blocker", "value", w.BlockerText))
		}
		if w.NextStep != "" {
			b.WriteString("\n" + i18n.T(lang, "work.report.next", "value", w.NextStep))
		}
		s.notifier.NotifyWork(notify.EventWorkRemind, w.ProjectKey, i18n.T(lang, "work.notify.remind_title", "title", w.Title), b.String(),
			s.notifier.WebURL("/work?id="+w.ID), i18n.T(lang, "work.notify.open_item"))
	}
}

func (s *Service) maybeDigest(now time.Time) {
	c := s.cfg()
	if !c.WorkDigestEnabled() {
		return
	}
	h, m := c.DigestClock()
	todayAt := time.Date(now.Year(), now.Month(), now.Day(), h, m, 0, 0, now.Location())
	if now.Before(todayAt) || !now.Before(todayAt.Add(digestWindow)) {
		return
	}
	date := now.Format("2006-01-02")
	if last, _ := s.store.GetWorkKV(digestKVKey); last == date {
		return
	}
	if !s.digestTriedAt.IsZero() && now.Sub(s.digestTriedAt) < digestRetryEvery {
		return
	}
	s.digestTriedAt = now
	// OBS-13: only mark the day done once the digest actually reached a webhook, so a
	// subscription added later the same day still gets today's summary. The window
	// (digestWindow) bounds the retries; each tick re-warns, which is the point.
	if s.sendDigest(now) == 0 {
		return
	}
	if err := s.store.SetWorkKV(digestKVKey, date); err != nil {
		slog.Warn("work.digest_mark_failed", "event", "work.digest_mark_failed", "err", err)
	}
}

// Digest is the deterministic daily summary, computed from the database only.
type Digest struct {
	Title      string `json:"title"`
	Text       string `json:"text"`
	NeedsMe    int    `json:"needs_me"`
	Waiting    int    `json:"waiting_resource"`
	Onsite     int    `json:"needs_onsite"`
	Review     int    `json:"review"`
	ParkedOver int    `json:"parked_over_7d"`
	Yesterday  int    `json:"yesterday"`
}

// BuildDigest renders the digest for now (no side effects).
func (s *Service) BuildDigest(now time.Time) (Digest, error) {
	return s.BuildDigestScoped(now, nil)
}

// BuildDigestScoped is BuildDigest restricted to the caller's项目范围 (gofer-7798 第二期): a
// non-nil allow keeps only the work items whose project it accepts, and every count is summed
// over the kept items. nil = every item, the unchanged digest. The digest is structured counts
// only: the steward's model commentary no longer rides along (design 2026-11-01 §4.2).
func (s *Service) BuildDigestScoped(now time.Time, allow func(string) bool) (Digest, error) {
	return s.BuildDigestScopedIn("", now, allow)
}

// BuildDigestScopedIn is BuildDigestScoped with the digest text in lang. "" is the
// server's language (the digest has no single project): the notification path uses it,
// a read for the web passes the request language.
func (s *Service) BuildDigestScopedIn(lang i18n.Lang, now time.Time, allow func(string) bool) (Digest, error) {
	if lang == "" {
		lang = s.lang("")
	}
	// work.digest_slow: one WARN splitting the build into the item read and the rest.
	timer := util.NewPhaseTimer()
	defer timer.Report("work.digest_slow")
	items, err := s.store.ListWorkItems(jobstore.WorkListOpts{IncludeClosed: true, Limit: 2000})
	timer.Mark("list_items")
	if err != nil {
		return Digest{}, err
	}
	if allow != nil {
		kept := make([]jobstore.WorkItem, 0, len(items))
		for _, w := range items {
			if w.ProjectKey != "" && allow(w.ProjectKey) {
				kept = append(kept, w)
			}
		}
		items = kept
	}
	d := Digest{Title: i18n.T(lang, "work.digest.title", "date", now.Format("2006-01-02"))}
	startToday := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	startYesterday := startToday.AddDate(0, 0, -1)
	link := func(w jobstore.WorkItem) string {
		title := w.Title
		if u := s.webURL("/work?id=" + w.ID); u != "" {
			return fmt.Sprintf("[%s](%s)", title, u)
		}
		return title
	}
	var parked, yest []jobstore.WorkItem
	for _, w := range items {
		switch w.Status {
		case jobstore.WorkNeedsMe:
			d.NeedsMe++
		case jobstore.WorkWaitingResource:
			d.Waiting++
		case jobstore.WorkNeedsOnsite:
			d.Onsite++
		case jobstore.WorkReview:
			d.Review++
		case jobstore.WorkParked:
			since := w.StatusAt
			if since == 0 {
				since = w.UpdatedAt
			}
			if now.Unix()-since > ParkedStaleSec {
				parked = append(parked, w)
			}
		}
		if w.LastActivityAt >= startYesterday.Unix() && w.LastActivityAt < startToday.Unix() {
			yest = append(yest, w)
		}
	}
	d.ParkedOver, d.Yesterday = len(parked), len(yest)
	sort.SliceStable(parked, func(i, j int) bool { return parked[i].ID < parked[j].ID })
	sort.SliceStable(yest, func(i, j int) bool { return yest[i].ID < yest[j].ID })
	var b strings.Builder
	b.WriteString(i18n.T(lang, "work.digest.counts", "needs_me", d.NeedsMe, "waiting", d.Waiting, "onsite", d.Onsite, "review", d.Review))
	if d.ParkedOver > 0 {
		b.WriteString("\n\n" + i18n.T(lang, "work.digest.parked_head", "n", d.ParkedOver))
		for i, w := range parked {
			if i >= 10 {
				b.WriteString("\n" + i18n.T(lang, "work.digest.more", "n", len(parked)-i))
				break
			}
			b.WriteString("\n- " + link(w))
		}
	}
	if d.Yesterday > 0 {
		b.WriteString("\n\n" + i18n.T(lang, "work.digest.yesterday_head", "n", d.Yesterday))
		for i, w := range yest {
			if i >= 10 {
				b.WriteString("\n" + i18n.T(lang, "work.digest.more", "n", len(yest)-i))
				break
			}
			b.WriteString("\n- " + i18n.T(lang, "work.digest.item_status", "link", link(w), "status", statusLabelIn(lang, w.Status)))
		}
	}
	if d.NeedsMe+d.Waiting+d.Onsite+d.Review+d.ParkedOver+d.Yesterday == 0 {
		b.WriteString("\n\n" + i18n.T(lang, "work.digest.empty"))
	}
	d.Text = b.String()
	timer.Mark("render")
	return d, nil
}

func (s *Service) webURL(path string) string {
	if s.notifier == nil {
		return ""
	}
	return s.notifier.WebURL(path)
}

// SendDigest builds and sends the digest now (the manual trigger); it reports how many
// webhooks it was queued for.
func (s *Service) SendDigest(now time.Time) (Digest, int, error) {
	d, err := s.BuildDigest(now)
	if err != nil {
		return Digest{}, 0, err
	}
	n := 0
	if s.notifier != nil {
		n = s.notifier.NotifyWork(notify.EventWorkDigest, "", d.Title, d.Text, s.notifier.WebURL("/work"), i18n.T(s.lang(""), "work.notify.open_work"))
	}
	return d, n, nil
}

// sendDigest returns how many webhooks it was queued for (0 on error or no subscriber).
func (s *Service) sendDigest(now time.Time) int {
	_, n, err := s.SendDigest(now)
	if err != nil {
		slog.Warn("work.digest_failed", "event", "work.digest_failed", "err", err)
		return 0
	}
	return n
}

// statusLabelIn is the display name of a work status in lang ([work.status] in the
// catalog). An unknown status code (a caller's own value) passes through unchanged.
func statusLabelIn(lang i18n.Lang, st string) string {
	key := "work.status." + st
	if l := i18n.T(lang, key); l != key {
		return l
	}
	return st
}
