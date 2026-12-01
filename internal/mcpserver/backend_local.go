package mcpserver

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/inhere/gofer/internal/agent"
	"github.com/inhere/gofer/internal/client"
	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/job"
	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/project"
	"github.com/inhere/gofer/internal/store"
	"github.com/inhere/gofer/internal/template"
	"github.com/inhere/gofer/internal/tracker"
	"github.com/inhere/gofer/internal/trigger"
	"github.com/inhere/gofer/internal/work"
)

// localBackend is the in-process Backend: it operates directly on the shared
// registries + job.Service (the original standalone path). Every method holds
// the exact backend calls that used to live inside the gofer_* handler closures
// (E28 P2, G023 zero behavior change) — input validation and view projection
// stay in the handlers; only the backend access moved here.
type localBackend struct {
	jobs     *job.Service
	projects *project.Registry
	agents   *agent.Registry
	// work is the work-item service over the same store (no notifier: reminders and
	// the digest belong to serve; this process only reads and writes items).
	workOnce sync.Once
	work     *work.Service
}

func (b *localBackend) workSvc() *work.Service {
	b.workOnce.Do(func() { b.work = work.New(b.jobs.Meta()) })
	return b.work
}

// newLocalBackend wires a localBackend over the same registries/job service the
// HTTP control plane uses.
func newLocalBackend(jobs *job.Service, projects *project.Registry, agents *agent.Registry) *localBackend {
	return &localBackend{jobs: jobs, projects: projects, agents: agents}
}

// Language reports the language of the text this backend renders: the server config it
// was built from (the MCP server and the control plane share one config snapshot), as
// server.language with the project's own language applying to a project's text.
func (b *localBackend) Language() i18n.Lang { return b.jobs.Config().Language() }

func (b *localBackend) ListProjects() ([]projectEntry, error) {
	keys := b.projects.List() // already sorted
	out := make([]projectEntry, 0, len(keys))
	for _, key := range keys {
		p, err := b.projects.Get(key)
		if err != nil {
			continue
		}
		out = append(out, projectEntry{
			Key:               key,
			HostPath:          p.HostPath,
			ContainerPath:     p.ContainerPath,
			DefaultAgent:      p.DefaultAgent,
			AllowedAgents:     p.AllowedAgents,
			AllowedRunners:    p.AllowedRunners,
			AllowExec:         p.AllowExec,
			MaxConcurrentJobs: p.MaxConcurrentJobs,
		})
	}
	return out, nil
}

// ListAgents reports every agent with its availability.
//
// Availability is READ FROM THE CACHE (agent.Registry.Availability): the detect pass
// ran once when the config was resolved (core.Build / core.ReloadWith). This tool is
// called repeatedly by driver agents, and it used to spawn one `--version` child
// process PER AGENT PER CALL — the worst amplifier of the two availability readers.
func (b *localBackend) ListAgents() ([]agentEntry, error) {
	list := b.agents.List()
	avail := b.agents.Availability()
	keys := make([]string, 0, len(list))
	for k := range list {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	out := make([]agentEntry, 0, len(keys))
	for _, k := range keys {
		ac := list[k]
		det := avail[k]
		// detail: version when available, else the captured probe error.
		detail := det.Version
		if !det.Available {
			detail = det.Error
		}
		out = append(out, agentEntry{
			Name:      k,
			Type:      ac.Type,
			Available: det.Available,
			Detail:    detail,
		})
	}
	return out, nil
}

func (b *localBackend) ListRefs(kind, id string) ([]client.Ref, error) {
	rows, err := b.jobs.Meta().ListRefs(kind, id)
	if err != nil {
		return nil, err
	}
	out := make([]client.Ref, 0, len(rows))
	for _, row := range rows {
		out = append(out, client.Ref{SourceKind: row.SrcKind, SourceID: row.SrcID, Kind: row.DstKind, ID: row.DstID, Field: row.Field, CreatedAt: row.CreatedAt})
	}
	return out, nil
}
func (b *localBackend) ListTriggers() ([]trigger.View, error) { return nil, errNeedsServer }

func (b *localBackend) GetTrigger(string) (trigger.View, error) {
	return trigger.View{}, errNeedsServer
}

func (b *localBackend) TriggerDeliveries(string, int) ([]trigger.DeliveryView, error) {
	return nil, errNeedsServer
}

func (b *localBackend) RunJob(req job.JobRequest) (job.JobResult, error) {
	if req.SourceSessionID != "" {
		return job.JobResult{}, fmt.Errorf("source_session_id requires an authenticated HTTP backend; local MCP has no authenticated caller context")
	}
	return b.jobs.Submit(req)
}

// ListTemplates reads the project's templates through the same job.Service the
// submit path resolves them with, so `list` and `submit -t` can never disagree.
func (b *localBackend) ListTemplates(project string) ([]template.Info, error) {
	return b.jobs.ListTemplates(project)
}

func (b *localBackend) GetJob(id string) (job.JobResult, error) {
	res, ok := b.jobs.Get(id)
	if !ok {
		return job.JobResult{}, fmt.Errorf("unknown job %q", id)
	}
	return res, nil
}

func (b *localBackend) SetJobTitle(id, title string) (job.JobResult, error) {
	callerJobID := os.Getenv(envJobID)
	if callerJobID != "" && callerJobID != id {
		return job.JobResult{}, fmt.Errorf("job credential may only change its own job")
	}
	return b.jobs.SetTitle(id, title, callerJobID)
}

func (b *localBackend) SubmitJobResult(id string, in job.SelfResultInput) (job.JobResult, error) {
	callerJobID := os.Getenv(envJobID)
	if callerJobID != "" && callerJobID != id {
		return job.JobResult{}, fmt.Errorf("job credential may only report its own job's result")
	}
	return b.jobs.SubmitSelfResult(id, in, callerJobID)
}

func (b *localBackend) TailLog(id, stream string, maxBytes int64) (string, error) {
	data, err := b.jobs.TailLog(id, store.Stream(stream), maxBytes)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

func (b *localBackend) CancelJob(id string) (job.JobResult, error) {
	if err := b.jobs.Cancel(id); err != nil {
		// The only Cancel error is an unknown job id (terminal jobs are no-ops).
		return job.JobResult{}, err
	}
	res, _ := b.jobs.Get(id)
	return res, nil
}

func (b *localBackend) sessionTarget(id string) (job.JobResult, error) {
	target, ok := b.jobs.Get(id)
	if !ok {
		return job.JobResult{}, fmt.Errorf("unknown job %q", id)
	}
	if caller := strings.TrimSpace(os.Getenv(envJobID)); caller != "" && target.CallerID != caller {
		return job.JobResult{}, fmt.Errorf("job caller may only operate its own dispatched session job")
	}
	return target, nil
}

func (b *localBackend) SayJob(id, message string) (job.JobResult, error) {
	if _, err := b.sessionTarget(id); err != nil {
		return job.JobResult{}, err
	}
	if err := b.jobs.SaySession(id, message); err != nil {
		return job.JobResult{}, err
	}
	result, _ := b.jobs.Get(id)
	return result, nil
}

func (b *localBackend) EndJob(id string) (job.JobResult, error) {
	if _, err := b.sessionTarget(id); err != nil {
		return job.JobResult{}, err
	}
	if err := b.jobs.EndSession(id); err != nil {
		return job.JobResult{}, err
	}
	result, _ := b.jobs.Get(id)
	return result, nil
}

func (b *localBackend) QueueFollowUp(id, prompt string, reviewEach bool) (job.FollowUp, error) {
	if _, err := b.sessionTarget(id); err != nil {
		return job.FollowUp{}, err
	}
	return b.jobs.QueueFollowUp(id, prompt, os.Getenv(envJobID), reviewEach)
}

func (b *localBackend) ListFollowUps(id string) ([]job.FollowUp, error) {
	if _, err := b.sessionTarget(id); err != nil {
		return nil, err
	}
	return b.jobs.ListFollowUps(id)
}

func (b *localBackend) DropFollowUp(id string, followUpID int64) error {
	if _, err := b.sessionTarget(id); err != nil {
		return err
	}
	return b.jobs.DropFollowUp(id, followUpID)
}

// RejectJob records the MCP caller's refusal of a needs_review job. by is this
// session's registered driver agent id ("" when unregistered — the job layer records
// that as anonymous), so the audit trail names the agent that refused the delivery.
func (b *localBackend) RejectJob(id, note string, resume bool) (job.ReviewOutcome, error) {
	// MCP-05 阶段 B: a LEADER job never reviews a delivery. The leader's MCP does not
	// register this tool at all (see registerLeaderTools); this is the same rule one
	// layer down, so the local path and the forwarded one behave identically.
	if b.jobs.IsLeaderJob(strings.TrimSpace(os.Getenv(envJobID))) {
		return job.ReviewOutcome{}, errors.New(text(b, "mcp.error.leader_no_reject"))
	}
	return b.jobs.RejectJob(id, "", note, resume)
}

func (b *localBackend) GetInteractions(id string) ([]job.Interaction, error) {
	return b.jobs.GetInteractions(id)
}

func (b *localBackend) CreateInteraction(id string, in job.InteractionInput, timeoutSec int) (job.Interaction, error) {
	if timeoutSec > 0 {
		in.ExpiresAt = time.Now().Add(time.Duration(timeoutSec) * time.Second).Unix()
	}
	return b.jobs.CreateInteraction(id, in)
}

func (b *localBackend) AnswerInteraction(id, iid, answer string) (job.Interaction, error) {
	return b.jobs.AnswerInteractionByHuman(id, iid, answer, "")
}

func (b *localBackend) PuntInteraction(id, iid string) error {
	return b.jobs.MarkInteractionNeedsHuman(id, iid)
}

func (b *localBackend) ListPendingInteractions() ([]job.Interaction, error) {
	return b.jobs.ListPendingInteractions()
}

func (b *localBackend) GetArtifacts(id string) ([]artifactView, error) {
	// Manifest resolution (persisted ArtifactsJSON preferred, else a live scan)
	// is the shared job.Service.GetArtifactManifest — the same data-plane the HTTP
	// list endpoint uses. ok=false is an unknown job. Items is always non-nil.
	m, ok := b.jobs.GetArtifactManifest(id)
	if !ok {
		return nil, fmt.Errorf("unknown job %q", id)
	}
	out := make([]artifactView, 0, len(m.Items))
	for _, it := range m.Items {
		out = append(out, artifactView{Name: it.Name, Size: it.Size, Mtime: it.Mtime})
	}
	return out, nil
}

func (b *localBackend) GetResult(id string) (string, error) {
	res, ok := b.jobs.Get(id)
	if !ok {
		return "", fmt.Errorf("unknown job %q", id)
	}
	return res.ResultJSON, nil
}

// --- plan grouping (local 直驱 jobstore via Meta) ---------------------------

func newPlanID() string {
	return "plan-" + time.Now().Format(job.JobIDLayout) + "-" + job.RandomSuffix()
}

func newTodoID() string {
	return "todo-" + time.Now().Format(job.JobIDLayout) + "-" + job.RandomSuffix()
}

func (b *localBackend) CreatePlan(title, description string, tags ...[]string) (planView, error) {
	return b.CreatePlanWithSupervisorSession(title, description, "", tags...)
}

// CreatePlanForCurrentSession: the in-process backend has no authenticated caller,
// so it can never bind a supervisor session — it creates the plan unbound.
func (b *localBackend) CreatePlanForCurrentSession(title, description string, tags []string) (planView, error) {
	return b.CreatePlanWithSupervisorSession(title, description, "", tags)
}

func (b *localBackend) CreatePlanWithSupervisorSession(title, description, supervisorSessionID string, tags ...[]string) (planView, error) {
	if supervisorSessionID != "" {
		return planView{}, fmt.Errorf("supervisor_session_id requires an authenticated HTTP backend; local MCP has no authenticated caller context")
	}
	now := time.Now().Unix()
	p := jobstore.Plan{
		PlanID:      newPlanID(),
		Title:       title,
		Description: description,
		Tags: func() []string {
			if len(tags) == 0 {
				return nil
			}
			return jobstore.NormalizePlanTags(tags[0])
		}(),
		Status:    jobstore.PlanOpen,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := b.jobs.Meta().InsertPlan(p); err != nil {
		return planView{}, err
	}
	return planHeaderView(p), nil
}

func (b *localBackend) SetPlanSupervisorSessionID(planID, supervisorSessionID string) (planView, error) {
	return planView{}, fmt.Errorf("supervisor_session_id requires an authenticated HTTP backend; local MCP has no authenticated caller context")
}

func (b *localBackend) SetPlanCompleteOn(planID, completeOn string) (planView, error) {
	if err := b.jobs.Meta().SetPlanCompleteOn(planID, completeOn); err != nil {
		return planView{}, err
	}
	p, ok, err := b.jobs.Meta().GetPlan(planID)
	if err != nil {
		return planView{}, err
	}
	if !ok {
		return planView{}, fmt.Errorf("unknown plan %q", planID)
	}
	return planHeaderView(p), nil
}

func (b *localBackend) SetPlanNotify(planID, notify string) (planView, error) {
	if err := b.jobs.Meta().SetPlanNotify(planID, notify); err != nil {
		return planView{}, err
	}
	p, ok, err := b.jobs.Meta().GetPlan(planID)
	if err != nil {
		return planView{}, err
	}
	if !ok {
		return planView{}, fmt.Errorf("unknown plan %q", planID)
	}
	return planHeaderView(p), nil
}

func (b *localBackend) UpdatePlanTags(planID string, tags *[]string, untag []string) (planView, error) {
	p, ok, err := b.jobs.Meta().UpdatePlanTags(planID, tags, untag)
	if err != nil {
		return planView{}, err
	}
	if !ok {
		return planView{}, fmt.Errorf("unknown plan %q", planID)
	}
	return planHeaderView(p), nil
}

func (b *localBackend) ListPlans(tags []string, q string) ([]planView, error) {
	plans, err := b.jobs.Meta().ListPlans(jobstore.PlanFilter{Tags: tags, Q: q, Limit: jobstore.PlanListMaxLimit})
	if err != nil {
		return nil, err
	}
	out := make([]planView, 0, len(plans))
	for _, p := range plans {
		out = append(out, planHeaderView(p))
	}
	return out, nil
}

func (b *localBackend) AttachJob(planID, jobID string) (planView, error) {
	st := b.jobs.Meta()
	p, ok, err := st.GetPlan(planID)
	if err != nil {
		return planView{}, err
	}
	if !ok {
		return planView{}, fmt.Errorf("unknown plan %q", planID)
	}
	attached, err := st.AttachJobToPlan(jobID, planID)
	if err != nil {
		return planView{}, err
	}
	if !attached {
		return planView{}, fmt.Errorf("unknown job %q", jobID)
	}
	_ = st.TouchPlan(planID)
	p, _, _ = st.GetPlan(planID)
	return planHeaderView(p), nil
}

func (b *localBackend) GetPlan(planID string) (planView, error) {
	st := b.jobs.Meta()
	p, ok, err := st.GetPlan(planID)
	if err != nil {
		return planView{}, err
	}
	if !ok {
		return planView{}, fmt.Errorf("unknown plan %q", planID)
	}
	jobs, err := b.jobs.ListJobs(job.ListOpts{Plan: planID, Limit: 1000})
	if err != nil {
		return planView{}, err
	}
	raw, err := st.PlanJobStatusCounts(planID)
	if err != nil {
		return planView{}, err
	}
	pv := planHeaderView(p)
	pv.Counts = jobstore.RollupPlanCounts(raw)
	pv.Jobs = make([]jobView, 0, len(jobs))
	for _, j := range jobs {
		pv.Jobs = append(pv.Jobs, toJobView(j))
	}
	todos, err := st.ListTodosByPlan(planID)
	if err != nil {
		return planView{}, err
	}
	pv.Todos = make([]todoView, 0, len(todos))
	for _, t := range todos {
		pv.Todos = append(pv.Todos, toTodoView(t))
	}
	return pv, nil
}

func (b *localBackend) GetPlanHandoff(planID string, version int) (jobstore.PlanHandoff, error) {
	h, ok, err := b.jobs.Meta().GetPlanHandoff(planID, version)
	if err != nil {
		return jobstore.PlanHandoff{}, err
	}
	if !ok {
		return jobstore.PlanHandoff{}, fmt.Errorf("no handoff for plan %q", planID)
	}
	return h, nil
}

func (b *localBackend) SetPlanHandoff(planID, body string, expectedVersion int) (jobstore.PlanHandoff, error) {
	if _, ok, err := b.jobs.Meta().GetPlan(planID); err != nil {
		return jobstore.PlanHandoff{}, err
	} else if !ok {
		return jobstore.PlanHandoff{}, fmt.Errorf("unknown plan %q", planID)
	}
	h, err := b.jobs.Meta().SetPlanHandoff(planID, body, "mcp", expectedVersion)
	if err == nil {
		b.jobs.RecordScopedEvent(job.PlanEventScope(planID), job.EventPlanHandoffUpdated, "", map[string]any{"plan_id": planID, "version": h.Version, "by": h.By})
	}
	return h, err
}

func (b *localBackend) AddTodo(planID, title, jobID, note string, patch jobstore.TodoPatch) (todoView, error) {
	if strings.TrimSpace(title) == "" {
		return todoView{}, fmt.Errorf("title required")
	}
	st := b.jobs.Meta()
	if _, ok, err := st.GetPlan(planID); err != nil {
		return todoView{}, err
	} else if !ok {
		return todoView{}, fmt.Errorf("unknown plan %q", planID)
	}
	now := time.Now()
	t := jobstore.PlanTodo{
		TodoID: newTodoID(),
		PlanID: planID,
		JobID:  strings.TrimSpace(jobID),
		Title:  title,
		Status: jobstore.TodoPending,
		Note:   note,
		// PLAN-03: a new item joins the chain by default (the patch may still say
		// auto=false).
		Auto:      true,
		CreatedAt: now.Unix(),
		UpdatedAt: now.Unix(),
	}
	b.canonicalTodoRunner(&patch)
	t.ApplyTodoPatch(patch)
	if err := st.InsertTodo(t); err != nil {
		if jobstore.IsTodoContinueError(err) {
			return todoView{}, fmt.Errorf("invalid continue_from: %w", err)
		}
		return todoView{}, err
	}
	_ = st.TouchPlan(planID)
	// Answer with the stored row: the store adds the implied `after` of continue_from.
	if stored, ok, err := st.GetTodo(t.TodoID); err == nil && ok {
		t = stored
	}
	return toTodoView(t), nil
}

func (b *localBackend) UpdateTodo(todoID, status string, note *string, appendNote string, patch jobstore.TodoPatch) (todoView, error) {
	st := b.jobs.Meta()
	if status != "" && !jobstore.ValidTodoStatus(status) {
		return todoView{}, fmt.Errorf("invalid status %q (want pending|ready|doing|done|skipped)", status)
	}
	if note != nil && appendNote != "" {
		return todoView{}, fmt.Errorf("note and append_note are mutually exclusive")
	}
	if status == "" && note == nil && appendNote == "" && patch.Empty() {
		return todoView{}, fmt.Errorf("provide status, note or a dispatch field")
	}
	b.canonicalTodoRunner(&patch)
	if !patch.Empty() {
		ok, err := st.UpdateTodoPatch(todoID, patch)
		if err != nil {
			if jobstore.IsTodoContinueError(err) {
				return todoView{}, fmt.Errorf("invalid continue_from: %w", err)
			}
			return todoView{}, err
		}
		if !ok {
			return todoView{}, fmt.Errorf("unknown todo %q", todoID)
		}
	}
	switch {
	case note != nil:
		if ok, err := st.UpdateTodoStatus(todoID, status, note); err != nil {
			return todoView{}, err
		} else if !ok {
			return todoView{}, fmt.Errorf("unknown todo %q", todoID)
		}
	case appendNote != "":
		// SUP-01 C: the status (if any) and the appended line are one update — the
		// append itself is a single conditional statement, then the status moves.
		ok, err := st.AppendTodoNote(todoID, appendNote)
		if err != nil {
			return todoView{}, err
		}
		if !ok {
			return todoView{}, fmt.Errorf("unknown todo %q", todoID)
		}
		if status != "" {
			if ok, err := st.UpdateTodoStatus(todoID, status, nil); err != nil {
				return todoView{}, err
			} else if !ok {
				return todoView{}, fmt.Errorf("unknown todo %q", todoID)
			}
		}
	case status != "":
		if ok, err := st.UpdateTodoStatus(todoID, status, nil); err != nil {
			return todoView{}, err
		} else if !ok {
			return todoView{}, fmt.Errorf("unknown todo %q", todoID)
		}
	}
	// PLAN-02 P2: the same dispatch trigger the HTTP/CLI paths run — a write that made
	// the item ready or named its assignee is a request to run it. Best-effort: the
	// caller's update IS stored, and a refused dispatch is reported on the item.
	if status == jobstore.TodoReady || patch.Assignee != nil {
		if _, err := b.jobs.MaybeDispatchTodo(todoID, ""); err != nil {
			slog.Warn("todo dispatch", "todo_id", todoID, "err", err)
		}
	}
	// PLAN-03: a status write releases a plan block and advances its chain, exactly as
	// it does over HTTP (the MCP local backend writes the store directly).
	if status != "" {
		b.jobs.PlanTodoChanged(todoID, status, "")
	}
	t, _, err := st.GetTodo(todoID)
	if err != nil {
		return todoView{}, err
	}
	return toTodoView(t), nil
}

// RunPlan starts a plan's dependency chain over the in-process service (PLAN-03): the
// MCP twin of `plan run` / POST /v1/plans/{id}/run.
func (b *localBackend) RunPlan(planID string) (planView, error) {
	p, err := b.jobs.RunPlan(planID, "")
	if err != nil {
		return planView{}, err
	}
	return planHeaderView(p), nil
}

// PausePlan holds a plan's chain advance over the in-process service, optionally with a
// watch period: the MCP twin of `plan pause --until/--reason` / POST /v1/plans/{id}/pause.
// An empty reason sends nil, so a plain pause (or a re-pause) keeps what the plan carries.
func (b *localBackend) PausePlan(planID, reason string, until int64) (planView, error) {
	var note *string
	if reason != "" {
		note = &reason
	}
	p, err := b.jobs.WatchPlan(planID, note, until)
	if err != nil {
		return planView{}, err
	}
	return planHeaderView(p), nil
}

// DispatchTodo is the explicit dispatch over the in-process service (PLAN-02 P2): the
// MCP twin of `plan dispatch` / POST /v1/todos/{id}/dispatch.
func (b *localBackend) DispatchTodo(todoID string) (todoDispatchView, error) {
	d, err := b.jobs.DispatchTodo(todoID, "")
	if err != nil {
		return todoDispatchView{}, err
	}
	out := todoDispatchView{Todo: toTodoView(d.Todo), Dispatched: d.Job != nil}
	if d.Job != nil {
		v := toJobView(*d.Job)
		out.Job = &v
	} else {
		out.Reason = d.Reason
	}
	return out, nil
}

// CreateWakeup registers a JOB-09 wakeup over the in-process service: the MCP twin
// of POST /v1/jobs/{id}/wakeups. The caller is empty (a standalone MCP has no
// authenticated caller) and the allow-everything gate is passed: `gofer mcp --standalone`
// is a TRUSTED LOCAL entry (design「非目标」/ T1.7) that operates the database in-process
// with no authz decision, so the un-attributed local operator may wake any job.
func (b *localBackend) CreateWakeup(jobID string, spec job.WakeupSpec) (wakeupView, error) {
	spec.JobID = jobID
	w, err := b.jobs.CreateWakeup(spec, "", job.AllowAllWakeups)
	if err != nil {
		return wakeupView{}, err
	}
	return toWakeupView(w), nil
}

// ListWakeups reads a job's wakeups over the in-process service.
func (b *localBackend) ListWakeups(jobID string) ([]wakeupView, error) {
	rows, err := b.jobs.ListWakeups(jobID)
	if err != nil {
		return nil, err
	}
	out := make([]wakeupView, 0, len(rows))
	for _, w := range rows {
		out = append(out, toWakeupView(w))
	}
	return out, nil
}

// SetWakeupEnabled flips a wakeup's switch over the in-process service.
func (b *localBackend) SetWakeupEnabled(wakeupID string, enabled bool) (wakeupView, error) {
	w, err := b.jobs.SetWakeupEnabled(wakeupID, "", enabled, job.AllowAllWakeups)
	if err != nil {
		return wakeupView{}, err
	}
	return toWakeupView(w), nil
}

// --- decision channel (local 直驱 jobstore via Meta) -------------------------
// AskDecision raises an OPEN decision in-process. The store insert owns id
// generation / timeout clamp / options normalisation (single收口, plan HIGH-2) —
// standalone MCP never touches httpapi, so nothing is re-done here.
func (b *localBackend) AskDecision(planID, title, question string, options []string, timeoutSec int64) (jobstore.PlanDecision, error) {
	var optionsJSON string
	if len(options) > 0 {
		raw, err := json.Marshal(options)
		if err != nil {
			return jobstore.PlanDecision{}, fmt.Errorf("encode options: %w", err)
		}
		optionsJSON = string(raw)
	}
	d := jobstore.PlanDecision{
		PlanID:      strings.TrimSpace(planID),
		Title:       title,
		Question:    question,
		OptionsJSON: optionsJSON,
		TimeoutSec:  timeoutSec,
	}
	if err := b.jobs.Meta().InsertDecision(&d); err != nil {
		return jobstore.PlanDecision{}, err
	}
	return d, nil
}

func (b *localBackend) GetDecision(id string) (jobstore.PlanDecision, bool, error) {
	return b.jobs.Meta().GetDecision(id)
}

// Comment records a comment in a job/plan/todo thread (MCP-05 阶段 A). The author kind
// is DERIVED, never taken from the caller: an in-job caller is the AGENT of asJob (its
// agent key is the author, and the job service then refuses to dispatch anything), so a
// tool call can only ever lose dispatch rights, never gain them.
func (b *localBackend) Comment(scope, id, body, asJob string) (commentView, error) {
	if asJob == "" {
		return commentView{}, fmt.Errorf("as_job is required: a comment must say which job's agent wrote it")
	}
	res, ok := b.jobs.Get(asJob)
	if !ok {
		return commentView{}, fmt.Errorf("unknown job %q", asJob)
	}
	if res.Agent == "" {
		return commentView{}, fmt.Errorf("job %q has no agent to speak as", asJob)
	}
	cm, dispatched, err := b.jobs.CommentAsJob(scope, id, asJob, body)
	if err != nil {
		return commentView{}, err
	}
	return toCommentView(cm, dispatched), nil
}

func (b *localBackend) ListComments(scope, id string) ([]commentView, error) {
	rows, err := b.jobs.ListComments(scope, id)
	if err != nil {
		return nil, err
	}
	out := make([]commentView, 0, len(rows))
	for _, cm := range rows {
		out = append(out, toCommentView(cm, nil))
	}
	return out, nil
}

func (b *localBackend) ListScopedMemories(scope, scopeKey, keyword string, tags []string) ([]jobstore.ScopedMemory, error) {
	return b.jobs.Meta().ListScopedMemories(scope, scopeKey, keyword, tags)
}
func (b *localBackend) GetScopedMemory(scope, scopeKey, key string) (jobstore.ScopedMemory, error) {
	return b.jobs.Meta().GetScopedMemory(scope, scopeKey, key)
}
func (b *localBackend) PutScopedMemory(scope, scopeKey, key, content string, tags []string, title string) (jobstore.ScopedMemory, error) {
	var patch jobstore.ScopedMemoryMetaPatch
	if title != "" {
		patch.Title = &title
	}
	return b.jobs.Meta().PutScopedMemoryPatch(scope, scopeKey, key, content, tags, patch, "mcp")
}
func (b *localBackend) FlagScopedMemory(scope, scopeKey, key, reason, jobID string) (jobstore.ScopedMemory, error) {
	flag, err := tracker.NewMemoryFlag(reason, "mcp", jobID, time.Now())
	if err != nil {
		return jobstore.ScopedMemory{}, err
	}
	return b.jobs.Meta().FlagScopedMemory(scope, scopeKey, key, &flag)
}
func (b *localBackend) DeleteScopedMemory(scope, scopeKey, key string) error {
	return b.jobs.Meta().DeleteScopedMemory(scope, scopeKey, key, "mcp")
}

// canonicalTodoRunner mirrors the HTTP handler: a todo's runner is stored under
// its canonical spelling (G043).
func (b *localBackend) canonicalTodoRunner(p *jobstore.TodoPatch) {
	if p.Runner == nil {
		return
	}
	v := config.NormalizeRunnerName(*p.Runner)
	p.Runner = &v
}

func (b *localBackend) ListWorkItems(o jobstore.WorkListOpts) ([]work.ItemView, work.Summary, error) {
	items, err := b.workSvc().List(o)
	if err != nil {
		return nil, work.Summary{}, err
	}
	sum, err := b.workSvc().Summarize()
	return items, sum, err
}

func (b *localBackend) GetWorkItem(id string) (work.DetailView, error) {
	return b.workSvc().Detail(id, 200)
}

func (b *localBackend) UpdateWorkItem(id string, p jobstore.WorkItemPatch, rev int64) (work.DetailView, error) {
	if _, err := b.workSvc().Update(id, p, rev, "mcp"); err != nil {
		return work.DetailView{}, err
	}
	return b.workSvc().Detail(id, 200)
}

func (b *localBackend) AddWorkNote(id, text, level string) error {
	_, err := b.jobs.Meta().AppendWorkJournalLevel(id, jobstore.WorkJournalNote, text, "mcp", level)
	return err
}

func (b *localBackend) ReportWork(id string, in work.ReportInput, sessionID string) (work.DetailView, error) {
	if s := strings.TrimSpace(sessionID); s != "" {
		in.By = work.SessionBy(s, "")
	}
	if _, err := b.workSvc().Report(id, in); err != nil {
		return work.DetailView{}, err
	}
	return b.workSvc().Detail(id, 200)
}

// errNeedsServer is what the local backend answers for the actions that need the
// serve process's session relay / summarizer.
var errNeedsServer = errors.New("this action needs a running gofer server (run the MCP server against it with --server / client mode)")

func (b *localBackend) ListWorkRequests(id string, activeOnly bool, limit int) ([]jobstore.WorkRequest, error) {
	return b.workSvc().ListRequests(id, activeOnly, limit)
}

func (b *localBackend) RequestWorkReport(string, string, string) ([]work.RequestOutcome, error) {
	return nil, errNeedsServer
}

func (b *localBackend) SummarizeWork(string) (jobstore.WorkRequest, error) {
	return jobstore.WorkRequest{}, errNeedsServer
}

// CaptureWork works on the local store (no server needed): the source session is the one
// the environment names, the author is "mcp".
func (b *localBackend) CaptureWork(in work.CaptureInput) (work.DetailView, error) {
	in.By = "mcp"
	if in.SourceSession == "" {
		in.SourceSession, _ = client.SessionIDFromEnv(os.Getenv)
	}
	w, err := b.workSvc().Capture(in)
	if err != nil {
		return work.DetailView{}, err
	}
	return b.workSvc().Detail(w.ID, 200)
}

func (b *localBackend) ListSessionViews(o jobstore.ListSessionsOpts) ([]sessionToolView, error) {
	rows, err := b.jobs.Meta().ListAgentSessions(o)
	if err != nil {
		return nil, err
	}
	out := make([]sessionToolView, 0, len(rows))
	for _, a := range rows {
		out = append(out, sessionToolFromStore(a))
	}
	return out, nil
}

func (b *localBackend) GetSessionView(id string) (sessionToolView, error) {
	id = strings.TrimSpace(id)
	a, ok, err := b.jobs.Meta().GetAgentSession(id)
	if err != nil {
		return sessionToolView{}, err
	}
	if !ok {
		rows, lerr := b.jobs.Meta().ListAgentSessions(jobstore.ListSessionsOpts{IncludeEnded: true, Limit: 500})
		if lerr != nil {
			return sessionToolView{}, lerr
		}
		var hits []jobstore.AgentSession
		for _, r := range rows {
			if strings.HasPrefix(r.SessionID, id) {
				hits = append(hits, r)
			}
		}
		if len(hits) != 1 {
			return sessionToolView{}, fmt.Errorf("session %q not found (or the prefix is ambiguous)", id)
		}
		a = hits[0]
	}
	return sessionToolFromStore(a), nil
}

func (b *localBackend) SessionTail(string, int64) (work.SessionTailResult, error) {
	return work.SessionTailResult{}, errNeedsServer
}

func (b *localBackend) WaitSession(string, []string, time.Duration) (client.SessionWaitResult, error) {
	return client.SessionWaitResult{}, errNeedsServer
}

func (b *localBackend) SessionScreen(string, int) (client.SessionScreen, error) {
	return client.SessionScreen{}, errNeedsServer
}

func (b *localBackend) ListJobViews(string, string, int) ([]job.JobResult, error) {
	return nil, errNeedsServer
}

func (b *localBackend) SuggestWorkMerge(string, string, string) (jobstore.WorkMergeSuggestion, bool, error) {
	return jobstore.WorkMergeSuggestion{}, false, errNeedsServer
}

func (b *localBackend) StewardNotesGet(int) (stewardNotesOutput, error) {
	return stewardNotesOutput{}, errNeedsServer
}

func (b *localBackend) StewardNotesHistory() (stewardNotesOutput, error) {
	return stewardNotesOutput{}, errNeedsServer
}

func (b *localBackend) StewardNotesSet(string, int) (stewardNotesOutput, error) {
	return stewardNotesOutput{}, errNeedsServer
}

func (b *localBackend) StewardReviewSummary(string) error { return errNeedsServer }

func (b *localBackend) SessionAsk(string, string, string) (work.AskResult, error) {
	return work.AskResult{}, errNeedsServer
}

func (b *localBackend) SetSessionTopic(string, client.SessionTopicPatch) (client.AgentSession, error) {
	return client.AgentSession{}, errNeedsServer
}

func (b *localBackend) FindSessions(client.SessionFindOpts) ([]client.SessionFound, error) {
	return nil, errNeedsServer
}

func (b *localBackend) SetSessionMailPaused(string, bool) (client.AgentSession, error) {
	return client.AgentSession{}, errNeedsServer
}
func (b *localBackend) RespondMail(int64, bool) (client.Mail, error) {
	return client.Mail{}, errNeedsServer
}

func (b *localBackend) SendMail([]string, string, bool) (client.MailSent, error) {
	return client.MailSent{}, errNeedsServer
}

func (b *localBackend) TeamSend(client.TeamSendRequest) (client.MailSent, error) {
	return client.MailSent{}, errNeedsServer
}

func (b *localBackend) TeamEval(client.TeamEvalRecord) (client.TeamEval, error) {
	return client.TeamEval{}, errNeedsServer
}

func (b *localBackend) ListMail(client.MailListOpts) ([]client.Mail, error) {
	return nil, errNeedsServer
}

func (b *localBackend) ReadMail(int64) (client.Mail, error) { return client.Mail{}, errNeedsServer }

func (b *localBackend) ReplyMail(int64, string, bool) (client.MailSent, error) {
	return client.MailSent{}, errNeedsServer
}

func (b *localBackend) CancelMail(int64) (client.Mail, error) { return client.Mail{}, errNeedsServer }

func (b *localBackend) IssueList(client.IssueListOpts) (client.IssueListResp, error) {
	return client.IssueListResp{}, errNeedsServer
}

func (b *localBackend) IssueGet(string, string) (client.IssueGetResp, error) {
	return client.IssueGetResp{}, errNeedsServer
}

func (b *localBackend) CreateJobPreview(string, int, int) (client.JobPreview, error) {
	return client.JobPreview{}, errNeedsServer
}

func (b *localBackend) ListJobPreviews(string) ([]client.JobPreview, error) {
	return nil, errNeedsServer
}

func (b *localBackend) CloseJobPreview(string, string) (client.JobPreview, error) {
	return client.JobPreview{}, errNeedsServer
}

func (b *localBackend) RenewJobPreview(string, string, int) (client.JobPreview, error) {
	return client.JobPreview{}, errNeedsServer
}
