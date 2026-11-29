package httpapi

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/gookit/rux/v2"

	"github.com/inhere/gofer/internal/agent"
	"github.com/inhere/gofer/internal/config"
)

// handleHealth is the unauthenticated liveness probe (plan §7).
//
// web_base_url (gofer-x5k4) is the console address the server puts into notifications and
// links (server.web_base_url), omitted when unset. The sign-in page reads it without a token
// and warns the operator when the address they are using is not the one notifications use
// (so "remember me" per origin cannot bridge the two).
func (s *Server) handleHealth(c *rux.Context) {
	body := rux.M{
		"ok":          true,
		"service":     "gofer",
		"server_time": time.Now().UnixMilli(),
		// degraded is the self-check verdict with NO detail (design 2026-11-14 §5): /health
		// stays public, so it only says whether some item is failing — the items themselves
		// are on the login-only /v1/health/checks.
		"degraded": s.healthDegraded(),
	}
	if cfg := s.serverCfg(); cfg != nil {
		if base := strings.TrimSpace(cfg.WebBaseURL); base != "" {
			body["web_base_url"] = base
		}
	}
	c.JSON(http.StatusOK, body)
}

// handleListProjects returns the registered project keys.
func (s *Server) handleListProjects(c *rux.Context) {
	// injected lists the keys that are built in (the operator did not declare them).
	c.JSON(http.StatusOK, rux.M{"projects": scopeRows(s, c, s.projects.List(), func(k string) string { return k }), "injected": scopeRows(s, c, sortedMapKeys(s.projects.Config().InjectedProjects()), func(k string) string { return k })})
}

// projectView is the per-project detail payload. It deliberately omits nothing
// sensitive (project config holds no secrets); host/container paths are useful
// for the operator driving the bridge.
//
// AllowInteractive carries the RESOLVED switch (config.ProjectConfig
// .IsInteractiveAllowed — with the one-shot legacy compat read already applied at load).
// It is emitted UNCONDITIONALLY (no omitempty), like allow_exec and /v1/meta's gates:
// the console is served from disk while the binary ships separately, so a new console
// may talk to an older server and must read a
// MISSING field as "server predates AGT-02", never as "gate off". The AGT-02 narrowing
// list is gone from this payload (0.3): a console that still sends it back on a write
// gets a 400 (removedNarrowingFieldMsg).
type projectView struct {
	Key               string   `json:"key"`
	HostPath          string   `json:"host_path"`
	ContainerPath     string   `json:"container_path,omitempty"`
	DefaultAgent      string   `json:"default_agent,omitempty"`
	AllowedAgents     []string `json:"allowed_agents,omitempty"`
	AllowedRunners    []string `json:"allowed_runners,omitempty"`
	AllowInteractive  bool     `json:"allow_interactive"`
	AllowExec         bool     `json:"allow_exec"`
	MaxConcurrentJobs int      `json:"max_concurrent_jobs,omitempty"`
	// JobEnvAllow is the SEC-01 env allow list, published so an operator can SEE which
	// inherited variables this project's jobs keep (the same list each job reports
	// through job.env_allowed for the ones actually in force).
	JobEnvAllow []string `json:"job_env_allow,omitempty"`
	// Rules are this project's MANDATORY bindings (JOB-06① §一.2), the same
	// editable-and-prefilled contract as the agent/server lists — and the reason a
	// console can answer "which projects force this rule?" without a second endpoint
	// (the binding levels are all in GET /v1/config).
	Rules []string `json:"rules,omitempty"`
	// Stage is the project's stage flow setting (projects.<key>.stage), published resolved:
	// the default is enabled with the `verify` template.
	Stage projectStageView `json:"stage"`
	// Language is the project's OWN text language (projects.<key>.language) as stored, with
	// an explicit "auto" kept as written; EMPTY when the project names none, which is how a
	// reader tells "inherits server.language" from "pinned to auto".
	Language string `json:"language"`
	// ExchangeSubdir / ResultSubdir are the RESOLVED subdirs (project → storage.default_* →
	// built-in default), i.e. the values `config show <key>` prints for a config file.
	ExchangeSubdir string `json:"exchange_subdir"`
	ResultSubdir   string `json:"result_subdir"`
	// CaptureDiff / NotifyEnabled are the project's optional switches, published as the raw
	// pointers so a reader can tell "unset (default)" from an explicit false — the same
	// distinction `config show <key>` prints as "(default)" in file mode.
	CaptureDiff   *bool `json:"capture_diff,omitempty"`
	NotifyEnabled *bool `json:"notify_enabled,omitempty"`
	// Injected marks the built-in `default` project the operator did not declare
	// (config.InjectDefaultProject). Editing it writes it into the config (it becomes a
	// declared project); deleting it is refused.
	Injected bool `json:"injected,omitempty"`
}

// projectStageView is the resolved stage flow setting of a project.
type projectStageView struct {
	Enabled         bool     `json:"enabled"`
	VerifyTemplates []string `json:"verify_templates"`
}

// removedNarrowingFieldMsg is the answer to a write that still carries the AGT-02
// narrowing key. It is a hard 400 rather than a silent drop: the field used to gate
// interactive submission, so ignoring it would leave a caller believing it had
// narrowed a project that is in fact open to every interactive-capable agent.
const removedNarrowingFieldMsg = "interactive_allowed_agents has been removed; use allow_interactive"

// projectWriteReq is the create/update body. Every value field is a pointer so "not
// in the request" is distinguishable from "cleared": PUT MERGES the request over the
// stored ProjectConfig (bd h-aii-3scy), so an omitted field must keep its stored
// value — before this, saving the console's form silently wiped exchange_subdir /
// result_subdir / capture_diff / notify_enabled, none of which the form carries. A
// present empty value ("", [], false, 0) is applied as written.
//
// InteractiveAllowedAgents exists ONLY to detect the removed key: it is never merged
// into the config (mergeProjectWrite ignores it) and any non-nil value is rejected by
// rejectRemovedNarrowingField. Decoding it is the only way to tell "caller sent the
// dead field" from "caller sent nothing".
type projectWriteReq struct {
	Key                      string    `json:"key"`
	HostPath                 *string   `json:"host_path,omitempty"`
	ContainerPath            *string   `json:"container_path,omitempty"`
	DefaultAgent             *string   `json:"default_agent,omitempty"`
	AllowedAgents            *[]string `json:"allowed_agents,omitempty"`
	AllowedRunners           *[]string `json:"allowed_runners,omitempty"`
	AllowInteractive         *bool     `json:"allow_interactive,omitempty"`
	InteractiveAllowedAgents *[]string `json:"interactive_allowed_agents,omitempty"`
	AllowExec                *bool     `json:"allow_exec,omitempty"`
	MaxConcurrentJobs        *int      `json:"max_concurrent_jobs,omitempty"`
	// JobEnvAllow is the SEC-01 per-project env allow list. A pointer so an omitted
	// field keeps the stored list and an explicit [] clears it (the same
	// present-and-empty contract as every other list here).
	JobEnvAllow *[]string `json:"job_env_allow,omitempty"`
	// Rules are the project's MANDATORY rule bindings (JOB-06① §一.2), bound like the
	// agent/server lists. Same pointer contract: omitted keeps the stored list, an
	// explicit [] unbinds — which is what makes "取消最后一个绑定" expressible.
	Rules *[]string `json:"rules,omitempty"`
}

// rejectRemovedNarrowingField fails a write body that still carries the AGT-02-removed
// narrowing key. A present key is rejected even when empty: [], like ["x"], means the
// caller is written against the old contract and must be told so once, loudly.
func rejectRemovedNarrowingField(req projectWriteReq) error {
	if req.InteractiveAllowedAgents != nil {
		return errors.New(removedNarrowingFieldMsg)
	}
	return nil
}

type projectWriteResp struct {
	projectView
	Warnings []string `json:"warnings,omitempty"`
}

// handleGetProject returns one project's detail; an unknown key is a 404.
func (s *Server) handleGetProject(c *rux.Context) {
	key := c.Param("key")
	p, err := s.projects.Get(key)
	if err != nil {
		writeError(c, http.StatusNotFound, "unknown project", err.Error())
		return
	}
	v := projectViewOf(key, p)
	v.Injected = s.projects.Config().IsInjectedProject(key)
	c.JSON(http.StatusOK, v)
}

func (s *Server) handleCreateProject(c *rux.Context) {
	caller := callerFromCtx(c)
	if !adminUserOnly(c, "change the project registry") {
		return
	}
	var req projectWriteReq
	if err := c.BindJSON(&req); err != nil {
		writeError(c, http.StatusBadRequest, "invalid request body", err.Error())
		return
	}
	if err := rejectRemovedNarrowingField(req); err != nil {
		writeError(c, http.StatusBadRequest, err.Error(), "delete interactive_allowed_agents from the request")
		return
	}
	key := strings.TrimSpace(req.Key)
	if !s.requireProjectScope(c, key) {
		return
	}
	// No stored config to preserve on create: an omitted field simply stays zero.
	proj := mergeProjectWrite(config.ProjectConfig{}, req)
	proj.AllowedRunners = s.canonicalRunnerList(proj.AllowedRunners)
	if err := s.validateProjectWrite(key, proj); err != nil {
		writeError(c, http.StatusBadRequest, "invalid project config", err.Error())
		return
	}
	if err := s.projects.Add(key, proj, false); err != nil {
		if strings.Contains(err.Error(), "already exists") {
			writeError(c, http.StatusConflict, "project already exists", err.Error())
			return
		}
		writeError(c, http.StatusInternalServerError, "create project failed", err.Error())
		return
	}
	recordConfigProjectEvent("created", caller, key)
	c.JSON(http.StatusOK, s.projectWriteResponse(key, proj))
}

// handleUpdateProject merges the request over the STORED config (bd h-aii-3scy) and
// writes the result back. Fields the request does not carry — exchange_subdir,
// result_subdir, capture_diff, notify_enabled, … — survive the round-trip instead of
// being reset by a form that never knew about them. A PUT for an unknown key still
// creates it (force), keeping the previous behaviour.
func (s *Server) handleUpdateProject(c *rux.Context) {
	caller := callerFromCtx(c)
	if !adminUserOnly(c, "change the project registry") {
		return
	}
	var req projectWriteReq
	if err := c.BindJSON(&req); err != nil {
		writeError(c, http.StatusBadRequest, "invalid request body", err.Error())
		return
	}
	if err := rejectRemovedNarrowingField(req); err != nil {
		writeError(c, http.StatusBadRequest, err.Error(), "delete interactive_allowed_agents from the request")
		return
	}
	key := strings.TrimSpace(c.Param("key"))
	base := config.ProjectConfig{}
	if stored, err := s.projects.Get(key); err == nil {
		base = stored
	}
	proj := mergeProjectWrite(base, req)
	proj.AllowedRunners = s.canonicalRunnerList(proj.AllowedRunners)
	if err := s.validateProjectWrite(key, proj); err != nil {
		writeError(c, http.StatusBadRequest, "invalid project config", err.Error())
		return
	}
	if err := s.projects.Add(key, proj, true); err != nil {
		writeError(c, http.StatusInternalServerError, "update project failed", err.Error())
		return
	}
	recordConfigProjectEvent("updated", caller, key)
	c.JSON(http.StatusOK, s.projectWriteResponse(key, proj))
}

func (s *Server) handleDeleteProject(c *rux.Context) {
	caller := callerFromCtx(c)
	if !adminUserOnly(c, "change the project registry") {
		return
	}
	key := strings.TrimSpace(c.Param("key"))
	if err := s.projects.Remove(key); err != nil {
		if errors.Is(err, config.ErrBuiltinProject) {
			s.writeErrorKey(c, http.StatusConflict, "built-in project", "builtin_project")
			return
		}
		if strings.Contains(err.Error(), "unknown project") {
			writeError(c, http.StatusNotFound, "unknown project", err.Error())
			return
		}
		writeError(c, http.StatusInternalServerError, "delete project failed", err.Error())
		return
	}
	recordConfigProjectEvent("deleted", caller, key)
	c.JSON(http.StatusOK, rux.M{"status": "ok"})
}

// mergeProjectWrite applies every field the request explicitly carried onto base and
// returns the result. A nil pointer means "not in the request" and keeps base's value
// verbatim — that is the whole point of the pointer fields (see projectWriteReq). The
// switch pointer is copied, never aliased into the stored config.
func mergeProjectWrite(base config.ProjectConfig, req projectWriteReq) config.ProjectConfig {
	if req.HostPath != nil {
		base.HostPath = strings.TrimSpace(*req.HostPath)
	}
	if req.ContainerPath != nil {
		base.ContainerPath = strings.TrimSpace(*req.ContainerPath)
	}
	if req.DefaultAgent != nil {
		base.DefaultAgent = strings.TrimSpace(*req.DefaultAgent)
	}
	if req.AllowedAgents != nil {
		base.AllowedAgents = *req.AllowedAgents
	}
	if req.AllowedRunners != nil {
		base.AllowedRunners = *req.AllowedRunners
	}
	if req.AllowInteractive != nil {
		allow := *req.AllowInteractive
		base.AllowInteractive = &allow
	}
	if req.AllowExec != nil {
		base.AllowExec = *req.AllowExec
	}
	if req.MaxConcurrentJobs != nil {
		base.MaxConcurrentJobs = *req.MaxConcurrentJobs
	}
	if req.JobEnvAllow != nil {
		base.JobEnvAllow = *req.JobEnvAllow
	}
	if req.Rules != nil {
		base.Rules = *req.Rules
	}
	return base
}

// validateProjectWrite checks the MERGED project — what will actually be stored, not
// just what this request carried — so a partial PUT cannot leave the config in a state
// its own validation would reject.
func (s *Server) validateProjectWrite(key string, proj config.ProjectConfig) error {
	if key == "" {
		return fmt.Errorf("key is required")
	}
	if proj.HostPath == "" {
		return fmt.Errorf("host_path is required")
	}
	cfg := s.projects.Config()
	if proj.DefaultAgent != "" {
		if !agentDefined(cfg, proj.DefaultAgent) {
			return fmt.Errorf("default_agent %q is not defined", proj.DefaultAgent)
		}
		if len(proj.AllowedAgents) > 0 && !slices.Contains(proj.AllowedAgents, proj.DefaultAgent) {
			return fmt.Errorf("default_agent %q is not in allowed_agents", proj.DefaultAgent)
		}
	}
	for _, a := range proj.AllowedAgents {
		if !agentDefined(cfg, a) {
			return fmt.Errorf("allowed_agent %q is not defined", a)
		}
	}
	for _, rn := range proj.AllowedRunners {
		// Built-in runner under either spelling needs no declaration; a declaration
		// of that name wins (G043).
		if config.IsLocalRunnerName(rn) {
			continue
		}
		if _, ok := cfg.Runners[rn]; !ok {
			return fmt.Errorf("allowed_runner %q is not defined", rn)
		}
	}
	return nil
}

// projectViewOf renders one stored project for the read paths (GET /v1/projects/{key}
// and the /v1/config aggregate), so the two can never drift.
func projectViewOf(key string, proj config.ProjectConfig) projectView {
	return projectView{
		Key:               key,
		HostPath:          proj.HostPath,
		ContainerPath:     proj.ContainerPath,
		DefaultAgent:      proj.DefaultAgent,
		AllowedAgents:     proj.AllowedAgents,
		AllowedRunners:    proj.AllowedRunners,
		AllowInteractive:  proj.IsInteractiveAllowed(),
		AllowExec:         proj.AllowExec,
		MaxConcurrentJobs: proj.MaxConcurrentJobs,
		JobEnvAllow:       proj.JobEnvAllow,
		Rules:             proj.Rules,
		Stage:             projectStageView{Enabled: proj.StageEnabled(), VerifyTemplates: proj.StageVerifyTemplates()},
		Language:          proj.Language,
		CaptureDiff:       proj.CaptureDiff,
		NotifyEnabled:     proj.NotifyEnabled,
	}
}

func (s *Server) projectWriteResponse(key string, proj config.ProjectConfig) projectWriteResp {
	resp := projectWriteResp{projectView: projectViewOf(key, proj)}
	results, _, err := s.projects.Validate(key)
	if err != nil {
		resp.Warnings = append(resp.Warnings, err.Error())
		return resp
	}
	for _, r := range results {
		if !r.OK {
			resp.Warnings = append(resp.Warnings, r.Info)
		}
	}
	return resp
}

func recordConfigProjectEvent(action, caller, key string) {
	slog.Info("config project "+action, "caller_id", caller, "project_key", key)
}

// agentDefined reports whether key names an agent the server can run: declared in
// config, or the reserved built-in exec agent (never declared, always available).
func agentDefined(cfg *config.Config, key string) bool {
	if key == agent.ExecAgentKey {
		return true
	}
	_, ok := cfg.Agents[key]
	return ok
}
