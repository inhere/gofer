package mcpserver

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/inhere/gofer/internal/client"
	"github.com/inhere/gofer/internal/job"
	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/template"
	"github.com/inhere/gofer/internal/trigger"
	"github.com/inhere/gofer/internal/work"
)

// clientBackend is the remote Backend: every method forwards to a central gofer
// serve over the HTTP client (internal/client). It is the counterpart to
// localBackend (E28 P3) — the gofer_* handlers keep input validation + view
// projection, while this backend turns each call into a /v1/... request. The
// project/agent/artifact views are produced here to be byte-for-byte shape
// compatible with localBackend (same non-nil empty slices, same field mapping)
// so client mode and standalone mode surface identical tool output.
type clientBackend struct {
	cli *client.Client
}

// NewClientBackend wires a Backend that forwards to the central serve at cli.
func NewClientBackend(cli *client.Client) Backend {
	return &clientBackend{cli: cli}
}

// RunJob submits asynchronously and returns the initial (queued/running)
// snapshot, matching localBackend.RunJob's submit semantics.
func (b *clientBackend) RunJob(req job.JobRequest) (job.JobResult, error) {
	return b.cli.SubmitJob(req)
}

// ListTemplates forwards the read to the central serve: the templates live on the
// server's disk, not on this process's.
func (b *clientBackend) ListTemplates(project string) ([]template.Info, error) {
	return b.cli.ListTemplates(project)
}

func (b *clientBackend) ListRefs(kind, id string) ([]client.Ref, error) {
	return b.cli.ListRefs(kind, id)
}

func (b *clientBackend) ListTriggers() ([]trigger.View, error) { return b.cli.ListTriggers() }

func (b *clientBackend) GetTrigger(name string) (trigger.View, error) { return b.cli.GetTrigger(name) }

func (b *clientBackend) TriggerDeliveries(name string, limit int) ([]trigger.DeliveryView, error) {
	return b.cli.TriggerDeliveries(name, limit)
}

func (b *clientBackend) GetJob(id string) (job.JobResult, error) {
	return b.cli.GetJob(id)
}

func (b *clientBackend) SetJobTitle(id, title string) (job.JobResult, error) {
	return b.cli.SetJobTitle(id, title)
}

func (b *clientBackend) SubmitJobResult(id string, in job.SelfResultInput) (job.JobResult, error) {
	return b.cli.SubmitJobResult(id, in)
}

func (b *clientBackend) CancelJob(id string) (job.JobResult, error) {
	return b.cli.CancelJob(id)
}

func (b *clientBackend) SayJob(id, message string) (job.JobResult, error) {
	return b.cli.SayJob(id, message)
}

func (b *clientBackend) EndJob(id string) (job.JobResult, error) {
	return b.cli.EndJob(id)
}

func (b *clientBackend) QueueFollowUp(id, prompt string, reviewEach bool) (job.FollowUp, error) {
	return b.cli.QueueFollowUp(id, prompt, reviewEach)
}

func (b *clientBackend) ListFollowUps(id string) ([]job.FollowUp, error) {
	return b.cli.ListFollowUps(id)
}

func (b *clientBackend) DropFollowUp(id string, followUpID int64) error {
	return b.cli.DropFollowUp(id, followUpID)
}

// RejectJob forwards the refusal to the central serve, whose own auth stamps the
// reviewer (by here is only used by the in-process backend). Nothing about the caller's
// identity rides along: the central serve reads it from the CREDENTIAL the request
// authenticated with, and since SEC-01 that refuses accept/reject for a job caller
// before the body is even read.
func (b *clientBackend) RejectJob(id, note string, resume bool) (job.ReviewOutcome, error) {
	return b.cli.RejectJob(id, note, resume)
}

// GetResult returns the job's result.json content (the get_job snapshot's
// ResultJSON), mirroring localBackend.GetResult.
func (b *clientBackend) GetResult(id string) (string, error) {
	r, err := b.cli.GetJob(id)
	if err != nil {
		return "", err
	}
	return r.ResultJSON, nil
}

func (b *clientBackend) GetInteractions(id string) ([]job.Interaction, error) {
	return b.cli.GetInteractions(id)
}

func (b *clientBackend) CreateInteraction(id string, in job.InteractionInput, timeoutSec int) (job.Interaction, error) {
	return b.cli.CreateInteraction(id, client.CreateInteractionRequest{
		Type: in.Type, Prompt: in.Prompt, Options: in.Options,
		Multi: in.Multi, AllowOther: in.AllowOther, Recommended: in.Recommended,
		TimeoutSec: timeoutSec,
	})
}

func (b *clientBackend) AnswerInteraction(id, iid, answer string) (job.Interaction, error) {
	return b.cli.AnswerInteraction(id, iid, answer)
}

func (b *clientBackend) PuntInteraction(id, iid string) error {
	return b.cli.PuntInteraction(id, iid)
}

func (b *clientBackend) ListPendingInteractions() ([]job.Interaction, error) {
	return b.cli.ListPendingInteractions()
}

// TailLog reads the server's legacy byte-tail response and optionally trims it
// further client-side. maxBytes<=0 means "no cap".
func (b *clientBackend) TailLog(id, stream string, maxBytes int64) (string, error) {
	s, err := b.cli.GetLogs(id, stream)
	if err != nil {
		return "", err
	}
	if maxBytes > 0 && int64(len(s)) > maxBytes {
		s = s[int64(len(s))-maxBytes:]
	}
	return s, nil
}

// ListProjects maps the server's project meta into projectEntry. host_path /
// container_path are left empty because the meta endpoint does not expose
// server-side filesystem paths (same as `project list --remote`, E38); AllowExec
// / MaxConcurrentJobs are likewise absent from the meta shape, so they stay zero.
// The slice is always non-nil (matching localBackend).
func (b *clientBackend) ListProjects() ([]projectEntry, error) {
	metas, err := b.cli.ListProjects()
	if err != nil {
		return nil, err
	}
	out := make([]projectEntry, 0, len(metas))
	for _, m := range metas {
		out = append(out, projectEntry{
			Key:            m.Key,
			DefaultAgent:   m.DefaultAgent,
			AllowedAgents:  m.AllowedAgents,
			AllowedRunners: m.AllowedRunners,
		})
	}
	return out, nil
}

// ListAgents maps the server's agent meta (already folded to name/type/available/
// detail by client.ListAgents) 1:1 into agentEntry. Non-nil empty slice matches
// localBackend.
func (b *clientBackend) ListAgents() ([]agentEntry, error) {
	metas, err := b.cli.ListAgents()
	if err != nil {
		return nil, err
	}
	out := make([]agentEntry, 0, len(metas))
	for _, m := range metas {
		out = append(out, agentEntry{
			Name:      m.Name,
			Type:      m.Type,
			Available: m.Available,
			Detail:    m.Detail,
		})
	}
	return out, nil
}

// GetArtifacts fetches the peer job's manifest. client.ListArtifacts returns the
// inner `[{name,size,mtime},...]` array (unwrapped from {"artifacts":[...]}) as
// raw JSON; parse it into the artifactView projection. An empty/absent manifest
// (nil/zero-length raw) yields a non-nil empty slice, matching localBackend.
func (b *clientBackend) GetArtifacts(id string) ([]artifactView, error) {
	raw, err := b.cli.ListArtifacts(id)
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 {
		return make([]artifactView, 0), nil
	}
	var items []job.ArtifactItem
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, fmt.Errorf("decode artifacts manifest: %w", err)
	}
	out := make([]artifactView, 0, len(items))
	for _, it := range items {
		out = append(out, artifactView{Name: it.Name, Size: it.Size, Mtime: it.Mtime})
	}
	return out, nil
}

// --- plan grouping (client 转发中央 serve) -----------------------------------

// WithPlanFlow returns a backend whose plan creates carry the flow arguments.
func (b *clientBackend) WithPlanFlow(issue, workItemID string, noStageHint bool) Backend {
	cp := *b
	cp.cli = b.cli.WithPlanFlow(client.PlanFlowOpts{Issue: issue, WorkItemID: workItemID, NoStageHint: noStageHint})
	return &cp
}

func (b *clientBackend) CreatePlan(title, description string, tags ...[]string) (planView, error) {
	return b.CreatePlanWithSupervisorSession(title, description, "", tags...)
}

func (b *clientBackend) CreatePlanWithSupervisorSession(title, description, supervisorSessionID string, tags ...[]string) (planView, error) {
	// The MCP tool takes no project: an MCP-created plan's items name their own
	// project (gofer_add_todo / gofer_update_todo `project`). The CLI is where
	// `plan create --project` belongs.
	p, err := b.cli.CreatePlanWithSupervisorSession("", title, description, "", "", supervisorSessionID, tags...)
	if err != nil {
		return planView{}, err
	}
	return clientPlanToView(p), nil
}

// CreatePlanForCurrentSession binds the plan to the agent session whose CLI
// started this `gofer mcp` process (client.AgentSessionEnvKeys in our env), when
// it is a live session the caller owns; otherwise the plan is created unbound.
func (b *clientBackend) CreatePlanForCurrentSession(title, description string, tags []string) (planView, error) {
	p, bind, err := b.cli.CreatePlanAutoSupervisor("", title, description, "", "", tags, os.Getenv)
	if err != nil {
		return planView{}, err
	}
	v := clientPlanToView(p)
	switch {
	case bind.Bound():
		v.SupervisorNote = "bound to the current agent session " + bind.Session.SessionID + " ($" + bind.EnvKey + ")"
	case bind.Reason != "":
		v.SupervisorNote = "not bound: " + bind.Reason + "; bind with gofer_set_plan_supervisor_session"
	}
	return v, nil
}

func (b *clientBackend) SetPlanSupervisorSessionID(planID, supervisorSessionID string) (planView, error) {
	p, err := b.cli.SetPlanSupervisorSessionID(planID, &supervisorSessionID)
	if err != nil {
		return planView{}, err
	}
	return clientPlanToView(p), nil
}

func (b *clientBackend) SetPlanCompleteOn(planID, completeOn string) (planView, error) {
	p, err := b.cli.SetPlanCompleteOn(planID, completeOn)
	if err != nil {
		return planView{}, err
	}
	return clientPlanToView(p), nil
}

func (b *clientBackend) SetPlanNotify(planID, notify string) (planView, error) {
	p, err := b.cli.SetPlanNotify(planID, notify)
	if err != nil {
		return planView{}, err
	}
	return clientPlanToView(p), nil
}

func (b *clientBackend) UpdatePlanTags(planID string, tags *[]string, untag []string) (planView, error) {
	p, err := b.cli.UpdatePlanTags(planID, tags, untag)
	if err != nil {
		return planView{}, err
	}
	return clientPlanToView(p), nil
}

func (b *clientBackend) ListPlans(tags []string, q string) ([]planView, error) {
	p, err := b.cli.ListPlans(client.PlanListOpts{Tags: tags, Q: q, Limit: jobstore.PlanListMaxLimit})
	if err != nil {
		return nil, err
	}
	out := make([]planView, 0, len(p.Plans))
	for _, plan := range p.Plans {
		out = append(out, clientPlanToView(plan))
	}
	return out, nil
}

func (b *clientBackend) AttachJob(planID, jobID string) (planView, error) {
	p, err := b.cli.AttachJob(planID, jobID)
	if err != nil {
		return planView{}, err
	}
	return clientPlanToView(p), nil
}

func (b *clientBackend) GetPlan(planID string) (planView, error) {
	p, err := b.cli.GetPlan(planID)
	if err != nil {
		return planView{}, err
	}
	return clientPlanToView(p), nil
}

func (b *clientBackend) GetPlanHandoff(planID string, version int) (jobstore.PlanHandoff, error) {
	h, err := b.cli.GetPlanHandoff(planID, version)
	if err != nil {
		return jobstore.PlanHandoff{}, err
	}
	return jobstore.PlanHandoff{PlanID: h.PlanID, Version: h.Version, Body: h.Body, By: h.By, At: h.At}, nil
}

func (b *clientBackend) SetPlanHandoff(planID, body string, expectedVersion int) (jobstore.PlanHandoff, error) {
	h, err := b.cli.SetPlanHandoff(planID, body, expectedVersion)
	if err != nil {
		return jobstore.PlanHandoff{}, err
	}
	return jobstore.PlanHandoff{PlanID: h.PlanID, Version: h.Version, Body: h.Body, By: h.By, At: h.At}, nil
}

func (b *clientBackend) AddTodo(planID, title, jobID, note string, patch jobstore.TodoPatch) (todoView, error) {
	t, err := b.cli.AddTodo(planID, title, jobID, note, patch)
	if err != nil {
		return todoView{}, err
	}
	return clientTodoToView(t), nil
}

func (b *clientBackend) UpdateTodo(todoID, status string, note *string, appendNote string, patch jobstore.TodoPatch) (todoView, error) {
	// ONE PATCH carries the lifecycle fields and the dispatch patch — the server applies
	// them as one update, so a failure never leaves a half-applied change, and a write
	// that makes the item dispatchable also runs the planner there.
	t, err := b.cli.PatchTodo(todoID, client.TodoUpdate{
		Status: status, Note: note, AppendNote: appendNote, TodoPatch: patch,
	})
	if err != nil {
		return todoView{}, err
	}
	return clientTodoToView(t), nil
}

// RunPlan starts a plan's dependency chain through the central server
// (POST /v1/plans/{id}/run, PLAN-03) — the MCP twin of `plan run`.
func (b *clientBackend) RunPlan(planID string) (planView, error) {
	p, err := b.cli.RunPlan(planID)
	if err != nil {
		return planView{}, err
	}
	return clientPlanToView(p), nil
}

// PausePlan holds a plan's chain advance through the central server
// (POST /v1/plans/{id}/pause, PLAN-03), optionally with a watch period — the MCP twin of
// `plan pause --until/--reason`. An empty reason and no deadline send the plain pause.
func (b *clientBackend) PausePlan(planID, reason string, until int64) (planView, error) {
	if reason == "" && until <= 0 {
		p, err := b.cli.PausePlan(planID)
		if err != nil {
			return planView{}, err
		}
		return clientPlanToView(p), nil
	}
	p, err := b.cli.WatchPlan(planID, reason, until)
	if err != nil {
		return planView{}, err
	}
	return clientPlanToView(p), nil
}

func (b *clientBackend) DispatchTodo(todoID string) (todoDispatchView, error) {
	d, err := b.cli.DispatchTodo(todoID)
	if err != nil {
		return todoDispatchView{}, err
	}
	out := todoDispatchView{Todo: clientTodoToView(d.Todo), Dispatched: d.Dispatched}
	if d.Job != nil {
		v := toJobView(*d.Job)
		out.Job = &v
	}
	out.Reason = d.Reason
	return out, nil
}

// CreateWakeup registers a JOB-09 wakeup through the central server
// (POST /v1/jobs/{id}/wakeups) — the MCP twin of `job wakeup create`.
func (b *clientBackend) CreateWakeup(jobID string, spec job.WakeupSpec) (wakeupView, error) {
	w, err := b.cli.CreateWakeup(jobID, spec)
	if err != nil {
		return wakeupView{}, err
	}
	return wakeupView(w), nil
}

// ListWakeups reads a job's wakeups through the central server.
func (b *clientBackend) ListWakeups(jobID string) ([]wakeupView, error) {
	ws, err := b.cli.ListWakeups(jobID)
	if err != nil {
		return nil, err
	}
	out := make([]wakeupView, 0, len(ws))
	for _, w := range ws {
		out = append(out, wakeupView(w))
	}
	return out, nil
}

// SetWakeupEnabled flips a wakeup's switch through the central server.
func (b *clientBackend) SetWakeupEnabled(wakeupID string, enabled bool) (wakeupView, error) {
	w, err := b.cli.SetWakeupEnabled(wakeupID, enabled)
	if err != nil {
		return wakeupView{}, err
	}
	return wakeupView(w), nil
}

func clientPlanToView(p client.Plan) planView {
	pv := planView{
		PlanID:              p.PlanID,
		Title:               p.Title,
		Description:         p.Description,
		Status:              p.Status,
		Owner:               p.Owner,
		Progress:            p.Progress,
		Project:             p.Project,
		SupervisorSessionID: p.SupervisorSessionID,
		Notify:              p.Notify,
		CompleteOn:          p.CompleteOn,
		Paused:              p.Paused,
		PausedReason:        p.PausedReason,
		PausedUntil:         p.PausedUntil,
		BlockedTodo:         p.BlockedTodo,
		CreatedAt:           p.CreatedAt,
		UpdatedAt:           p.UpdatedAt,
		Tags:                p.Tags,
		Jobs:                make([]jobView, 0, len(p.Jobs)),
		Flow:                p.Flow,
	}
	if p.Counts != nil {
		pv.Counts = *p.Counts
	}
	for _, j := range p.Jobs {
		pv.Jobs = append(pv.Jobs, toJobView(j))
	}
	pv.Todos = make([]todoView, 0, len(p.Todos))
	for _, t := range p.Todos {
		pv.Todos = append(pv.Todos, clientTodoToView(t))
	}
	return pv
}

func clientTodoToView(t client.Todo) todoView {
	return todoView{
		TodoID: t.TodoID, PlanID: t.PlanID, JobID: t.JobID, Title: t.Title,
		Done: t.Done, Status: t.Status, StartedAt: t.StartedAt, DoneAt: t.DoneAt,
		Note: t.Note, Sort: t.Sort, CreatedAt: t.CreatedAt, UpdatedAt: t.UpdatedAt,
		Assignee: t.Assignee, Project: t.Project, Template: t.Template,
		Vars: t.Vars, Verify: t.Verify, Review: t.Review, Runner: t.Runner,
		Cwd: t.Cwd, TimeoutSec: t.TimeoutSec, DispatchError: t.DispatchError,
		After: t.After, Auto: t.Auto, Cmd: t.Cmd, Model: t.Model, Budget: t.Budget,
		Acceptance: t.Acceptance, CheckPrompt: t.CheckPrompt, CheckPromptSource: t.CheckPromptSource, Scope: t.Scope, PrimeKeywords: t.PrimeKeywords,
		ContinueFrom: t.ContinueFrom, ContinuedBy: t.ContinuedBy, ContinueNote: t.ContinueNote,
	}
}

// --- decision channel (client 转发中央 serve) --------------------------------

func (b *clientBackend) AskDecision(planID, title, question string, options []string, timeoutSec int64, key string) (jobstore.PlanDecision, error) {
	d, err := b.cli.AskDecisionKeyed(planID, title, question, options, timeoutSec, key, os.Getenv(envJobID))
	if err != nil {
		return jobstore.PlanDecision{}, err
	}
	return clientDecisionToStore(d), nil
}

// GetDecision forwards the poll; the central serve's read path applies lazy
// expiry. A 404 (unknown id) surfaces as an error via the client's errorFor —
// for the ask_human polling loop that is a hard anomaly, not a "keep waiting".
func (b *clientBackend) GetDecision(id string) (jobstore.PlanDecision, bool, error) {
	d, err := b.cli.GetDecision(id)
	if err != nil {
		return jobstore.PlanDecision{}, false, err
	}
	return clientDecisionToStore(d), true, nil
}

// clientDecisionToStore maps the client wire view onto the store domain type
// the handler polls. Options are re-marshalled into OptionsJSON for parity with
// the local backend (the ask_human handler itself only reads state/answer).
func clientDecisionToStore(d client.Decision) jobstore.PlanDecision {
	var optionsJSON string
	if len(d.Options) > 0 {
		if raw, err := json.Marshal(d.Options); err == nil {
			optionsJSON = string(raw)
		}
	}
	return jobstore.PlanDecision{
		ID: d.ID, PlanID: d.PlanID, Title: d.Title, Question: d.Question,
		OptionsJSON: optionsJSON, Answer: d.Answer, State: d.State,
		TimeoutSec: d.TimeoutSec, AskedAt: d.AskedAt,
		AnsweredAt: d.AnsweredAt, AnsweredBy: d.AnsweredBy,
		AskKey: d.AskKey, RepeatCount: d.RepeatCount,
	}
}

// Comment forwards a comment to the central serve (MCP-05 阶段 A). The author is the
// SERVER's decision, taken from the credential this client authenticated with — a
// client cannot declare itself a human, and since SEC-01 it need not (and cannot)
// declare itself a job either.
func (b *clientBackend) Comment(scope, id, body, _ string) (commentView, error) {
	cm, err := b.cli.PostComment(scope, id, body)
	if err != nil {
		return commentView{}, err
	}
	return clientCommentView(cm), nil
}

func (b *clientBackend) ListComments(scope, id string) ([]commentView, error) {
	rows, err := b.cli.ListComments(scope, id)
	if err != nil {
		return nil, err
	}
	out := make([]commentView, 0, len(rows))
	for _, cm := range rows {
		out = append(out, clientCommentView(cm))
	}
	return out, nil
}

func (b *clientBackend) ListScopedMemories(scope, scopeKey, keyword string, tags []string) ([]jobstore.ScopedMemory, error) {
	rows, err := b.cli.ListScopedMemories(client.ScopedMemoryListOpts{Scope: scope, ScopeKey: scopeKey, Keyword: keyword, Tags: tags})
	if err != nil {
		return nil, err
	}
	out := make([]jobstore.ScopedMemory, 0, len(rows))
	for _, row := range rows {
		out = append(out, jobstore.ScopedMemory{Scope: row.Scope, ScopeKey: row.ScopeKey, Key: row.Key, Content: row.Content, Tags: row.Tags, UpdatedAt: row.UpdatedAt, UpdatedBy: row.UpdatedBy, Deleted: row.Deleted, MemoryMeta: row.MemoryMeta})
	}
	return out, nil
}
func (b *clientBackend) GetScopedMemory(scope, scopeKey, key string) (jobstore.ScopedMemory, error) {
	row, err := b.cli.GetScopedMemory(scope, scopeKey, key)
	return jobstore.ScopedMemory{Scope: row.Scope, ScopeKey: row.ScopeKey, Key: row.Key, Content: row.Content, Tags: row.Tags, UpdatedAt: row.UpdatedAt, UpdatedBy: row.UpdatedBy, Deleted: row.Deleted, MemoryMeta: row.MemoryMeta}, err
}
func (b *clientBackend) PutScopedMemory(scope, scopeKey, key, content string, tags []string, title string) (jobstore.ScopedMemory, error) {
	row, err := b.cli.PutScopedMemory(scope, scopeKey, key, content, tags, title)
	return jobstore.ScopedMemory{Scope: row.Scope, ScopeKey: row.ScopeKey, Key: row.Key, Content: row.Content, Tags: row.Tags, UpdatedAt: row.UpdatedAt, UpdatedBy: row.UpdatedBy, Deleted: row.Deleted, MemoryMeta: row.MemoryMeta}, err
}
func (b *clientBackend) FlagScopedMemory(scope, scopeKey, key, reason, jobID string) (jobstore.ScopedMemory, error) {
	row, err := b.cli.FlagScopedMemory(scope, scopeKey, key, reason, jobID)
	return jobstore.ScopedMemory{Scope: row.Scope, ScopeKey: row.ScopeKey, Key: row.Key, Content: row.Content, Tags: row.Tags, UpdatedAt: row.UpdatedAt, UpdatedBy: row.UpdatedBy, Deleted: row.Deleted, MemoryMeta: row.MemoryMeta}, err
}
func (b *clientBackend) DeleteScopedMemory(scope, scopeKey, key string) error {
	return b.cli.DeleteScopedMemory(scope, scopeKey, key)
}

// clientCommentView projects the client package's wire type onto the tool view.
func clientCommentView(cm client.Comment) commentView {
	v := commentView{
		ID: cm.ID, Scope: cm.Scope, ScopeID: cm.ScopeID,
		Author: cm.Author, AuthorKind: cm.AuthorKind, Body: cm.Body,
		Mentions:       cm.Mentions,
		CreatedAt:      cm.CreatedAt,
		TriggeredJobID: cm.TriggeredJobID,
	}
	if v.Mentions == nil {
		v.Mentions = []string{}
	}
	for _, d := range cm.Dispatched {
		v.Dispatched = append(v.Dispatched, commentDispatchView{Mention: d.Mention, Kind: d.Kind, JobID: d.JobID})
	}
	return v
}

func (b *clientBackend) ListWorkItems(o jobstore.WorkListOpts) ([]work.ItemView, work.Summary, error) {
	l, err := b.cli.ListWorkItems(client.WorkListOpts{Statuses: o.Statuses, Project: o.Project, Workspace: o.Workspace,
		Session: o.SessionID, Query: o.Query, Unsorted: o.Unsorted, Closed: o.IncludeClosed, Due: o.Due, Limit: o.Limit})
	return l.Items, l.Summary, err
}

func (b *clientBackend) GetWorkItem(id string) (work.DetailView, error) { return b.cli.GetWorkItem(id) }

func (b *clientBackend) UpdateWorkItem(id string, p jobstore.WorkItemPatch, rev int64) (work.DetailView, error) {
	f := map[string]any{}
	set := func(k string, v any, ok bool) {
		if ok {
			f[k] = v
		}
	}
	if rev > 0 {
		f["rev"] = rev
	}
	if p.Title != nil {
		set("title", *p.Title, true)
	}
	if p.Goal != nil {
		set("goal", *p.Goal, true)
	}
	if p.BlockerKind != nil {
		set("blocker_kind", *p.BlockerKind, true)
	}
	if p.BlockerText != nil {
		set("blocker_text", *p.BlockerText, true)
	}
	if p.NextStep != nil {
		set("next_step", *p.NextStep, true)
	}
	if p.Summary != nil {
		set("summary", *p.Summary, true)
	}
	if p.ProjectKey != nil {
		set("project_key", *p.ProjectKey, true)
	}
	if p.Workspace != nil {
		set("workspace", *p.Workspace, true)
	}
	if p.Priority != nil {
		set("priority", *p.Priority, true)
	}
	if p.ParkUntil != nil {
		set("park_until", *p.ParkUntil, true)
	}
	if p.ParkNote != nil {
		set("park_note", *p.ParkNote, true)
	}
	if p.RemindAt != nil {
		set("remind_at", *p.RemindAt, true)
	}
	if p.Unsorted != nil {
		set("unsorted", *p.Unsorted, true)
	}
	if p.Status != nil {
		// Only the steward's tool carries a status (the server refuses a final one for it).
		set("status", *p.Status, true)
	}
	if len(f) == 0 || (len(f) == 1 && rev > 0) {
		return b.cli.GetWorkItem(id)
	}
	return b.cli.PatchWorkItem(id, f)
}

func (b *clientBackend) AddWorkNote(id, text, level string) error {
	return b.cli.AddWorkNote(id, text, level)
}

func (b *clientBackend) ReportWork(id string, in work.ReportInput, sessionID string) (work.DetailView, error) {
	return b.cli.ReportWork(id, map[string]any{"goal": in.Goal, "status": in.Status, "blocker": in.Blocker,
		"next": in.Next, "summary": in.Summary, "session_id": sessionID, "request_id": in.RequestID})
}

func (b *clientBackend) ListWorkRequests(id string, activeOnly bool, limit int) ([]jobstore.WorkRequest, error) {
	return b.cli.ListWorkRequests(id, activeOnly, limit)
}

func (b *clientBackend) RequestWorkReport(id, sessionID, kind string) ([]work.RequestOutcome, error) {
	_, rs, err := b.cli.RequestWorkReport(id, sessionID, kind)
	if err != nil {
		return nil, err
	}
	out := make([]work.RequestOutcome, 0, len(rs))
	for _, r := range rs {
		out = append(out, work.RequestOutcome{SessionID: r.SessionID, RequestID: r.RequestID, Kind: r.Kind, State: r.State,
			Sent: r.Sent, Channel: r.Channel, Reason: r.Reason})
	}
	return out, nil
}

func (b *clientBackend) SummarizeWork(id string) (jobstore.WorkRequest, error) {
	return b.cli.SummarizeWork(id)
}

func (b *clientBackend) CaptureWork(in work.CaptureInput) (work.DetailView, error) {
	return b.cli.CaptureWork(in.Text, in.Kind, in.Project, in.Workspace)
}

func (b *clientBackend) ListSessionViews(o jobstore.ListSessionsOpts) ([]sessionToolView, error) {
	rows, err := b.cli.ListSessions(client.SessionListOpts{Project: o.Project, State: o.State, Agent: o.Agent,
		Cwd: o.Cwd, IncludeEnded: o.IncludeEnded, Limit: o.Limit})
	if err != nil {
		return nil, err
	}
	out := make([]sessionToolView, 0, len(rows))
	for _, a := range rows {
		out = append(out, sessionToolFromClient(a))
	}
	return out, nil
}

func (b *clientBackend) GetSessionView(id string) (sessionToolView, error) {
	d, err := b.cli.GetSession(id, 1, "")
	if err != nil {
		return sessionToolView{}, err
	}
	return sessionToolFromClient(d.Session), nil
}

func (b *clientBackend) SessionTail(id string, bytes int64) (work.SessionTailResult, error) {
	return b.cli.SessionTail(id, bytes)
}

func (b *clientBackend) WaitSession(sid string, until []string, timeout time.Duration) (client.SessionWaitResult, error) {
	return b.cli.WaitSession(sid, until, timeout)
}

func (b *clientBackend) SessionScreen(sid string, n int) (client.SessionScreen, error) {
	return b.cli.SessionScreen(sid, n)
}

func (b *clientBackend) ListJobViews(project, status string, limit int) ([]job.JobResult, error) {
	return b.cli.ListJobs(job.ListOpts{Project: project, Status: status, Limit: limit})
}

func (b *clientBackend) SuggestWorkMerge(targetID, sourceID, reason string) (jobstore.WorkMergeSuggestion, bool, error) {
	return b.cli.MergeSuggest(targetID, sourceID, reason)
}

func notesOutputOf(r client.StewardNotesResp) stewardNotesOutput {
	return stewardNotesOutput{Version: r.Notes.Version, Body: r.Notes.Body, By: r.Notes.By, At: r.Notes.At,
		Bytes: len(r.Notes.Body), NeedSlim: r.Info.NeedSlim}
}

func (b *clientBackend) StewardNotesGet(version int) (stewardNotesOutput, error) {
	r, err := b.cli.StewardNotes(version)
	if err != nil {
		return stewardNotesOutput{}, err
	}
	return notesOutputOf(r), nil
}

func (b *clientBackend) StewardNotesHistory() (stewardNotesOutput, error) {
	h, err := b.cli.StewardNotesHistory()
	if err != nil {
		return stewardNotesOutput{}, err
	}
	out := stewardNotesOutput{}
	for i, n := range h {
		if i == 0 {
			out.Version, out.Bytes = n.Version, len(n.Body)
		}
		out.History = append(out.History, stewardNoteVersion{Version: n.Version, By: n.By, At: n.At, Bytes: len(n.Body)})
	}
	return out, nil
}

func (b *clientBackend) StewardNotesSet(body string, version int) (stewardNotesOutput, error) {
	r, err := b.cli.PutStewardNotes(body, version)
	if err != nil {
		var conf *client.ErrStewardNotesConflict
		if errors.As(err, &conf) {
			return stewardNotesOutput{}, fmt.Errorf("the notes changed since you read version %d (now version %d): call get, merge your change into it, then set again with version=%d",
				version, conf.Current.Version, conf.Current.Version)
		}
		return stewardNotesOutput{}, err
	}
	return notesOutputOf(r), nil
}

func (b *clientBackend) StewardReviewSummary(text string) error {
	return b.cli.StewardReviewSummary(text)
}

func (b *clientBackend) SetSessionTopic(sid string, p client.SessionTopicPatch) (client.AgentSession, error) {
	if strings.TrimSpace(sid) == "" {
		var err error
		if sid, err = client.ResolveCurrentSessionID(os.Getenv); err != nil {
			return client.AgentSession{}, err
		}
	}
	return b.cli.PatchSession(sid, p)
}

func (b *clientBackend) FindSessions(o client.SessionFindOpts) ([]client.SessionFound, error) {
	return b.cli.FindSessions(o)
}

func (b *clientBackend) SessionAsk(sid, text, workID string) (work.AskResult, error) {
	return b.cli.SessionAsk(sid, text, workID)
}

func (b *clientBackend) SetSessionMailPaused(sid string, paused bool) (client.AgentSession, error) {
	return b.cli.SetSessionMailPaused(sid, paused)
}
func (b *clientBackend) RespondMail(id int64, done bool) (client.Mail, error) {
	return b.cli.RespondMail(id, done)
}

func (b *clientBackend) SendMail(to []string, body string, urgent bool) (client.MailSent, error) {
	return b.cli.SendMailTo(to, body, urgent)
}

func (b *clientBackend) TeamSend(in client.TeamSendRequest) (client.MailSent, error) {
	return b.cli.SendTeamLetter(in)
}

func (b *clientBackend) TeamEval(in client.TeamEvalRecord) (client.TeamEval, error) {
	return b.cli.RecordTeamEval(in)
}

func (b *clientBackend) ListMail(o client.MailListOpts) ([]client.Mail, error) {
	return b.cli.ListMail(o)
}

func (b *clientBackend) ReadMail(id int64) (client.Mail, error) { return b.cli.ReadMail(id) }

func (b *clientBackend) ReplyMail(id int64, body string, urgent bool) (client.MailSent, error) {
	return b.cli.ReplyMail(id, body, urgent)
}

func (b *clientBackend) CancelMail(id int64) (client.Mail, error) { return b.cli.CancelMail(id) }

func (b *clientBackend) IssueList(o client.IssueListOpts) (client.IssueListResp, error) {
	return b.cli.IssueList(o)
}

func (b *clientBackend) IssueGet(id, trackerID string) (client.IssueGetResp, error) {
	return b.cli.IssueGet(id, trackerID)
}

func (b *clientBackend) CreateJobPreview(jobID string, port, ttlSec int) (client.JobPreview, error) {
	return b.cli.CreateJobPreview(jobID, port, ttlSec)
}

func (b *clientBackend) ListJobPreviews(jobID string) ([]client.JobPreview, error) {
	return b.cli.ListJobPreviews(jobID)
}

func (b *clientBackend) CloseJobPreview(jobID, previewID string) (client.JobPreview, error) {
	return b.cli.CloseJobPreview(jobID, previewID)
}

func (b *clientBackend) RenewJobPreview(jobID, previewID string, ttlSec int) (client.JobPreview, error) {
	return b.cli.RenewJobPreview(jobID, previewID, ttlSec)
}
