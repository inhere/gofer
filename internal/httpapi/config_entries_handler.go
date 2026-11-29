package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/gookit/rux/v2"

	"github.com/inhere/gofer/internal/config"
)

// Configuration entries (配置入库 P2 T4): the cleanup of an entry the file shadows, and the
// write surface of roles. Both ride the config write transaction, so in store mode the
// write is split by entry source like every other write (core.Update).

// entryActorWriter is the optional ConfigWriter capability to record WHO wrote: *core.Core
// has it, a test double need not.
type entryActorWriter interface {
	UpdateBy(actor string, mut func(*config.Config) error) error
}

// updateConfig runs the write transaction on behalf of caller.
func (s *Server) updateConfig(cw ConfigWriter, caller string, mut func(*config.Config) error) error {
	if aw, ok := cw.(entryActorWriter); ok {
		return aw.UpdateBy(caller, mut)
	}
	return cw.Update(mut)
}

// ShadowedEntryCleaner is the narrow seam behind DELETE /v1/config/entries/{path};
// *core.Core satisfies it. A writer that does not (a test double) answers 503.
type ShadowedEntryCleaner interface {
	DeleteShadowedEntry(actor, path string) error
}

type configEntryDeleteResp struct {
	Status string `json:"status"`
	Path   string `json:"path"`
}

// handleDeleteConfigEntry removes the stored entry the configuration file shadows
// (DELETE /v1/config/entries/{path}). Only a shadowed entry may go this way: a live stored
// entry is changed through the ordinary write routes, and answering 409 here keeps a
// mistyped path from deleting configuration the server is running with.
func (s *Server) handleDeleteConfigEntry(c *rux.Context) {
	caller, ok := s.configWriteCaller(c)
	if !ok {
		return
	}
	cw, ok := s.configWriter(c)
	if !ok {
		return
	}
	cleaner, ok := cw.(ShadowedEntryCleaner)
	if !ok {
		writeError(c, http.StatusServiceUnavailable, "config write unavailable", "this server cannot clean up stored entries")
		return
	}
	path := strings.TrimSpace(c.Param("path"))
	if path == "" {
		writeError(c, http.StatusBadRequest, "invalid entry path", "entry path is required")
		return
	}
	if err := cleaner.DeleteShadowedEntry(caller, path); err != nil {
		if errors.Is(err, config.ErrEntryNotShadowed) {
			writeError(c, http.StatusConflict, "entry is not shadowed", err.Error())
			return
		}
		s.writeConfigError(c, err)
		return
	}
	s.recordConfigUpdate(caller, "entries", path, []string{"*"})
	c.JSON(http.StatusOK, configEntryDeleteResp{Status: "ok", Path: path})
}

// configRoleBody is the body of PUT /v1/config/roles/{key}: the whole role (replace, not
// merge — the same rule as the agent PUT). `env` may carry a secret and is masked in every
// view; it is written, never echoed, so it follows the agent `env` rule (config-into-db
// T8) instead of the wholesale replace: a null value deletes the key, a string sets it, a
// key the body does not name keeps its value, and an absent map leaves the preset's env
// alone — the read view publishes `env_keys` only, so a console cannot send back a value
// it never received.
type configRoleBody struct {
	Agent        string             `json:"agent"`
	SystemPrompt string             `json:"system_prompt"`
	Project      string             `json:"project"`
	Tags         []string           `json:"tags"`
	Env          map[string]*string `json:"env"`
	CanSubmit    bool               `json:"can_submit"`
	SubmitAgents []string           `json:"submit_agents"`
}

func (b configRoleBody) role(env map[string]string) config.RoleConfig {
	return config.RoleConfig{
		Agent: b.Agent, SystemPrompt: b.SystemPrompt, Project: b.Project, Tags: b.Tags,
		Env: env, CanSubmit: b.CanSubmit, SubmitAgents: b.SubmitAgents,
	}
}

var configRoleFields = []string{"agent", "system_prompt", "project", "tags", "env", "can_submit", "submit_agents"}

// handlePutConfigRole creates or replaces a role preset (PUT /v1/config/roles/{key}).
func (s *Server) handlePutConfigRole(c *rux.Context) {
	caller, ok := s.configWriteCaller(c)
	if !ok {
		return
	}
	cw, ok := s.configWriter(c)
	if !ok {
		return
	}
	key := strings.TrimSpace(c.Param("key"))
	if err := validateRoleKey(key); err != nil {
		writeError(c, http.StatusBadRequest, "invalid role key", err.Error())
		return
	}
	raw, err := readConfigBody(c)
	if err != nil {
		writeError(c, http.StatusBadRequest, "invalid request body", err.Error())
		return
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		writeError(c, http.StatusBadRequest, "empty request body", "name at least one role field")
		return
	}
	var body configRoleBody
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		writeError(c, http.StatusBadRequest, "invalid request body", err.Error())
		return
	}
	var warnings []string
	created := false
	err = s.updateConfig(cw, caller, func(next *config.Config) error {
		warnings = next.LoadWarnings()
		if _, exists := next.Roles[key]; !exists {
			created = true
		}
		if next.Roles == nil {
			next.Roles = map[string]config.RoleConfig{}
		}
		env, err := patchRoleEnv(next.Roles[key].Env, body.Env)
		if err != nil {
			return err
		}
		next.Roles[key] = body.role(env)
		if verr := validateCandidate(next); verr != nil {
			return &configWriteError{status: http.StatusBadRequest, msg: "invalid config", detail: verr.Error(), fields: []string{"roles." + key}}
		}
		return nil
	})
	if err != nil {
		s.writeConfigError(c, err)
		return
	}
	s.recordConfigUpdate(caller, "roles", key, configRoleFields)
	c.JSON(http.StatusOK, configWriteResp{
		Status: "ok", Section: "roles", Key: key, Created: created, Reloaded: true,
		Fields: configRoleFields, RestartRequired: []string{}, Warnings: warnings,
	})
}

// handleDeleteConfigRole removes a role preset (DELETE /v1/config/roles/{key}).
func (s *Server) handleDeleteConfigRole(c *rux.Context) {
	caller, ok := s.configWriteCaller(c)
	if !ok {
		return
	}
	cw, ok := s.configWriter(c)
	if !ok {
		return
	}
	key := strings.TrimSpace(c.Param("key"))
	if err := validateRoleKey(key); err != nil {
		writeError(c, http.StatusBadRequest, "invalid role key", err.Error())
		return
	}
	var warnings []string
	err := s.updateConfig(cw, caller, func(next *config.Config) error {
		warnings = next.LoadWarnings()
		if _, exists := next.Roles[key]; !exists {
			return &configWriteError{status: http.StatusNotFound, msg: "unknown role", detail: fmt.Sprintf("role %q is not declared", key)}
		}
		delete(next.Roles, key)
		if verr := validateCandidate(next); verr != nil {
			return &configWriteError{status: http.StatusBadRequest, msg: "invalid config", detail: verr.Error()}
		}
		return nil
	})
	if err != nil {
		s.writeConfigError(c, err)
		return
	}
	s.recordConfigUpdate(caller, "roles", key, []string{"*"})
	c.JSON(http.StatusOK, configWriteResp{
		Status: "ok", Section: "roles", Key: key, Reloaded: true,
		Fields: []string{"*"}, RestartRequired: []string{}, Warnings: warnings,
	})
}

// patchRoleEnv applies a role body's `env` map onto the role's current one (config-into-db
// T8): an absent map (nil) keeps every key, a null value deletes its key, a string sets
// it. It is the agent `env` rule (see patchAgentEnv) because the read view publishes
// `env_keys` only — a console that sent the map back verbatim would erase the values it
// was never shown.
func patchRoleEnv(current map[string]string, body map[string]*string) (map[string]string, error) {
	if body == nil {
		return current, nil
	}
	out := current
	if out == nil {
		out = make(map[string]string, len(body))
	}
	for name, value := range body {
		if name == "" {
			return nil, &configWriteError{
				status: http.StatusBadRequest,
				msg:    "invalid field value",
				detail: "invalid value for roles.env: an environment variable name is required",
				fields: []string{"roles.env"},
			}
		}
		if value == nil {
			delete(out, name)
			continue
		}
		out[name] = *value
	}
	return out, nil
}

// validateRoleKey rejects a key that cannot be a role key (the same character rules as an
// agent key: whitespace and path characters make a name nobody can type again).
func validateRoleKey(key string) error {
	if key == "" {
		return fmt.Errorf("role key is required")
	}
	if strings.ContainsAny(key, " \t\r\n/\\:*?\"<>|") {
		return fmt.Errorf("role key %q may not contain whitespace, separators or path characters", key)
	}
	return nil
}
