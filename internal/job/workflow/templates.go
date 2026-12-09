package workflow

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/goccy/go-yaml"
	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/i18n/prompts"
	job "github.com/inhere/gofer/internal/job"
	"github.com/inhere/gofer/internal/store"
	gotemplate "github.com/inhere/gofer/internal/template"
)

// WorkflowTemplate is a named, declarative workflow recipe. Builtins are kept as
// data here so validation and the CLI/API use the exact same source.
type WorkflowTemplate struct {
	Name string `json:"name" yaml:"name"`
	Desc string `json:"desc,omitempty" yaml:"desc,omitempty"`
	// Source is "project", "global" or "builtin" (set by the lookup, not authored).
	Source string `json:"source,omitempty" yaml:"-"`
	Spec   Spec   `json:"spec" yaml:"spec"`
	// Runs and LastRun summarise the executions started from this template (filled by the
	// list / show API for the caller's visible runs; never authored). Runs is 0 and LastRun
	// nil when there is none.
	Runs    int              `json:"runs" yaml:"-"`
	LastRun *TemplateLastRun `json:"last_run,omitempty" yaml:"-"`
}

// TemplateLastRun is the newest execution of a template: its workflow id and status plus
// the start time and, once it finished, the end time (unix seconds).
type TemplateLastRun struct {
	ID        string `json:"id"`
	Status    string `json:"status"`
	StartedAt int64  `json:"started_at"`
	EndedAt   int64  `json:"ended_at,omitempty"`
}

// BuiltinWorkflowTemplates is BuiltinWorkflowTemplatesIn in the default language, for
// callers that only need the names, variables and structure.
func BuiltinWorkflowTemplates() []WorkflowTemplate {
	return BuiltinWorkflowTemplatesIn(i18n.Default)
}

// BuiltinWorkflowTemplatesIn returns the first-party recipes. Agents, runner and
// project are all template variables; an empty runner means "the project default"
// (the same selection rule as an ordinary job submit). The step prompts are written for
// an agent, in lang (the prompts templates workflow_*); the descriptions and variable
// docs are English everywhere.
func BuiltinWorkflowTemplatesIn(lang i18n.Lang) []WorkflowTemplate {
	review := true
	runnerVar := gotemplate.Var{Desc: "runner key; empty = project default / allowed_runners rule"}
	return []WorkflowTemplate{
		{
			Name: "compare", Desc: "Run one task through multiple agents in isolated worktrees and wait for a pick",
			Spec: Spec{Title: "compare: ${vars.task}", Vars: map[string]gotemplate.Var{
				"project": {Required: true, Desc: "project key"}, "task": {Required: true, Desc: "task prompt"},
				"agent_a": {Default: "claude", Desc: "first agent key"}, "agent_b": {Default: "codex", Desc: "second agent key"},
				"runner": runnerVar,
			}, Steps: []StepSpec{{Name: "compare", ProjectKey: "${vars.project}", Agents: []string{"${vars.agent_a}", "${vars.agent_b}"}, Runner: "${vars.runner}", Prompt: "${vars.task}", Worktree: true, Join: joinPick}}},
		},
		{
			// gofer-3nxa.5: the planner follows job.PlanRules and ends its plan with a
			// gofer-todos block, which `gofer plan import --from-job` turns into a todo chain.
			Name: "plan-implement", Desc: "Plan, pause for review, then implement in a worktree",
			Spec: Spec{Title: "plan-implement: ${vars.task}", Vars: map[string]gotemplate.Var{
				"project": {Required: true, Desc: "project key"}, "task": {Required: true, Desc: "task prompt"},
				"planner":     {Default: "claude", Desc: "planning agent key"},
				"implementer": {Default: "codex", Desc: "implementing agent key"},
				"runner":      runnerVar,
			}, Steps: []StepSpec{
				{Name: "plan", ProjectKey: "${vars.project}", Agent: "${vars.planner}", Runner: "${vars.runner}", Prompt: prompts.MustRender(lang, prompts.NameWorkflowPlan, prompts.WorkflowPlanData{Task: "${vars.task}", Guidance: job.PlannerGuidanceIn(lang)}), ReadOnly: true, Review: &review},
				{Name: "implement", ProjectKey: "${vars.project}", Agent: "${vars.implementer}", Runner: "${vars.runner}", Prompt: prompts.MustRender(lang, prompts.NameWorkflowImplement, prompts.WorkflowImplementData{Plan: "${steps.plan.stdout}"}), Worktree: true},
			}},
		},
		{
			Name: "review-committee", Desc: "Independent reviews, then a verifier agent checks every finding against the code and summarises",
			Spec: Spec{Title: "review-committee: ${vars.task}", Vars: map[string]gotemplate.Var{
				"project": {Required: true, Desc: "project key"}, "task": {Required: true, Desc: "review target"},
				"agent_a": {Default: "claude", Desc: "first reviewer"}, "agent_b": {Default: "codex", Desc: "second reviewer"},
				"verifier": {Default: "claude", Desc: "verifier agent key"},
				"runner":   runnerVar,
			}, Steps: []StepSpec{
				{Name: "reviews", ProjectKey: "${vars.project}", Agents: []string{"${vars.agent_a}", "${vars.agent_b}"}, Runner: "${vars.runner}", Prompt: prompts.MustRender(lang, prompts.NameWorkflowReview, prompts.WorkflowReviewData{Task: "${vars.task}"}), ReadOnly: true},
				// The review reports reach the verifier as FILE PATHS (result_dir), never
				// interpolated into a command line.
				{Name: "summary", ProjectKey: "${vars.project}", Agent: "${vars.verifier}", Runner: "${vars.runner}", ReadOnly: true,
					Prompt: prompts.MustRender(lang, prompts.NameWorkflowVerify, prompts.WorkflowVerifyData{Task: "${vars.task}", StdoutFile: store.StdoutFile, ResultDir: "${steps.reviews.result_dir}"})},
			}},
		},
		{
			// gofer-c0vi: the deterministic half (which files changed, what the rules are,
			// who covered what) is done by the built-in steps; the agents only judge.
			Name: "review-range", Desc: "Review the changes of a git range: a file manifest, two reviewers, a verifier, then a coverage check",
			Spec: Spec{Title: "review-range: ${vars.range}", Vars: map[string]gotemplate.Var{
				"project": {Required: true, Desc: "project key"},
				"range":   {Required: true, Desc: "what to review: A..B, a branch name or one commit"},
				"task":    {Desc: "review focus, added to the file manifest"},
				"repo":    {Desc: "sub-directory of the project root holding the repository to review (a nested repository)"},
				"agent_a": {Default: "claude", Desc: "first reviewer"}, "agent_b": {Default: "codex", Desc: "second reviewer"},
				"verifier": {Default: "claude", Desc: "verifier agent key"},
				"runner":   runnerVar,
			}, Steps: []StepSpec{
				{Name: "scope", ProjectKey: "${vars.project}", Runner: "${vars.runner}", Uses: "gofer/review-scope",
					With: map[string]any{"range": "${vars.range}", "repo": "${vars.repo}", "task": "${vars.task}"}},
				{Name: "reviews", ProjectKey: "${vars.project}", Agents: []string{"${vars.agent_a}", "${vars.agent_b}"}, Runner: "${vars.runner}",
					Prompt: prompts.MustRender(lang, prompts.NameWorkflowRangeReview, prompts.WorkflowRangeReviewData{ScopeDir: "${steps.scope.result_dir}"}), ReadOnly: true},
				// The reports reach the verifier and the check step as FILE PATHS, never
				// interpolated into a command line.
				{Name: "summary", ProjectKey: "${vars.project}", Agent: "${vars.verifier}", Runner: "${vars.runner}", ReadOnly: true,
					Prompt: prompts.MustRender(lang, prompts.NameWorkflowRangeVerify, prompts.WorkflowRangeVerifyData{ScopeDir: "${steps.scope.result_dir}", StdoutFile: store.StdoutFile, ResultDir: "${steps.reviews.result_dir}"})},
				{Name: "check", ProjectKey: "${vars.project}", Runner: "${vars.runner}", Uses: "gofer/review-check",
					// ${steps…} is not resolved inside `with`, so the directories ride the env.
					Env: map[string]string{
						"GOFER_REVIEW_SCOPE_DIR":   "${steps.scope.result_dir}",
						"GOFER_REVIEW_A_DIR":       "${steps.reviews.f1.result_dir}",
						"GOFER_REVIEW_B_DIR":       "${steps.reviews.f2.result_dir}",
						"GOFER_REVIEW_SUMMARY_DIR": "${steps.summary.result_dir}",
					}},
			}},
		},
		{
			Name: "verify", Desc: "Check one commit with a single command in a temporary checkout",
			Spec: Spec{Title: "verify ${vars.commit}", Vars: map[string]gotemplate.Var{
				"project": {Required: true, Desc: "project key"},
				"commit":  {Required: true, Desc: "commit, branch or tag to check"},
				"cmd":     {Desc: "the check command line, e.g. 'go test ./...'; left out, the project's stage.verify_cmd is used"},
				"repo":    {Desc: "sub-directory of the project root holding the repository to check out (a nested repository); left out, the flow's code repository, else the project root"},
				"runner":  runnerVar,
			}, Steps: []StepSpec{{
				Name: "check", ProjectKey: "${vars.project}", Agent: "exec", Runner: "${vars.runner}", Ref: "${vars.commit}", Cwd: "${vars.repo}",
				// A `run:` script keeps a multi-word check usable from the single `cmd`
				// variable (bash -eo pipefail -c <script> at submit).
				Run: "${vars.cmd}",
			}}},
		},
		{
			Name: "release", Desc: "Push a branch and a version tag, then wait for the tag's CI checks",
			Spec: Spec{Title: "release v${vars.version}", Vars: map[string]gotemplate.Var{
				"project": {Required: true, Desc: "project key"},
				"version": {Required: true, Desc: "version to release, e.g. 1.2.3 (the tag is v<version>)"},
				"branch":  {Default: "main", Desc: "branch to push"},
				"runner":  runnerVar,
			}, Steps: []StepSpec{
				{Name: "push", ProjectKey: "${vars.project}", Runner: "${vars.runner}", Uses: "gofer/push",
					With: map[string]any{"refs": []any{"${vars.branch}", "v${vars.version}"}},
					// One attempt is one job, so the retry never eats into a single job's budget.
					OnFailure: onFailureRetry, Retry: &job.RetryPolicy{MaxAttempts: 5}},
				{Name: "ci", ProjectKey: "${vars.project}", Runner: "${vars.runner}", Uses: "gofer/wait-ci",
					With: map[string]any{"ref": "v${vars.version}", "timeout_min": 40}},
			}},
		},
	}
}

// LookupWorkflowTemplates is LookupWorkflowTemplatesIn in the default language.
func LookupWorkflowTemplates(projectDir, globalDir string) []WorkflowTemplate {
	return LookupWorkflowTemplatesIn(i18n.Default, projectDir, globalDir)
}

// LookupWorkflowTemplatesIn lists the available templates in lookup order (project
// `.gofer/workflows`, global `<config-dir>/workflows`, builtin); a name found in an
// earlier source shadows later ones. Unparseable files are skipped. The builtin prompts
// are in lang.
func LookupWorkflowTemplatesIn(lang i18n.Lang, projectDir, globalDir string) []WorkflowTemplate {
	var out []WorkflowTemplate
	seen := map[string]bool{}
	add := func(dir, source string) {
		if dir == "" {
			return
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		for _, ent := range entries {
			ext := strings.ToLower(filepath.Ext(ent.Name()))
			if ent.IsDir() || (ext != ".yaml" && ext != ".yml" && ext != ".json") {
				continue
			}
			name := strings.TrimSuffix(ent.Name(), filepath.Ext(ent.Name()))
			if seen[name] {
				continue
			}
			spec, err := readWorkflowTemplateFile(filepath.Join(dir, ent.Name()))
			if err != nil {
				continue
			}
			seen[name] = true
			out = append(out, WorkflowTemplate{Name: name, Desc: spec.Title, Source: source, Spec: spec})
		}
	}
	if projectDir != "" {
		add(filepath.Join(projectDir, ".gofer", "workflows"), "project")
	}
	add(globalDir, "global")
	for _, tpl := range BuiltinWorkflowTemplatesIn(lang) {
		if !seen[tpl.Name] {
			tpl.Source = "builtin"
			out = append(out, tpl)
		}
	}
	return out
}

func readWorkflowTemplateFile(path string) (Spec, error) {
	body, err := os.ReadFile(path)
	if err != nil {
		return Spec{}, err
	}
	var spec Spec
	if strings.EqualFold(filepath.Ext(path), ".json") {
		err = json.Unmarshal(body, &spec)
	} else {
		err = yaml.Unmarshal(body, &spec)
	}
	return spec, err
}

// ResolveBuiltinWorkflowTemplate is ResolveBuiltinWorkflowTemplateIn in the default language.
func ResolveBuiltinWorkflowTemplate(name string, vars map[string]string) (Spec, error) {
	return ResolveBuiltinWorkflowTemplateIn(i18n.Default, name, vars)
}

// ResolveBuiltinWorkflowTemplateIn applies vars/defaults and returns an executable spec
// whose prompts are in lang.
func ResolveBuiltinWorkflowTemplateIn(lang i18n.Lang, name string, vars map[string]string) (Spec, error) {
	for _, tpl := range BuiltinWorkflowTemplatesIn(lang) {
		if tpl.Name == name {
			return renderWorkflowTemplate(tpl.Spec, vars)
		}
	}
	return Spec{}, fmt.Errorf("workflow template %q not found", name)
}

// ResolveWorkflowTemplate is ResolveWorkflowTemplateIn in the default language.
func ResolveWorkflowTemplate(name string, vars map[string]string, projectDir, globalDir string) (Spec, error) {
	return ResolveWorkflowTemplateIn(i18n.Default, name, vars, projectDir, globalDir)
}

// ResolveWorkflowTemplateIn applies the documented project, global, then builtin
// lookup order. Files are YAML workflow specs with the same vars declaration; a builtin
// template's prompts are in lang (the language of the project whose agents read them).
func ResolveWorkflowTemplateIn(lang i18n.Lang, name string, vars map[string]string, projectDir, globalDir string) (Spec, error) {
	if filepath.Base(name) != name || strings.ContainsAny(name, `/\\`) {
		return Spec{}, fmt.Errorf("invalid workflow template name %q", name)
	}
	for _, dir := range []string{filepath.Join(projectDir, ".gofer", "workflows"), globalDir} {
		if dir == "" {
			continue
		}
		for _, ext := range []string{".yaml", ".yml", ".json"} {
			path := filepath.Join(dir, name+ext)
			if _, err := os.Stat(path); err != nil {
				continue
			}
			spec, err := readWorkflowTemplateFile(path)
			if err != nil {
				return Spec{}, fmt.Errorf("parse workflow template %q: %w", name, err)
			}
			return renderWorkflowTemplate(spec, vars)
		}
	}
	return ResolveBuiltinWorkflowTemplateIn(lang, name, vars)
}

var unresolvedVarRe = regexp.MustCompile(`\$\{vars\.[^}]*\}`)

// renderWorkflowTemplate substitutes {{x}} / ${vars.x} in every string field that
// can carry a variable (title, project, agent(s), fan agents/runners, runner,
// prompt, cmd, cwd, worktree base, task-book template and its vars, verify, tags,
// nested sub-workflows) and then rejects any placeholder left over.
func renderWorkflowTemplate(spec Spec, supplied map[string]string) (Spec, error) {
	values := make(map[string]string, len(spec.Vars))
	for name, declaration := range spec.Vars {
		switch {
		case supplied[name] != "":
			values[name] = supplied[name]
		case declaration.Default != "":
			values[name] = declaration.Default
		case declaration.Required:
			return Spec{}, fmt.Errorf("workflow template variable %q is required", name)
		default:
			values[name] = "" // optional without default: empty (e.g. runner = project default)
		}
	}
	for name := range supplied {
		if _, ok := spec.Vars[name]; !ok {
			return Spec{}, fmt.Errorf("workflow template has no variable %q", name)
		}
	}
	// Deep-copy through JSON so rendering never mutates the (shared) builtin spec.
	raw, err := json.Marshal(spec)
	if err != nil {
		return Spec{}, err
	}
	var out Spec
	if err := json.Unmarshal(raw, &out); err != nil {
		return Spec{}, err
	}
	replace := func(in string) string {
		for name, value := range values {
			in = strings.ReplaceAll(in, "{{"+name+"}}", value)
			in = strings.ReplaceAll(in, "${vars."+name+"}", value)
		}
		return in
	}
	renderSpec(&out, replace)
	out.Vars = nil
	if err := checkRenderedSpec(out); err != nil {
		return Spec{}, err
	}
	return out, nil
}

func renderSpec(spec *Spec, replace func(string) string) {
	spec.Title = replace(spec.Title)
	spec.Project = replace(spec.Project)
	for i := range spec.Steps {
		s := &spec.Steps[i]
		s.Name, s.ProjectKey, s.Agent, s.Runner = replace(s.Name), replace(s.ProjectKey), replace(s.Agent), replace(s.Runner)
		s.Prompt, s.Cwd, s.WorktreeBase, s.Template = replace(s.Prompt), replace(s.Cwd), replace(s.WorktreeBase), replace(s.Template)
		// S1: the newer spec fields carry variables too (ref / uses, the env values and
		// the built-in step's with block), so they are rendered like every other field.
		s.Ref, s.Uses = replace(s.Ref), replace(s.Uses)
		s.Run = replace(s.Run)
		s.Env = renderEnv(s.Env, replace)
		s.With = renderAnyMap(s.With, replace)
		for _, list := range [][]string{s.Cmd, s.Agents, s.Verify, s.Tags} {
			for j := range list {
				list[j] = replace(list[j])
			}
		}
		for j := range s.Fan {
			f := &s.Fan[j]
			f.Name, f.Agent, f.Runner = replace(f.Name), replace(f.Agent), replace(f.Runner)
			f.Cwd = replace(f.Cwd)
			f.Run = replace(f.Run)
			f.Env = renderEnv(f.Env, replace)
			for k := range f.Cmd {
				f.Cmd[k] = replace(f.Cmd[k])
			}
		}
		for k, v := range s.Vars {
			s.Vars[k] = replace(v)
		}
		if s.SubWorkflow != nil {
			renderSpec(s.SubWorkflow, replace)
		}
	}
}

// renderEnv renders every value of an env map, returning a fresh map (a shared builtin
// spec must never be mutated by rendering).
func renderEnv(env map[string]string, replace func(string) string) map[string]string {
	if env == nil {
		return nil
	}
	out := make(map[string]string, len(env))
	for k, v := range env {
		out[k] = replace(v)
	}
	return out
}

// renderAnyMap renders the strings inside a `with` argument tree, which decodes from
// yaml/json as nested map[string]any / []any values.
func renderAnyMap(in map[string]any, replace func(string) string) map[string]any {
	if in == nil {
		return nil
	}
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = renderAny(v, replace)
	}
	return out
}

// renderAny renders the strings of an arbitrary decoded yaml/json value (a `with`
// argument may be a string, a list or a nested map).
func renderAny(v any, replace func(string) string) any {
	switch t := v.(type) {
	case string:
		return replace(t)
	case []any:
		out := make([]any, len(t))
		for i := range t {
			out[i] = renderAny(t[i], replace)
		}
		return out
	case []string:
		out := make([]string, len(t))
		for i := range t {
			out[i] = replace(t[i])
		}
		return out
	case map[string]any:
		return renderAnyMap(t, replace)
	case map[string]string:
		return renderEnv(t, replace)
	default:
		return v
	}
}

// anyStrings collects every string inside a decoded yaml/json value (for the
// leftover-placeholder check).
func anyStrings(v any, out []string) []string {
	switch t := v.(type) {
	case string:
		return append(out, t)
	case []any:
		for i := range t {
			out = anyStrings(t[i], out)
		}
	case []string:
		out = append(out, t...)
	case map[string]any:
		for _, item := range t {
			out = anyStrings(item, out)
		}
	case map[string]string:
		for _, item := range t {
			out = append(out, item)
		}
	}
	return out
}

// checkRenderedSpec validates what substitution produced: no leftover ${vars.x},
// and agent/runner/project keys that are plain identifiers (a variable value must
// not smuggle whitespace or shell/path syntax into a routing field).
func checkRenderedSpec(spec Spec) error {
	if m := unresolvedVarRe.FindString(spec.Title); m != "" {
		return fmt.Errorf("workflow template: undefined variable %s", m)
	}
	if m := unresolvedVarRe.FindString(spec.Project); m != "" {
		return fmt.Errorf("workflow template: undefined variable %s", m)
	}
	for i, s := range spec.Steps {
		all := append([]string{s.Name, s.Prompt, s.Cwd, s.WorktreeBase, s.Template, s.Ref, s.Uses, s.Run}, s.Cmd...)
		all = append(all, s.Verify...)
		all = append(all, s.Tags...)
		for _, v := range s.Vars {
			all = append(all, v)
		}
		for _, v := range s.Env {
			all = append(all, v)
		}
		all = anyStrings(s.With, all)
		for _, f := range s.Fan {
			all = append(all, f.Name, f.Cwd, f.Run)
			all = append(all, f.Cmd...)
			for _, v := range f.Env {
				all = append(all, v)
			}
		}
		for _, v := range all {
			if m := unresolvedVarRe.FindString(v); m != "" {
				return fmt.Errorf("workflow template step %d: undefined variable %s", i+1, m)
			}
		}
		keys := append([]string{s.ProjectKey, s.Agent, s.Runner}, s.Agents...)
		for _, f := range s.Fan {
			keys = append(keys, f.Agent, f.Runner)
		}
		for _, k := range keys {
			if k == "" {
				continue // empty agent/runner is judged by the normal submit validation
			}
			if !routingKeyRe.MatchString(k) {
				return fmt.Errorf("workflow template step %d: invalid project/agent/runner key %q", i+1, k)
			}
		}
		if s.SubWorkflow != nil {
			if err := checkRenderedSpec(*s.SubWorkflow); err != nil {
				return err
			}
		}
	}
	if spec.Project != "" && !routingKeyRe.MatchString(spec.Project) {
		return fmt.Errorf("workflow template: invalid project key %q", spec.Project)
	}
	return nil
}

var routingKeyRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// CheckTemplateAgents reports, for a RENDERED template spec, the first step agent
// the step's project does not allow, naming the agents the project does allow. A
// built-in template defaults to agents like claude/codex that a project may not
// open; without this the submit only said "agent X is not allowed" with no way
// forward. Steps with no project / agent, an unknown project (reported by the normal
// submit path) and projects with an empty allowlist (everything allowed) are skipped.
func CheckTemplateAgents(cfg *config.Config, spec Spec) error {
	if cfg == nil {
		return nil
	}
	for _, st := range spec.Steps {
		if st.SubWorkflow != nil {
			if err := CheckTemplateAgents(cfg, *st.SubWorkflow); err != nil {
				return err
			}
		}
		proj, ok := cfg.Projects[st.ProjectKey]
		if !ok || len(proj.AllowedAgents) == 0 {
			continue
		}
		agents := append([]string(nil), st.Agents...)
		for _, f := range st.Fan {
			agents = append(agents, f.Agent)
		}
		if st.Agent != "" {
			agents = append(agents, st.Agent)
		}
		for _, a := range agents {
			if a == "" || slices.Contains(proj.AllowedAgents, a) {
				continue
			}
			return fmt.Errorf("%w: template agent %q is not allowed in project %q; agents this project allows: %s (override the template's agent variable with --var <name>=<agent>)",
				job.ErrInvalidRequest, a, st.ProjectKey, strings.Join(proj.AllowedAgents, ", "))
		}
	}
	return nil
}
