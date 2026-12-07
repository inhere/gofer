package commands

import (
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gookit/gcli/v3"

	"github.com/inhere/gofer/internal/client"
	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/job"
	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/tracker"
)

func validPlanID(id string) bool {
	if len(id) < jobstore.PlanIDMinLength {
		return false
	}
	for _, r := range id {
		if (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == ':' || r == '-' {
			continue
		}
		return false
	}
	return true
}

var planCreateOpts = struct {
	planID              string
	title               string
	desc                string
	project             string
	supervisorSessionID string
	// noSupervisor opts out of binding the agent session the command runs in.
	noSupervisor bool
	// leader opts the plan into leader rounds at creation (LEAD-02); the global
	// top-level leader block is only the master switch + parameters.
	leader bool
	// notify opts the plan into end-notifications at creation (gofer-3db4): every job
	// the plan dispatches tells the plan's supervisor session that it ended.
	notify bool
	// completeOn is when the plan's todos count as done: job (default) | merge.
	completeOn string
	tags       string
	// issue / work name the flow the plan belongs to; noStageHint silences the "no flow yet" hint.
	issue       string
	work        string
	noStageHint bool
}{}

var planSetOpts = struct {
	leader                 string
	notify                 string
	completeOn             string
	tags                   string
	untag                  string
	supervisorSessionID    string
	clearSupervisorSession bool
}{}

var planListOpts = struct {
	status  string
	project string
	q       string
	tags    gcli.Strings
	limit   int
	all     bool
}{}

var planAddTodoOpts = struct {
	job  string
	note string
	// acceptanceFromIssue names a tracker issue of the CURRENT repository whose
	// acceptance_criteria become the item's acceptance (gofer-3nxa.4).
	acceptanceFromIssue string
	todoDispatchFlags
}{}

var planSetTodoOpts = struct {
	undone     bool
	status     string
	note       optionalString
	appendNote string
	todoDispatchFlags
}{}

// planRejectTodoOpts is `plan reject-todo` (design 2026-12-04-handoff-reliability §R1).
// --assign / --model apply to every --replace item; without --replace the sent-back item
// is copied once, and the copy inherits its own dispatch fields.
var planRejectTodoOpts = struct {
	note    string
	replace gcli.Strings
	assign  string
	model   string
}{}

func flattenPlanTags(values gcli.Strings) []string {
	var out []string
	for _, value := range values {
		out = append(out, splitCSV(value)...)
	}
	return out
}

// todoDispatchFlags are the PLAN-02 P2 dispatch flags, shared by `plan add-todo` and
// `plan set-todo` so the two commands describe an item the same way (and so a caller can
// move from "describe" to "run" with one command). An empty value means the flag was not
// given: patch() leaves that field alone.
type todoDispatchFlags struct {
	assign   string
	project  string
	template string
	vars     gcli.Strings // repeatable: --var k=v
	verify   string
	review   bool
	runner   string
	cwd      string
	timeout  int
	// PLAN-03 chain flags: the items this one waits for (or `prev`), the auto-advance
	// switch (--auto / --no-auto) and an exec item's argv.
	after  string
	auto   bool
	noAuto bool
	cmd    string
	// continueFrom is the todo whose agent session this item continues (`prev` = the
	// plan's previous item, add-todo only); noContinue clears it on set-todo.
	continueFrom string
	noContinue   bool
	// model is the model the item's job runs with (N1 §B).
	model string
	// budget is the spend ceiling of the item's job (N2 §B).
	budget budgetFlags
	// acceptance is the item's acceptance criteria (gofer-3nxa.4); `--acceptance ""`
	// clears them on set-todo.
	acceptance optionalString
	// checkPrompt is the item's delivery-check requirement (a requirement for the
	// server-side checker, not a shell command); `--check-prompt ""` clears it on set-todo.
	checkPrompt optionalString
	// scope is the item's declared change scope (gofer-3nxa.3): repeatable and/or
	// comma-separated globs; `--scope ""` clears it on set-todo.
	scope    gcli.Strings
	readDirs gcli.Strings
	// primeKeywords are the task keywords of the item's job (gofer-11tz): repeatable
	// and/or comma-separated; `--prime-keywords ""` clears them on set-todo.
	primeKeywords gcli.Strings
}

func (f *todoDispatchFlags) bind(c *gcli.Command) {
	c.StrOpt(&f.assign, "assign", "", "", "agent key that runs this item; a ready item with an assignee is dispatched at once")
	c.StrOpt(&f.project, "project", "", "", "project this item runs in (default: the plan's project)")
	c.StrOpt(&f.template, "template", "", "", "task-book template to render this item's prompt from (default: the plan/todo prompt)")
	c.VarOpt(&f.vars, "var", "", "template variable k=v (repeatable; requires --template)")
	c.StrOpt(&f.verify, "verify", "", "", "command run after the agent finishes (shell-words, no shell); a non-zero exit fails the job")
	c.BoolOpt(&f.review, "review", "", false, "require human review: on a normal completion the run parks in needs_review until someone accepts or rejects it")
	c.StrOpt(&f.runner, "runner", "", "", "runner key for the job (default: the server's built-in local runner)")
	c.StrOpt(&f.cwd, "cwd", "", "", "working dir within the project (default: the project root)")
	c.IntOpt(&f.timeout, "timeout", "", 0, "job timeout in seconds (0 = the server default)")
	c.StrOpt(&f.after, "after", "", "", "comma-separated todo ids this item waits for; `prev` = the plan's previous item (the last one by sort)")
	c.StrOpt(&f.continueFrom, "continue", "", "", "continue the agent session of this todo id instead of starting a new one; `prev` = the plan's previous item (add-todo only); implies --after on it")
	c.BoolOpt(&f.noContinue, "no-continue", "", false, "set-todo: stop continuing a predecessor's session (clears continue_from)")
	c.BoolOpt(&f.auto, "auto", "", false, "let the chain start this item once its dependencies are done (default)")
	c.BoolOpt(&f.noAuto, "no-auto", "", false, "park this item — only a human (or `plan run`) starts it")
	c.StrOpt(&f.model, "model", "", "", "model the item's job runs with (cli-agent model_args / acp-agent protocol pick; default = the agent's own)")
	f.budget.bind(c, "Execution")
	c.StrOpt(&f.cmd, "cmd", "", "", "argv an exec item runs, e.g. --cmd 'go test ./...' (required when --assign exec)")
	c.VarOpt(&f.scope, "scope", "", "declared change scope: path globs relative to the repo root, comma-separated and/or repeatable (e.g. 'internal/job/**,web/src/x.vue'); changed files outside it are marked in review. --scope \"\" clears it")
	c.VarOpt(&f.readDirs, "read-dir", "", "extra read-only directory for this todo (project-relative or absolute; repeatable)")
	c.VarOpt(&f.acceptance, "acceptance", "", "acceptance criteria (markdown list); appended to the job's prompt and shown in review. --acceptance \"\" clears them")
	c.VarOpt(&f.checkPrompt, "check-prompt", "", cliText("cli.plan.flag.check_prompt"))
	c.VarOpt(&f.primeKeywords, "prime-keywords", "", "subsystems / languages / modules this item's job is about, comma-separated and/or repeatable: the dispatched job's tracker-prime injects the matching memories in full and first. --prime-keywords \"\" clears them")
}

// patch builds the update/create patch from the flags that were given. --var without
// --template is refused: it would be a value nobody renders.
func (f *todoDispatchFlags) patch() (jobstore.TodoPatch, error) {
	var p jobstore.TodoPatch
	if f.assign != "" {
		p.Assignee = &f.assign
	}
	if f.project != "" {
		p.ProjectKey = &f.project
	}
	if f.template != "" {
		p.Template = &f.template
	}
	if len(f.vars) > 0 {
		if f.template == "" {
			return jobstore.TodoPatch{}, fmt.Errorf("--var requires --template")
		}
		vars, err := parseVarFlags(f.vars)
		if err != nil {
			return jobstore.TodoPatch{}, err
		}
		p.Vars = vars
	}
	if strings.TrimSpace(f.verify) != "" {
		words, err := splitShellWords(f.verify)
		if err != nil {
			return jobstore.TodoPatch{}, err
		}
		if len(words) == 0 {
			return jobstore.TodoPatch{}, fmt.Errorf("--verify is empty")
		}
		p.Verify = words
	}
	if f.review {
		p.Review = &f.review
	}
	if f.runner != "" {
		p.Runner = &f.runner
	}
	if f.cwd != "" {
		p.Cwd = &f.cwd
	}
	if f.timeout > 0 {
		p.TimeoutSec = &f.timeout
	}
	if f.auto && f.noAuto {
		return jobstore.TodoPatch{}, fmt.Errorf("--auto and --no-auto are mutually exclusive")
	}
	if f.auto {
		v := true
		p.Auto = &v
	}
	if f.noAuto {
		v := false
		p.Auto = &v
	}
	if m := strings.TrimSpace(f.model); m != "" {
		if err := job.CheckModel(m); err != nil {
			return jobstore.TodoPatch{}, fmt.Errorf("--model: %w", err)
		}
		p.Model = &m
	}
	budget, err := f.budget.build()
	if err != nil {
		return jobstore.TodoPatch{}, err
	}
	p.Budget = budget
	if strings.TrimSpace(f.cmd) != "" {
		words, err := splitShellWords(f.cmd)
		if err != nil {
			return jobstore.TodoPatch{}, err
		}
		if len(words) == 0 {
			return jobstore.TodoPatch{}, fmt.Errorf("--cmd is empty")
		}
		p.Cmd = &words
	}
	if f.acceptance.set {
		v := strings.TrimSpace(f.acceptance.val)
		p.Acceptance = &v
	}
	if f.checkPrompt.set {
		v := strings.TrimSpace(f.checkPrompt.val)
		src := ""
		if v != "" {
			src = job.CheckPromptSourceExplicit
		}
		p.CheckPrompt, p.CheckPromptSource = &v, &src
	}
	if len(f.readDirs) > 0 {
		dirs := flattenPlanTags(f.readDirs)
		p.ReadDirs = &dirs
	}
	if len(f.scope) > 0 {
		globs := flattenPlanTags(f.scope)
		if globs == nil {
			globs = []string{}
		}
		p.Scope = &globs
	}
	if len(f.primeKeywords) > 0 {
		kw := flattenPlanTags(f.primeKeywords)
		if kw == nil {
			kw = []string{}
		}
		p.PrimeKeywords = &kw
	}
	return p, nil
}

// chainPatch resolves the PLAN-03 flags that need the plan's own items — currently
// `--after prev`, which means "the item I added before this one" and is therefore only
// answerable with the plan in hand. planID "" (a `set-todo`, where the item already
// exists) refuses `prev` rather than guessing: the caller names the ids it means.
func (f *todoDispatchFlags) chainPatch(cli *client.Client, planID string) (jobstore.TodoPatch, error) {
	p, _, err := f.chainPatchNote(cli, planID)
	return p, err
}

// chainPatchNote is chainPatch plus a human note: when `--after prev` meets a plan that
// has no items yet, there is nothing to depend on, so it resolves to "no dependency"
// (After stays nil) and the note says so.
func (f *todoDispatchFlags) chainPatchNote(cli *client.Client, planID string) (jobstore.TodoPatch, string, error) {
	p, err := f.patch()
	if err != nil {
		return jobstore.TodoPatch{}, "", err
	}
	if err := f.applyContinue(cli, planID, &p); err != nil {
		return jobstore.TodoPatch{}, "", err
	}
	raw := strings.TrimSpace(f.after)
	if raw == "" {
		return p, "", nil
	}
	if strings.EqualFold(raw, "prev") {
		if planID == "" {
			return jobstore.TodoPatch{}, "", fmt.Errorf("--after prev is only meaningful when ADDING an item; name the todo ids instead")
		}
		plan, err := cli.GetPlan(planID)
		if err != nil {
			return jobstore.TodoPatch{}, "", err
		}
		if len(plan.Todos) == 0 {
			return p, fmt.Sprintf("--after prev: plan %s has no items yet, added without a dependency", planID), nil
		}
		last := plan.Todos[len(plan.Todos)-1]
		p.After = &[]string{last.TodoID}
		return p, "", nil
	}
	ids := splitCSV(raw)
	if len(ids) == 0 {
		return jobstore.TodoPatch{}, "", fmt.Errorf("--after is empty")
	}
	p.After = &ids
	return p, "", nil
}

// applyContinue resolves --continue / --no-continue into p.ContinueFrom. `prev` is
// answered client-side from the plan's last item (add-todo only, like `--after prev`);
// an empty plan is an error because there is no session to continue.
func (f *todoDispatchFlags) applyContinue(cli *client.Client, planID string, p *jobstore.TodoPatch) error {
	raw := strings.TrimSpace(f.continueFrom)
	if raw != "" && f.noContinue {
		return fmt.Errorf("--continue and --no-continue are mutually exclusive")
	}
	if f.noContinue {
		if planID != "" {
			return fmt.Errorf("--no-continue only applies to plan set-todo")
		}
		empty := ""
		p.ContinueFrom = &empty
		return nil
	}
	if raw == "" {
		return nil
	}
	if !strings.EqualFold(raw, "prev") {
		p.ContinueFrom = &raw
		return nil
	}
	if planID == "" {
		return fmt.Errorf("--continue prev is only meaningful when ADDING an item; name the todo id instead")
	}
	plan, err := cli.GetPlan(planID)
	if err != nil {
		return err
	}
	if len(plan.Todos) == 0 {
		return fmt.Errorf("--continue prev: plan %s has no items yet, continue needs a previous todo", planID)
	}
	last := plan.Todos[len(plan.Todos)-1].TodoID
	p.ContinueFrom = &last
	return nil
}

var planAskOpts = struct {
	plan     string
	title    string
	question string
	options  gcli.Strings // repeatable: --option
	timeout  string
	key      string
}{}

var planDecisionsOpts = struct {
	state string
	plan  string
}{}

var planAnswerOpts = struct {
	answer string
}{}

var planHandoffOpts struct {
	set     string
	file    string
	history bool
	version int
}

// NewPlanCmd builds the `plan` command group for lightweight job grouping.
func NewPlanCmd() *gcli.Command {
	return &gcli.Command{
		Name: "plan",
		Desc: "Create and inspect job grouping plans",
		Subs: []*gcli.Command{
			{
				Name: "handoff", Desc: "Show or update a plan handoff note",
				Config: func(c *gcli.Command) {
					bindConfigFlag(c)
					bindServerFlags(c)
					c.AddArg("plan-id", "plan id", true)
					c.StrOpt(&planHandoffOpts.set, "set", "", "", "replace with this handoff text")
					c.StrOpt(&planHandoffOpts.file, "file", "f", "", "read handoff text from file")
					c.BoolOpt(&planHandoffOpts.history, "history", "", false, "list handoff history")
					c.IntOpt(&planHandoffOpts.version, "version", "", 0, "read a historical version")
				},
				Func: runPlanHandoff,
			},
			{
				Name: "create",
				Desc: "Create a plan",
				Config: func(c *gcli.Command) {
					bindConfigFlag(c)
					bindServerFlags(c)
					c.StrOpt(&planCreateOpts.planID, "plan-id", "", "", "plan id (optional; server generates when empty)")
					c.StrOpt(&planCreateOpts.title, "title", "", "", "plan title")
					c.StrOpt(&planCreateOpts.desc, "desc", "", "", "plan description")
					c.StrOpt(&planCreateOpts.project, "project", "", "", "project the plan's items run in (an item may still override it)")
					c.StrOpt(&planCreateOpts.supervisorSessionID, "supervisor-session-id", "", "", "bind the authenticated terminal session that supervises plan dispatches (default: the agent session this command runs in, from $GOFER_SESSION_ID / $CLAUDE_CODE_SESSION_ID / $CODEX_THREAD_ID)")
					c.BoolOpt(&planCreateOpts.noSupervisor, "no-supervisor", "", false, cliText("cli.plan.flag.no_supervisor"))
					c.BoolOpt(&planCreateOpts.leader, "leader", "", false, "opt this plan into leader rounds (the global leader switch must also be on)")
					c.BoolOpt(&planCreateOpts.notify, "notify", "", false, "notify the plan's supervisor session when a job this plan dispatches ends (needs a bound supervisor session; each notice starts a messenger process)")
					c.StrOpt(&planCreateOpts.completeOn, "complete-on", "", "", "when the plan's todos count as done: job (default, when the job finishes) | merge (a worktree todo waits until its delivery lands; `worktree merge` then completes it)")
					c.StrOpt(&planCreateOpts.tags, "tags", "", "", "comma-separated plan tags")
					c.StrOpt(&planCreateOpts.issue, "issue", "", "", "tracker issue the plan is for: when it has a flow in progress, the plan is linked to that flow (like `work link --plan`)")
					c.StrOpt(&planCreateOpts.work, "work", "", "", "work item the plan belongs to: the plan is linked to it (like `work link --plan`)")
					c.BoolOpt(&planCreateOpts.noStageHint, "no-stage-hint", "", false, "do not print the hint to start a flow first")
				},
				Func: runPlanCreate,
			},
			{
				Name:    "list",
				Aliases: []string{"ls"},
				Desc:    "List plans",
				Config: func(c *gcli.Command) {
					bindConfigFlag(c)
					bindServerFlags(c)
					c.StrOpt(&planListOpts.status, "status", "", "", "filter by status (open/done/archived/blocked)")
					c.StrOpt(&planListOpts.project, "project", "p", "", "filter by project key (exact)")
					c.StrOpt(&planListOpts.q, "q", "", "", "search: plan id prefix or title substring")
					c.VarOpt(&planListOpts.tags, "tag", "", "filter by plan tag (repeatable; all tags must match)")
					c.IntOpt(&planListOpts.limit, "limit", "", jobstore.PlanListDefaultLimit, "page size (server cap 100)")
					c.BoolOpt(&planListOpts.all, "all", "", false, "list every matching plan (pages through the server cap; overrides --limit)")
				},
				Func: runPlanList,
			},
			newPlanBriefCmd(),
			{
				Name: "show",
				Desc: "Show a plan and its jobs",
				Config: func(c *gcli.Command) {
					bindConfigFlag(c)
					bindServerFlags(c)
					c.AddArg("id", "plan id", true)
				},
				Func: runPlanShow,
			},
			{
				Name: "set",
				Desc: "Set a plan-level field (--leader on|off turns this plan's leader rounds on or off)",
				Config: func(c *gcli.Command) {
					bindConfigFlag(c)
					bindServerFlags(c)
					c.AddArg("plan-id", "plan id", true)
					c.StrOpt(&planSetOpts.leader, "leader", "", "", "leader rounds for this plan: on | off")
					c.StrOpt(&planSetOpts.notify, "notify", "", "", "notify the plan's supervisor session when a job this plan dispatches ends: on | off (needs a bound supervisor session; each notice starts a messenger process)")
					c.StrOpt(&planSetOpts.completeOn, "complete-on", "", "", "when the plan's todos count as done: job (default, when the job finishes) | merge (a worktree todo waits until its delivery lands; `worktree merge` then completes it)")
					c.StrOpt(&planSetOpts.tags, "tags", "", "", "replace the plan's tags with this comma-separated list")
					c.StrOpt(&planSetOpts.untag, "untag", "", "", "remove these comma-separated plan tags")
					c.StrOpt(&planSetOpts.supervisorSessionID, "supervisor-session-id", "", "", "bind a supervisor session (the plan owner, or a caller with can_admin, must own it)")
					c.BoolOpt(&planSetOpts.clearSupervisorSession, "clear-supervisor-session", "", false, "clear the existing supervisor session binding")
				},
				Func: runPlanSet,
			},
			{
				Name: "attach",
				Desc: "Attach an existing job to a plan",
				Config: func(c *gcli.Command) {
					bindConfigFlag(c)
					bindServerFlags(c)
					c.AddArg("plan-id", "plan id", true)
					c.AddArg("job-id", "job id", true)
				},
				Func: runPlanAttach,
			},
			{
				Name: "set-status",
				Desc: "Set a plan status",
				Config: func(c *gcli.Command) {
					bindConfigFlag(c)
					bindServerFlags(c)
					c.AddArg("plan-id", "plan id", true)
					c.AddArg("status", "status (open/done/archived/blocked)", true)
				},
				Func: runPlanSetStatus,
			},
			{
				Name: "archive",
				Desc: "Archive a plan",
				Config: func(c *gcli.Command) {
					bindConfigFlag(c)
					bindServerFlags(c)
					c.AddArg("plan-id", "plan id", true)
				},
				Func: runPlanArchive,
			},
			{
				Name:    "add-todo",
				Aliases: []string{"todo-add"},
				Desc:    "Add a todo to a plan (the item is created pending; --assign describes who runs it once it is ready)",
				Config: func(c *gcli.Command) {
					bindConfigFlag(c)
					bindServerFlags(c)
					c.AddArg("plan-id", "plan id", true)
					c.AddArg("title", "todo title", true)
					c.StrOpt(&planAddTodoOpts.job, "job", "", "", "bind the todo to a job id (optional)")
					c.StrOpt(&planAddTodoOpts.note, "note", "", "", "short remark for the todo (optional); append later with gofer plan set-todo <todo-id> --append-note \"...\"")
					planAddTodoOpts.todoDispatchFlags.bind(c)
					c.StrOpt(&planAddTodoOpts.acceptanceFromIssue, "acceptance-from-issue", "", "", "copy the acceptance_criteria of this issue (the current repo's tracker) into --acceptance")
				},
				Func: runPlanAddTodo,
			},
			{
				Name:    "set-todo",
				Aliases: []string{"todo-done"},
				Desc:    "Update a todo: --status pending|ready|doing|done|skipped and/or --note, and/or its dispatch fields; bare = done, --undone = pending. A ready item with an assignee is dispatched at once",
				Config: func(c *gcli.Command) {
					bindConfigFlag(c)
					bindServerFlags(c)
					c.AddArg("todo-id", "todo id", true)
					c.BoolOpt(&planSetTodoOpts.undone, "undone", "", false, "mark the todo not done (= --status pending)")
					c.StrOpt(&planSetTodoOpts.status, "status", "", "", "lifecycle status: pending|ready|doing|done|skipped (wins over --undone)")
					c.VarOpt(&planSetTodoOpts.note, "note", "", "set the todo note; --note \"\" clears it (kept unchanged when omitted)")
					c.StrOpt(&planSetTodoOpts.appendNote, "append-note", "", "", "append a line to the todo note (mutually exclusive with --note)")
					planSetTodoOpts.todoDispatchFlags.bind(c)
				},
				Func: runPlanSetTodo,
			},
			// gofer-3nxa.5: a plan's gofer-todos block → a todo chain.
			planImportCmd(),
			{
				Name: "comment",
				Desc: "Comment on a plan (or, with --todo, on one of its checklist items). A mention like @omp or @reviewer in a USER's comment dispatches a job for it",
				Config: func(c *gcli.Command) {
					bindConfigFlag(c)
					bindServerFlags(c)
					c.AddArg("plan-id", "plan id", true)
					c.AddArg("text", "comment body; @<agent|role> dispatches a job", true)
					c.StrOpt(&planCommentOpts.todo, "todo", "", "", "comment on this todo's own thread instead of the plan's")
				},
				Func: runPlanComment,
			},
			{
				Name: "comments",
				Desc: "List a plan's comment thread",
				Config: func(c *gcli.Command) {
					bindConfigFlag(c)
					bindServerFlags(c)
					c.AddArg("plan-id", "plan id", true)
				},
				Func: runPlanComments,
			},
			{
				Name: "dispatch",
				Desc: "Dispatch a todo's assigned agent now, whatever its status (the explicit fallback to \"ready + assigned\")",
				Config: func(c *gcli.Command) {
					bindConfigFlag(c)
					bindServerFlags(c)
					c.AddArg("todo-id", "todo id", true)
				},
				Func: runPlanDispatch,
			},
			{
				Name: "reject-todo",
				Desc: "Send a done or doing todo back: it becomes `revision` and the --replace items take its place in the chain (a same-agent touch-up is `job reject --resume` instead)",
				Config: func(c *gcli.Command) {
					bindConfigFlag(c)
					bindServerFlags(c)
					c.AddArg("todo-id", "todo id", true)
					c.StrOpt(&planRejectTodoOpts.note, "note", "", "", "why the item is sent back (required; also written into the replacement's task book)")
					c.VarOpt(&planRejectTodoOpts.replace, "replace", "", "title of a replacement item; repeatable and chained in this order (omit all = one copy of the item)")
					c.StrOpt(&planRejectTodoOpts.assign, "assign", "", "", "agent that runs every replacement (default: the sent-back item's)")
					c.StrOpt(&planRejectTodoOpts.model, "model", "", "", "model every replacement runs with (default: the sent-back item's)")
				},
				Func: runPlanRejectTodo,
			},
			{
				Name: "run",
				Desc: "Start a plan's chain: queue every pending item whose dependencies are done and that has an assignee (roots included), and release a pause/block",
				Config: func(c *gcli.Command) {
					bindConfigFlag(c)
					bindServerFlags(c)
					c.AddArg("plan-id", "plan id", true)
				},
				Func: runPlanRun,
			},
			{
				Name: "pause",
				Desc: "Hold a plan's automatic chain advance (running items are not cancelled)",
				Config: func(c *gcli.Command) {
					bindConfigFlag(c)
					bindServerFlags(c)
					c.StrOpt(&planPauseOpts.until, "until", "", "", cliText("cli.plan.flag.pause_until"))
					c.StrOpt(&planPauseOpts.reason, "reason", "", "", cliText("cli.plan.flag.pause_reason"))
					c.AddArg("plan-id", "plan id", true)
				},
				Func: runPlanPause,
			},
			{
				Name: "resume",
				Desc: "Release a plan's pause and block, then advance the chain",
				Config: func(c *gcli.Command) {
					bindConfigFlag(c)
					bindServerFlags(c)
					c.AddArg("plan-id", "plan id", true)
				},
				Func: runPlanResume,
			},
			// plan driver (design 2026-11-16 §1, R4): `plan drive on|off|status` — a plan's
			// autonomous-advance switches. Distinct from `plan decisions` below (questions an
			// agent asks a human).
			newPlanDriveCmd(),
			{
				Name: "ask",
				Desc: "Raise a decision question for a human (does NOT wait; blocking wait is the MCP gofer_ask_human semantics)",
				Config: func(c *gcli.Command) {
					bindConfigFlag(c)
					bindServerFlags(c)
					c.StrOpt(&planAskOpts.plan, "plan", "", "", "plan id to attach the decision to (optional; empty = global question)")
					c.StrOpt(&planAskOpts.title, "title", "", "", "decision title (required)")
					c.StrOpt(&planAskOpts.question, "question", "", "", "the question for the human (required)")
					c.VarOpt(&planAskOpts.options, "option", "", "answer option (repeatable; omit all for free-text answer)")
					c.StrOpt(&planAskOpts.timeout, "timeout", "", "", "answer timeout, e.g. 30m (default 30m; clamped server-side to [2s,24h])")
					c.StrOpt(&planAskOpts.key, "key", "", "", "question key (optional): asking the same key again for the same todo/job (GOFER_JOB_ID) counts on the first card; 3 times parks the plan")
				},
				Func: runPlanAsk,
			},
			{
				Name: "decisions",
				Desc: "List decisions, optionally filtered by state/plan",
				Config: func(c *gcli.Command) {
					bindConfigFlag(c)
					bindServerFlags(c)
					c.StrOpt(&planDecisionsOpts.state, "state", "", "", "filter by state (OPEN/ANSWERED/EXPIRED)")
					c.StrOpt(&planDecisionsOpts.plan, "plan", "", "", "filter by plan id")
				},
				Func: runPlanDecisions,
			},
			{
				Name: "answer",
				Desc: "Answer an OPEN decision",
				Config: func(c *gcli.Command) {
					bindConfigFlag(c)
					bindServerFlags(c)
					c.AddArg("decision-id", "decision id", true)
					c.StrOpt(&planAnswerOpts.answer, "answer", "", "", "the answer text (required)")
				},
				Func: runPlanAnswer,
			},
		},
	}
}

func runPlanHandoff(c *gcli.Command, _ []string) error {
	id := argValue(c, "plan-id")
	if id == "" {
		return fmt.Errorf("plan handoff requires a <plan-id>")
	}
	cli, err := newClient(config.InputCfgFile, jobConnOpts.server, jobConnOpts.token)
	if err != nil {
		return err
	}
	if planHandoffOpts.set != "" && planHandoffOpts.file != "" {
		return fmt.Errorf("--set and --file are mutually exclusive")
	}
	if planHandoffOpts.set != "" || planHandoffOpts.file != "" {
		body := planHandoffOpts.set
		if planHandoffOpts.file != "" {
			b, readErr := os.ReadFile(planHandoffOpts.file)
			if readErr != nil {
				return readErr
			}
			body = string(b)
		}
		latest, getErr := cli.GetPlanHandoff(id, 0)
		expected := 0
		if getErr == nil {
			expected = latest.Version
		}
		h, setErr := cli.SetPlanHandoff(id, body, expected)
		if setErr != nil {
			return fmt.Errorf("handoff write conflict or failure; re-run gofer plan handoff %s: %w", id, setErr)
		}
		c.Printf("plan %s handoff version=%d by=%s\n", h.PlanID, h.Version, h.By)
		c.Print(h.Body)
		return nil
	}
	if planHandoffOpts.history {
		h, err := cli.ListPlanHandoffHistory(id)
		if err != nil {
			return err
		}
		for _, v := range h {
			c.Printf("version=%d by=%s at=%d\n", v.Version, v.By, v.At)
		}
		return nil
	}
	h, err := cli.GetPlanHandoff(id, planHandoffOpts.version)
	if err != nil {
		return err
	}
	if h.Version == 0 {
		c.Println("no handoff")
	} else {
		c.Printf("version=%d by=%s at=%d\n", h.Version, h.By, h.At)
		c.Print(h.Body)
	}
	return nil
}

func runPlanCreate(c *gcli.Command, _ []string) error {
	if planCreateOpts.planID != "" && !validPlanID(planCreateOpts.planID) {
		return fmt.Errorf("invalid plan id: must be at least 9 characters (short ids are too easy to collide) and contain only A-Z, a-z, 0-9, '.', '_', ':' or '-'")
	}
	cli, err := newClient(config.InputCfgFile, jobConnOpts.server, jobConnOpts.token)
	if err != nil {
		return err
	}
	leader := ""
	if planCreateOpts.leader {
		leader = jobstore.PlanLeaderOn
	}
	if planCreateOpts.supervisorSessionID != "" && planCreateOpts.noSupervisor {
		return fmt.Errorf("--supervisor-session-id and --no-supervisor are mutually exclusive")
	}
	// gofer-3db4: the end-notification switch. It is written by its own request (the
	// create helper predates the field and its signature is used by the MCP backend too),
	// so a failure here says which half landed.
	planNotify := ""
	if planCreateOpts.notify {
		planNotify = jobstore.PlanNotifyOn
	}
	if err := checkCompleteOnFlag(planCreateOpts.completeOn); err != nil {
		return err
	}
	tags := splitCSV(planCreateOpts.tags)
	var p client.Plan
	var bind client.SupervisorAutoBind
	cli = cli.WithPlanFlow(client.PlanFlowOpts{Issue: strings.TrimSpace(planCreateOpts.issue), WorkItemID: strings.TrimSpace(planCreateOpts.work), NoStageHint: planCreateOpts.noStageHint})
	switch {
	case planCreateOpts.supervisorSessionID != "" || planCreateOpts.noSupervisor:
		p, err = cli.CreatePlanWithSupervisorSession(planCreateOpts.planID, planCreateOpts.title, planCreateOpts.desc, planCreateOpts.project, leader, planCreateOpts.supervisorSessionID, tags)
	default:
		p, bind, err = cli.CreatePlanAutoSupervisor(planCreateOpts.planID, planCreateOpts.title, planCreateOpts.desc, planCreateOpts.project, leader, tags, os.Getenv)
	}
	if err != nil {
		return err
	}
	if planNotify != "" {
		p, err = cli.SetPlanNotify(p.PlanID, planNotify)
		if err != nil {
			return fmt.Errorf("plan %s created but enabling notify failed: %w", p.PlanID, err)
		}
	}
	if v := strings.TrimSpace(planCreateOpts.completeOn); v != "" {
		p, err = cli.SetPlanCompleteOn(p.PlanID, v)
		if err != nil {
			return fmt.Errorf("plan %s created but setting complete_on failed: %w", p.PlanID, err)
		}
	}
	c.Printf("plan %s created: status=%s leader=%s\n", p.PlanID, p.Status, p.Leader)
	if p.Notify == jobstore.PlanNotifyOn {
		c.Println(cliText("cli.plan.create.notify_on"))
	}
	switch {
	case planCreateOpts.noSupervisor:
	case planCreateOpts.supervisorSessionID != "":
		c.Println(cliText("cli.plan.create.bound", "session", shortSID(p.SupervisorSessionID)))
	case bind.Bound():
		c.Println(cliText("cli.plan.create.bound_named", "session", shortSID(bind.Session.SessionID), "name", sessionDisplayName(bind.Session)))
		c.Println("  " + cliText("cli.plan.create.bound_hint", "plan", p.PlanID))
	default:
		printPlanBindHint(c, p.PlanID, bind.Reason)
	}
	// gofer-3db4: notify with nobody to tell is the one combination whose promise cannot
	// be kept — say it now, not at every dispatch.
	if p.Notify == jobstore.PlanNotifyOn && p.SupervisorSessionID == "" {
		c.Println(cliText("cli.plan.create.notify_without_supervisor"))
	}
	// Flow hints come from the server (link made / suggested / start a flow first); only
	// without any, F2's session hint: a plan created from a session that has no flow in
	// progress gets one hint.
	if p.Flow != nil && len(p.Flow.Hints) > 0 {
		for _, h := range p.Flow.Hints {
			c.Println("hint: " + h)
		}
		return nil
	}
	if !planCreateOpts.noStageHint {
		stageRemind(c, cli, planCreateOpts.project)
	}
	return nil
}

// planSetChanges renders what `plan set` changed, from the plan the last write
// returned: only the fields the command touched, so a tag edit no longer reads as a
// leader change.
func planSetChanges(p client.Plan, leader, notify, completeOn, tags, supervisor bool) []string {
	var out []string
	if leader {
		out = append(out, "leader -> "+p.Leader)
	}
	if notify {
		out = append(out, "notify -> "+effectivePlanNotifyWord(p.Notify))
	}
	if completeOn {
		out = append(out, "complete_on -> "+effectivePlanCompleteOnWord(p.CompleteOn))
	}
	if tags {
		t := strings.Join(p.Tags, ",")
		if t == "" {
			t = "(none)"
		}
		out = append(out, "tags -> "+t)
	}
	if supervisor {
		sid := "(none)"
		if p.SupervisorSessionID != "" {
			sid = shortSID(p.SupervisorSessionID)
		}
		out = append(out, cliText("cli.plan.set.supervisor_changed")+" "+sid)
	}
	return out
}

// effectivePlanNotifyWord renders the plan's notify switch for the CLI: an older
// server that does not send the field reports an empty string, which reads as `off`
// (the same normalisation the API applies).
func effectivePlanNotifyWord(notify string) string {
	if notify == jobstore.PlanNotifyOn {
		return jobstore.PlanNotifyOn
	}
	return jobstore.PlanNotifyOff
}

// printPlanBindHint is the one line `plan create` prints when it bound no
// supervisor session: why (when an agent session id was found but refused) and
// how to bind one later.
func printPlanBindHint(c *gcli.Command, planID, reason string) {
	if reason != "" {
		reason = reason + "; "
	}
	c.Println(cliText("cli.plan.bind.none", "reason", reason, "plan", planID))
}

// sessionDisplayName names a session for a one-line message: its peer name,
// else its title, else its cwd.
func sessionDisplayName(a client.AgentSession) string {
	if a.PeerName != "" {
		return a.PeerName
	}
	return sessionTitle(a)
}

// runPlanSet applies plan-level fields — the leader switch, tags and the supervisor
// session binding — and prints one line per field it actually changed. The fields a
// plan OWNs (title/description) have no HTTP surface yet, and inventing one here
// would put the CLI ahead of the API.
func runPlanSet(c *gcli.Command, _ []string) error {
	planID := argValue(c, "plan-id")
	if planID == "" {
		return fmt.Errorf("plan set requires a <plan-id> argument")
	}
	leader := strings.TrimSpace(planSetOpts.leader)
	if leader != "" && !jobstore.ValidPlanLeader(leader) {
		return fmt.Errorf("invalid --leader %q: must be on or off", leader)
	}
	// gofer-3db4: the end-notification switch, `on|off` like --leader (an empty value
	// means "leave it alone").
	planNotify := strings.TrimSpace(planSetOpts.notify)
	if planNotify != "" && !jobstore.ValidPlanNotify(planNotify) {
		return fmt.Errorf("invalid --notify %q: must be on or off", planNotify)
	}
	if err := checkCompleteOnFlag(planSetOpts.completeOn); err != nil {
		return err
	}
	completeOn := strings.TrimSpace(planSetOpts.completeOn)
	var tags *[]string
	if strings.TrimSpace(planSetOpts.tags) != "" {
		v := splitCSV(planSetOpts.tags)
		tags = &v
	}
	untag := splitCSV(planSetOpts.untag)
	if planSetOpts.supervisorSessionID != "" && planSetOpts.clearSupervisorSession {
		return fmt.Errorf("--supervisor-session-id and --clear-supervisor-session are mutually exclusive")
	}
	if leader == "" && planNotify == "" && completeOn == "" && tags == nil && len(untag) == 0 && planSetOpts.supervisorSessionID == "" && !planSetOpts.clearSupervisorSession {
		return fmt.Errorf("plan set requires --leader, --notify, --complete-on, --tags, --untag, --supervisor-session-id, or --clear-supervisor-session")
	}
	cli, err := newClient(config.InputCfgFile, jobConnOpts.server, jobConnOpts.token)
	if err != nil {
		return err
	}
	var p client.Plan
	if leader != "" {
		p, err = cli.SetPlanLeader(planID, leader)
	}
	if err == nil && planNotify != "" {
		p, err = cli.SetPlanNotify(planID, planNotify)
	}
	if err == nil && completeOn != "" {
		p, err = cli.SetPlanCompleteOn(planID, completeOn)
	}
	if err == nil && (tags != nil || len(untag) > 0) {
		p, err = cli.UpdatePlanTags(planID, tags, untag)
	}
	if err == nil && (planSetOpts.supervisorSessionID != "" || planSetOpts.clearSupervisorSession) {
		sid := planSetOpts.supervisorSessionID
		if planSetOpts.clearSupervisorSession {
			sid = ""
		}
		p, err = cli.SetPlanSupervisorSessionID(planID, &sid)
	}
	if err != nil {
		return err
	}
	for _, line := range planSetChanges(p, leader != "", planNotify != "", completeOn != "", tags != nil || len(untag) > 0, planSetOpts.supervisorSessionID != "" || planSetOpts.clearSupervisorSession) {
		c.Printf("plan %s %s\n", p.PlanID, line)
	}
	for _, w := range p.Warnings {
		c.Printf("warning: %s\n", w)
	}
	return nil
}

func runPlanList(c *gcli.Command, _ []string) error {
	cli, err := newClient(config.InputCfgFile, jobConnOpts.server, jobConnOpts.token)
	if err != nil {
		return err
	}
	opts := client.PlanListOpts{
		Status:  planListOpts.status,
		Project: planListOpts.project,
		Q:       planListOpts.q,
		Limit:   planListOpts.limit,
		Tags:    flattenPlanTags(planListOpts.tags),
	}
	if planListOpts.all {
		return runPlanListAll(c, cli, opts)
	}
	page, err := cli.ListPlans(opts)
	if err != nil {
		return err
	}
	if len(page.Plans) == 0 {
		c.Println("no plans matched the given filter")
		return nil
	}
	printPlanTable(c, page.Plans)
	total := page.Total
	if total < page.Offset+len(page.Plans) { // an older server sends no total
		total = page.Offset + len(page.Plans)
	}
	printPlanPageFooter(c, total, page.Offset, len(page.Plans))
	return nil
}

// runPlanListAll walks every page of the filter: the server caps one response at
// PlanListMaxLimit rows, so "--all" means "keep asking until the total is in hand", not
// "ask for a huge page" (which the server would clamp anyway).
func runPlanListAll(c *gcli.Command, cli *client.Client, opts client.PlanListOpts) error {
	opts.Limit = jobstore.PlanListMaxLimit
	opts.Offset = 0
	var all []client.Plan
	total := 0
	for {
		page, err := cli.ListPlans(opts)
		if err != nil {
			return err
		}
		total = page.Total
		all = append(all, page.Plans...)
		// A server older than the paging API ignores limit/offset, returns every row
		// and no total: take what arrived as the whole result instead of printing
		// "共 0 条" over a full table, and never loop on a page it will just repeat.
		if total < len(all) {
			total = len(all)
			break
		}
		if len(page.Plans) == 0 || len(all) >= total {
			break
		}
		opts.Offset += len(page.Plans)
	}
	if len(all) == 0 {
		c.Println("no plans matched the given filter")
		return nil
	}
	printPlanTable(c, all)
	printPlanPageFooter(c, total, 0, len(all))
	return nil
}

// printPlanTable renders the plan rows shared by `plan list` and its --all walk.
func printPlanTable(c *gcli.Command, plans []client.Plan) {
	c.Printf("%-30s %-10s %-14s %-24s %s\n", "PLAN ID", "STATUS", "PROGRESS", "TITLE", "CREATED")
	for _, p := range plans {
		c.Printf("%-30s %-10s %-14s %-24s %s\n",
			p.PlanID, p.Status, formatCompletionShort(p), truncate(p.Title, 24), formatStarted(p.CreatedAt))
		if note := planWatchNote(p); note != "" {
			c.Println("    " + note)
		}
	}
}

// printPlanPageFooter states the total and the slice on screen: a page of 20 out of 57
// must not read as "that is all there is".
func printPlanPageFooter(c *gcli.Command, total, offset, shown int) {
	c.Println(cliText("cli.plan.list.footer", "total", total, "from", offset+1, "to", offset+shown))
}

func runPlanShow(c *gcli.Command, _ []string) error {
	id := argID(c)
	if id == "" {
		return fmt.Errorf("plan show requires an <id> argument")
	}
	cli, err := newClient(config.InputCfgFile, jobConnOpts.server, jobConnOpts.token)
	if err != nil {
		return err
	}
	p, err := cli.GetPlan(id)
	if err != nil {
		return err
	}
	printPlan(c, p)
	printPlanJobs(c, p.Jobs)
	printPlanTodos(c, p.Todos)
	return nil
}

func runPlanAttach(c *gcli.Command, _ []string) error {
	planID, jobID := argValue(c, "plan-id"), argValue(c, "job-id")
	if planID == "" || jobID == "" {
		return fmt.Errorf("plan attach requires <plan-id> and <job-id>")
	}
	cli, err := newClient(config.InputCfgFile, jobConnOpts.server, jobConnOpts.token)
	if err != nil {
		return err
	}
	if _, err := cli.AttachJob(planID, jobID); err != nil {
		return err
	}
	c.Printf("job %s attached to plan %s\n", jobID, planID)
	return nil
}

func runPlanSetStatus(c *gcli.Command, _ []string) error {
	return setPlanStatus(c, argValue(c, "plan-id"), argValue(c, "status"))
}

func runPlanArchive(c *gcli.Command, _ []string) error {
	return setPlanStatus(c, argValue(c, "plan-id"), "archived")
}

func setPlanStatus(c *gcli.Command, planID, status string) error {
	if planID == "" || status == "" {
		return fmt.Errorf("plan set-status requires <plan-id> and <status>")
	}
	cli, err := newClient(config.InputCfgFile, jobConnOpts.server, jobConnOpts.token)
	if err != nil {
		return err
	}
	p, err := cli.UpdatePlan(planID, status, nil)
	if err != nil {
		return err
	}
	c.Printf("plan %s -> %s\n", p.PlanID, p.Status)
	return nil
}

func runPlanAddTodo(c *gcli.Command, _ []string) error {
	planID, title := argValue(c, "plan-id"), argValue(c, "title")
	if planID == "" || title == "" {
		return fmt.Errorf("plan add-todo requires <plan-id> and <title>")
	}
	cli, err := newClient(config.InputCfgFile, jobConnOpts.server, jobConnOpts.token)
	if err != nil {
		return err
	}
	// --after prev resolves against the plan's CURRENT items, so it needs the client
	// and the plan id (see chainPatch).
	patch, note, err := planAddTodoOpts.todoDispatchFlags.chainPatchNote(cli, planID)
	if err != nil {
		return err
	}
	if id := strings.TrimSpace(planAddTodoOpts.acceptanceFromIssue); id != "" {
		if patch.Acceptance != nil {
			return fmt.Errorf("--acceptance and --acceptance-from-issue are mutually exclusive")
		}
		text, err := issueAcceptance(".", id)
		if err != nil {
			return err
		}
		patch.Acceptance = &text
	}
	t, err := cli.AddTodo(planID, title, planAddTodoOpts.job, planAddTodoOpts.note, patch)
	if err != nil {
		return err
	}
	c.Printf("todo %s added to plan %s\n", t.TodoID, planID)
	if note != "" {
		c.Println("  note: " + note)
	}
	return nil
}

// runPlanRun / runPlanPause / runPlanResume drive the PLAN-03 chain controls. All three
// answer with the plan header, so one printer shows the resulting status/paused/blocked.
func runPlanRun(c *gcli.Command, _ []string) error {
	return planAction(c, "run")
}

func runPlanPause(c *gcli.Command, _ []string) error {
	return planAction(c, "pause")
}

func runPlanResume(c *gcli.Command, _ []string) error {
	return planAction(c, "resume")
}

func planAction(c *gcli.Command, action string) error {
	planID := argValue(c, "plan-id")
	if planID == "" {
		return fmt.Errorf("plan %s requires a <plan-id>", action)
	}
	cli, err := newClient(config.InputCfgFile, jobConnOpts.server, jobConnOpts.token)
	if err != nil {
		return err
	}
	var p client.Plan
	switch action {
	case "run":
		p, err = cli.RunPlan(planID)
	case "pause":
		until, perr := parseWatchUntil(planPauseOpts.until, time.Now(), watchLocation())
		if perr != nil {
			return perr
		}
		if until == 0 && planPauseOpts.reason == "" {
			p, err = cli.PausePlan(planID)
		} else {
			p, err = cli.WatchPlan(planID, planPauseOpts.reason, until)
		}
	default:
		p, err = cli.ResumePlan(planID)
	}
	if err != nil {
		return err
	}
	c.Printf("plan %s %s: status=%s paused=%v\n", p.PlanID, action, p.Status, p.Paused)
	if note := planWatchNote(p); note != "" {
		c.Println("  " + note)
	}
	if p.BlockedTodo != "" {
		c.Printf("  blocked on %s — release it with `plan set-todo %s --status ready|skipped`\n", p.BlockedTodo, p.BlockedTodo)
	}
	return nil
}

// runPlanDispatch is the explicit fallback (PLAN-02 P2): it dispatches the item's
// assignee regardless of the item's status, and reports BOTH outcomes — the job it
// started, or why nothing was started (the item already has a live job is not an error:
// the caller asked, and the answer is "it is already running").
func runPlanDispatch(c *gcli.Command, _ []string) error {
	todoID := argValue(c, "todo-id")
	if todoID == "" {
		return fmt.Errorf("plan dispatch requires a <todo-id>")
	}
	cli, err := newClient(config.InputCfgFile, jobConnOpts.server, jobConnOpts.token)
	if err != nil {
		return err
	}
	d, err := cli.DispatchTodo(todoID)
	if err != nil {
		return err
	}
	if d.Job == nil {
		c.Printf("todo %s not dispatched: %s\n", d.Todo.TodoID, d.Reason)
		return nil
	}
	c.Printf("todo %s dispatched: job %s (agent=%s, project=%s)\n",
		d.Todo.TodoID, d.Job.ID, d.Job.Agent, d.Job.ProjectKey)
	return nil
}

// runPlanRejectTodo sends a done or doing item back (design 2026-12-04-handoff-reliability
// §R1). --replace items are chained in the order given; --assign / --model apply to all of
// them, and an omitted value inherits the sent-back item's. The output names what now holds
// the item's place and which successors were repointed at it.
func runPlanRejectTodo(c *gcli.Command, _ []string) error {
	todoID := argValue(c, "todo-id")
	if todoID == "" {
		return fmt.Errorf("plan reject-todo requires a <todo-id>")
	}
	if strings.TrimSpace(planRejectTodoOpts.note) == "" {
		return fmt.Errorf("plan reject-todo requires --note (the reason it is sent back)")
	}
	replaces := make([]client.TodoSpec, 0, len(planRejectTodoOpts.replace))
	for _, title := range planRejectTodoOpts.replace {
		if strings.TrimSpace(title) == "" {
			return fmt.Errorf("plan reject-todo: --replace needs a title")
		}
		replaces = append(replaces, client.TodoSpec{
			Title: strings.TrimSpace(title), Assignee: planRejectTodoOpts.assign, Model: planRejectTodoOpts.model,
		})
	}
	cli, err := newClient(config.InputCfgFile, jobConnOpts.server, jobConnOpts.token)
	if err != nil {
		return err
	}
	res, err := cli.RejectTodo(todoID, planRejectTodoOpts.note, replaces)
	if err != nil {
		return err
	}
	c.Printf("todo %s sent back\n", res.TodoID)
	for _, id := range res.NewIDs {
		c.Printf("  replaced by %s\n", id)
	}
	if len(res.Successors) > 0 {
		c.Printf("  successors now wait for %s: %s\n", res.NewIDs[len(res.NewIDs)-1], strings.Join(res.Successors, ", "))
	}
	if res.CancelledJob != "" {
		c.Printf("  cancelled running job %s\n", res.CancelledJob)
	}
	return nil
}

// optionalString is a string flag that remembers whether it was given at all, so
// an explicit empty value (`--note ""`, which clears the note) is distinguishable
// from an omitted flag (note kept unchanged).
type optionalString struct {
	val string
	set bool
}

// Set implements flag.Value.
func (o *optionalString) Set(s string) error {
	o.val, o.set = s, true
	return nil
}

// String implements flag.Value.
func (o *optionalString) String() string { return o.val }

// resolveTodoUpdate maps the set-todo flags onto one update. --status wins; a
// bare call keeps the legacy meaning (done, or pending with --undone); --note or
// --append-note or a dispatch field alone leaves the status untouched.
func resolveTodoUpdate(status string, undone bool, note optionalString, appendNote string, patch jobstore.TodoPatch) (client.TodoUpdate, error) {
	if note.set && appendNote != "" {
		return client.TodoUpdate{}, fmt.Errorf("plan set-todo: --note and --append-note are mutually exclusive")
	}
	if status == "" {
		switch {
		case undone:
			status = "pending"
		// The legacy bare form means "done" — but only when the caller asked for nothing
		// else: `--assign omp` on its own must not also complete the item.
		case !note.set && appendNote == "" && patch.Empty():
			status = "done"
		}
	}
	u := client.TodoUpdate{Status: status, AppendNote: appendNote, TodoPatch: patch}
	if note.set {
		v := note.val
		u.Note = &v
	}
	return u, nil
}

func runPlanSetTodo(c *gcli.Command, _ []string) error {
	todoID := argValue(c, "todo-id")
	if todoID == "" {
		return fmt.Errorf("plan set-todo requires a <todo-id>")
	}
	cli, err := newClient(config.InputCfgFile, jobConnOpts.server, jobConnOpts.token)
	if err != nil {
		return err
	}
	patch, err := planSetTodoOpts.todoDispatchFlags.chainPatch(cli, "")
	if err != nil {
		return err
	}
	upd, err := resolveTodoUpdate(planSetTodoOpts.status, planSetTodoOpts.undone,
		planSetTodoOpts.note, planSetTodoOpts.appendNote, patch)
	if err != nil {
		return err
	}
	// ONE request carries the lifecycle fields, the appended line and the dispatch
	// fields, so a failure never leaves a half-applied update.
	t, err := cli.PatchTodo(todoID, upd)
	if err != nil {
		return err
	}
	c.Printf("todo %s status=%s\n", t.TodoID, t.Status)
	if t.DispatchError != "" {
		// A dispatch the update triggered was refused: say so here rather than leaving
		// the caller to discover it on the plan page.
		c.Printf("  dispatch_error: %s\n", t.DispatchError)
	} else if t.JobID != "" && t.Status == "doing" {
		c.Printf("  dispatched: job %s (agent=%s)\n", t.JobID, t.Assignee)
	}
	return nil
}

// runPlanAsk raises a decision and prints its id. It does NOT block waiting
// for the answer (plan D5): blocking wait is the MCP gofer_ask_human semantics;
// a human follows up with `plan decisions --state OPEN` / `plan answer`.
// The timeout clamp is owned by the store (HIGH-2) — the CLI passes the parsed
// seconds through unchanged.
func runPlanAsk(c *gcli.Command, _ []string) error {
	if planAskOpts.title == "" || planAskOpts.question == "" {
		return fmt.Errorf("plan ask requires --title and --question")
	}
	var timeoutSec int64
	if planAskOpts.timeout != "" {
		dur, err := time.ParseDuration(planAskOpts.timeout)
		if err != nil {
			return fmt.Errorf("invalid --timeout %q: %w", planAskOpts.timeout, err)
		}
		timeoutSec = int64(dur / time.Second)
	}
	cli, err := newClient(config.InputCfgFile, jobConnOpts.server, jobConnOpts.token)
	if err != nil {
		return err
	}
	d, err := cli.AskDecisionKeyed(planAskOpts.plan, planAskOpts.title, planAskOpts.question,
		[]string(planAskOpts.options), timeoutSec, planAskOpts.key, os.Getenv("GOFER_JOB_ID"))
	if err != nil {
		return err
	}
	c.Printf("decision %s asked: state=%s timeout=%ds\n", d.ID, d.State, d.TimeoutSec)
	if d.RepeatCount > 1 {
		c.Printf("  repeated question: asked %d times on this card\n", d.RepeatCount)
	}
	return nil
}

func runPlanDecisions(c *gcli.Command, _ []string) error {
	cli, err := newClient(config.InputCfgFile, jobConnOpts.server, jobConnOpts.token)
	if err != nil {
		return err
	}
	list, err := cli.ListDecisions(planDecisionsOpts.state, planDecisionsOpts.plan)
	if err != nil {
		return err
	}
	if len(list) == 0 {
		c.Println("no decisions matched the given filter")
		return nil
	}
	c.Printf("%-32s %-10s %-24s %s\n", "DECISION ID", "STATE", "TITLE", "ASKED")
	for _, d := range list {
		c.Printf("%-32s %-10s %-24s %s\n",
			d.ID, d.State, truncate(d.Title, 24), formatStarted(d.AskedAt))
	}
	return nil
}

func runPlanAnswer(c *gcli.Command, _ []string) error {
	id := argValue(c, "decision-id")
	if id == "" || planAnswerOpts.answer == "" {
		return fmt.Errorf("plan answer requires <decision-id> and --answer")
	}
	cli, err := newClient(config.InputCfgFile, jobConnOpts.server, jobConnOpts.token)
	if err != nil {
		return err
	}
	d, err := cli.AnswerDecision(id, planAnswerOpts.answer)
	if err != nil {
		return err
	}
	c.Printf("decision %s answered: state=%s\n", d.ID, d.State)
	return nil
}

func argValue(c *gcli.Command, name string) string {
	if c != nil {
		if a := c.Arg(name); a != nil {
			return a.String()
		}
	}
	return ""
}

func printPlan(c *gcli.Command, p client.Plan) {
	c.Printf("id:          %s\n", p.PlanID)
	if p.Title != "" {
		c.Printf("title:       %s\n", p.Title)
	}
	if p.Description != "" {
		c.Printf("description: %s\n", p.Description)
	}
	c.Printf("status:      %s\n", p.Status)
	// PLAN-03: a held or parked chain is the first thing a reader must see — the
	// status alone (`open` while paused, `blocked` while parked) does not say what to
	// do about it.
	if p.Paused {
		c.Printf("paused:      true (the chain will not advance; `plan resume %s` to continue)\n", p.PlanID)
		if note := planWatchNote(p); note != "" {
			c.Printf("watch:       %s\n", note)
		}
	}
	if p.BlockedTodo != "" {
		c.Printf("blocked on:  %s (release with `plan set-todo %s --status ready|skipped`)\n", p.BlockedTodo, p.BlockedTodo)
	}
	// LEAD-02: the switch comes before the round state — "on (round 2/6)" is what tells a
	// reader whether this plan will wake a leader at all, and how close it is to the cap.
	c.Printf("leader:      %s\n", formatPlanLeader(p))
	// gofer-3db4: whether this plan's dispatches tell the supervising session that they
	// ended, and — the state whose promise cannot be kept — that a notify-on plan with no
	// supervisor session notifies nobody.
	c.Printf("notify:      %s\n", effectivePlanNotifyWord(p.Notify))
	if p.Notify == jobstore.PlanNotifyOn && p.SupervisorSessionID == "" {
		c.Printf("             (no supervisor session bound: the plan's jobs notify nobody; bind one with `plan set %s --supervisor-session-id <sid>`)\n", p.PlanID)
	}
	c.Printf("complete_on: %s\n", effectivePlanCompleteOnWord(p.CompleteOn))
	if p.Project != "" {
		c.Printf("project:     %s\n", p.Project)
	}
	if p.Owner != "" {
		c.Printf("owner:       %s\n", p.Owner)
	}
	if line := planFlowLine(p.WorkItem); line != "" {
		c.Printf("flow:        %s\n", line)
	}
	if s := formatCompletion(p); s != "" {
		c.Printf("progress:    %s\n", s)
	}
	// PLAN-02 P2: what the plan has burned so far, by agent — the question a reader
	// asks before adding more work to it.
	if s := formatPlanUsage(p.Usage); s != "" {
		c.Printf("usage:       %s\n", s)
	}
	if s := formatPlanSessionUsage(p.Usage); s != "" {
		c.Printf("session:     %s\n", s)
	}
	c.Println("jobs:")
}

// formatPlanLeader renders a plan's leader switch for `plan show`: `off`, `on`, or
// `on (round N/M)`. A plan reported as on by an older server (no leader_round block)
// still reads as on — the round line is the part that may be missing.
func formatPlanLeader(p client.Plan) string {
	leader := p.Leader
	if leader == "" {
		leader = jobstore.PlanLeaderOff
	}
	if leader != jobstore.PlanLeaderOn || p.LeaderRound == nil {
		return leader
	}
	s := fmt.Sprintf("%s (round %d/%d", leader, p.LeaderRound.Round, p.LeaderRound.MaxRounds)
	if !p.LeaderRound.Active {
		s += cliText("cli.plan.show.leader_switch_off")
	}
	return s + ")"
}

// formatPlanUsage renders a plan's roll-up as `total 1.2M tokens / $3.45 (omp 5 jobs,
// codex 2 jobs)`. Agents are listed by job count (most first, ties by key) — the
// interesting fact is who is doing the work, not the map's order. "" when the plan has
// no jobs at all (an older server sends no usage either).
func formatPlanUsage(u *client.PlanUsage) string {
	if u == nil || u.Jobs == 0 {
		return ""
	}
	s := fmt.Sprintf("total %s tokens / $%.2f", formatTokenCount(u.TotalTokens), u.CostUSD)
	if u.CacheReadTokens > 0 || u.CacheWriteTokens > 0 {
		s += fmt.Sprintf(" (cache read %s / write %s)", formatTokenCount(u.CacheReadTokens), formatTokenCount(u.CacheWriteTokens))
	}
	keys := make([]string, 0, len(u.ByAgent))
	for k := range u.ByAgent {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := u.ByAgent[keys[i]], u.ByAgent[keys[j]]
		if a.Jobs != b.Jobs {
			return a.Jobs > b.Jobs
		}
		return keys[i] < keys[j]
	})
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		name := k
		if name == "" {
			name = "(unknown)"
		}
		parts = append(parts, fmt.Sprintf("%s %d jobs", name, u.ByAgent[k].Jobs))
	}
	if len(parts) > 0 {
		s += " (" + strings.Join(parts, ", ") + ")"
	}
	return s
}

// formatPlanSessionUsage renders the supervising session's share of a plan as
// `main 1.2M / sub 300k tokens / $4.10 (overall 1.6M / $5.00)`. "" when none was
// attributed (unbound plan, or an older server).
func formatPlanSessionUsage(u *client.PlanUsage) string {
	if u == nil || u.Session == nil {
		return ""
	}
	su := u.Session
	return fmt.Sprintf("main %s / sub %s tokens / $%.2f (overall %s / $%.2f)",
		formatTokenCount(su.Main.TotalTokens), formatTokenCount(su.Sub.TotalTokens), su.Total.CostUSD,
		formatTokenCount(u.Overall.TotalTokens), u.Overall.CostUSD)
}

// formatTokenCount shortens a token count for a one-line summary: 1234 → "1.2k",
// 1234567 → "1.2M" (the exact numbers stay in `job show`/the web).
func formatTokenCount(n int64) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	case n >= 1_000:
		return fmt.Sprintf("%.1fk", float64(n)/1_000)
	}
	return strconv.FormatInt(n, 10)
}

// formatCompletion renders a plan's progress for `plan show`: the server's
// completion (todos first, jobs as fallback) plus the other dimension, e.g.
// "5/6 todos (83%) · jobs: 10 done / 1 failed / 11 total". An older server sends
// no completion; then the legacy manual progress (if set) is shown as before.
func formatCompletion(p client.Plan) string {
	c := p.Completion
	if c == nil {
		if p.Progress > 0 {
			return fmt.Sprintf("%d", p.Progress)
		}
		return ""
	}
	if c.Percent == nil {
		return "—"
	}
	s := fmt.Sprintf("%d/%d %s (%d%%)", c.Done, c.Total, c.Basis, *c.Percent)
	j := p.Counts
	switch {
	case j != nil && j.Total > 0 && c.Basis == jobstore.CompletionTodos:
		s += fmt.Sprintf(" · jobs: %d done / %d failed / %d total", j.Done, j.Failed, j.Total)
	case j != nil && c.Basis == jobstore.CompletionJobs:
		var extra []string
		if j.Failed > 0 {
			extra = append(extra, fmt.Sprintf("%d failed", j.Failed))
		}
		if j.Running > 0 {
			extra = append(extra, fmt.Sprintf("%d running", j.Running))
		}
		if j.Queued > 0 {
			extra = append(extra, fmt.Sprintf("%d queued", j.Queued))
		}
		if len(extra) > 0 {
			s += " · " + strings.Join(extra, ", ")
		}
	}
	return s
}

// formatCompletionShort is the PROGRESS column of `plan list`: "5/6 todos",
// "10/11 jobs", or "—" when there is nothing to measure (or an older server).
func formatCompletionShort(p client.Plan) string {
	c := p.Completion
	if c == nil || c.Percent == nil {
		return "—"
	}
	return fmt.Sprintf("%d/%d %s", c.Done, c.Total, c.Basis)
}

func printPlanJobs(c *gcli.Command, jobs []job.JobResult) {
	if len(jobs) == 0 {
		c.Println("  (no jobs attached yet)")
		return
	}
	c.Printf("  %-26s %-12s %-16s %s\n", "JOB ID", "STATUS", "AGENT", "STARTED")
	for _, j := range jobs {
		c.Printf("  %-26s %-12s %-16s %s\n", j.ID, j.Status, j.Agent, formatStarted(j.StartedAt))
	}
}

func printPlanTodos(c *gcli.Command, todos []client.Todo) {
	c.Println("todos:")
	if len(todos) == 0 {
		c.Println("  (no todos yet)")
		return
	}
	for _, t := range todos {
		// Older servers may not send status yet — fall back to the done flag.
		status := t.Status
		if status == "" && t.Done {
			status = "done"
		}
		box := "[ ]"
		switch status {
		case "done":
			box = "[x]"
		case "doing":
			box = "[~]"
		case "skipped":
			box = "[-]"
		case "revision":
			// R1 打回改派: the item was sent back and its replacements carry the work, so
			// it reads as neither done nor skipped.
			box = "[!]"
		case "ready":
			// PLAN-02 P2: queued for dispatch (assigned → it runs immediately, so a
			// ready item on screen means it is waiting for an assignee or for its
			// previous job to end).
			box = "[>]"
		}
		// PLAN-02 P2: who runs this item — the one fact a reader needs to see the
		// assignment at a glance.
		assign := ""
		if t.Assignee != "" {
			assign = "  (assignee=" + t.Assignee + ")"
		}
		bind := ""
		if t.JobID != "" {
			bind = "  (job=" + t.JobID + ")"
		}
		// PLAN-03: the chain facts — what this item waits for and whether the chain may
		// start it — belong on the same line as the assignee, because together they
		// answer "why has this not run".
		chain := ""
		if len(t.After) > 0 {
			chain += "  after=" + strings.Join(t.After, ",")
		}
		if !t.Auto {
			chain += "  (no-auto)"
		}
		if t.ContinueFrom != "" {
			chain += "  continue=" + t.ContinueFrom
		}
		if t.ContinuedBy != "" {
			chain += "  continued_by=" + t.ContinuedBy
		}
		// R1 打回改派: a replacement says which item it stands in for (the sent-back item
		// itself says so in its note: 「被打回：<理由>，由 … 接替」).
		if t.Revises != "" {
			chain += "  revises=" + t.Revises
		}
		// R1 打回改派: what `[!]` means and who took over (plan_todo_revision.go).
		if status == "revision" {
			chain += planShowRevision(t.TodoID, todos)
		}
		c.Printf("  %s %-26s %s%s%s%s\n", box, t.TodoID, t.Title, assign, chain, bind)
		if t.ContinueNote != "" {
			c.Printf("      continue_note: %s\n", t.ContinueNote)
		}
		// A dispatch that was refused: the item says WHY here rather than leaving the
		// failure to be discovered as "it never ran".
		if t.DispatchError != "" {
			c.Printf("      dispatch_error: %s\n", t.DispatchError)
		}
		// SUP-01 C：挂接在该 todo 上的 job（新→旧，最多 10 条，服务端已限流）——
		// "这一项被谁跑过、结果如何、跑了多久"。完整历史用 `job list --todo`。
		if len(t.Jobs) > 0 {
			parts := make([]string, 0, len(t.Jobs))
			for _, j := range t.Jobs {
				parts = append(parts, fmt.Sprintf("%s %s %s %ds", j.ID, j.Status, j.Agent, j.DurationSec))
			}
			c.Printf("      jobs: %s\n", strings.Join(parts, " · "))
		}
		if t.Note != "" {
			for i, line := range strings.Split(t.Note, "\n") {
				if i == 0 {
					c.Printf("      note: %s\n", line)
				} else {
					c.Printf("            %s\n", line)
				}
			}
		}
	}
}

// issueAcceptance reads an issue's acceptance_criteria from the tracker found from dir
// upwards (the current repository's). A missing tracker, issue or empty criteria is an
// error: the caller asked for them, so silently adding an item without is wrong.
func issueAcceptance(dir, id string) (string, error) {
	store, err := tracker.Discover(dir, "")
	if err != nil {
		return "", fmt.Errorf("--acceptance-from-issue: %w", err)
	}
	item, err := store.Issue(id)
	if err != nil {
		return "", fmt.Errorf("--acceptance-from-issue: %w", err)
	}
	text := strings.TrimSpace(item.AcceptanceCriteria)
	if text == "" {
		return "", fmt.Errorf("--acceptance-from-issue: issue %s has no acceptance_criteria", id)
	}
	return text, nil
}
