package httpapi

import (
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/gookit/rux/v2"

	"github.com/inhere/gofer/internal/authz"
	"github.com/inhere/gofer/internal/config"
)

// Configuration migration and export (配置入库 P2 T6). The entry layer only binds the request
// and maps the answers: the order of the migration (checks, backup, one transaction,
// verification, rollback) lives in the assembly layer behind ConfigMigrator (G021).

// ConfigMigrator is the narrow seam behind POST /v1/config/migrate and GET /v1/config/export;
// *core.Core satisfies it. A writer that does not (a test double) answers 503.
type ConfigMigrator interface {
	MigrateConfig(opts config.MigrateOptions) (config.MigrateResult, error)
	ExportConfig(includeSecrets bool) ([]byte, error)
}

func (s *Server) configMigrator(c *rux.Context) (ConfigMigrator, bool) {
	cw, ok := s.configWriter(c)
	if !ok {
		return nil, false
	}
	m, ok := cw.(ConfigMigrator)
	if !ok {
		writeError(c, http.StatusServiceUnavailable, "config migration unavailable", "this server cannot migrate or export its configuration")
		return nil, false
	}
	return m, true
}

// handleConfigMigrate runs the migration of a file-mode deployment into the database
// (POST /v1/config/migrate). Root administrators only (auth.manage, the permission that
// manages users: the migration moves them).
func (s *Server) handleConfigMigrate(c *rux.Context) {
	if !s.grantAdminOnly(c) {
		return
	}
	m, ok := s.configMigrator(c)
	if !ok {
		return
	}
	var req config.MigrateOptions
	if c.Req.ContentLength != 0 {
		if err := c.BindJSON(&req); err != nil && !errors.Is(err, io.EOF) {
			writeError(c, http.StatusBadRequest, "invalid request body", err.Error())
			return
		}
	}
	caller := callerFromCtx(c)
	req.Actor = caller
	res, err := m.MigrateConfig(req)
	if err != nil {
		switch {
		case errors.Is(err, config.ErrMigrateRefused):
			writeError(c, http.StatusConflict, "migration refused", err.Error())
		case errors.Is(err, config.ErrMigrateMismatch):
			writeError(c, http.StatusConflict, "migration verification failed", err.Error())
		default:
			writeError(c, http.StatusInternalServerError, "migration failed", err.Error())
		}
		return
	}
	if !req.DryRun {
		s.recordConfigUpdate(caller, "config", "migrate", []string{"*"})
	}
	c.JSON(http.StatusOK, res)
}

// handleConfigExport renders the merged configuration as YAML (GET /v1/config/export).
// Secret fields are masked; include_secrets=1 shows them and needs the root administrator.
func (s *Server) handleConfigExport(c *rux.Context) {
	if !adminUserOnly(c, "export the server configuration") {
		return
	}
	m, ok := s.configMigrator(c)
	if !ok {
		return
	}
	include := false
	switch strings.ToLower(strings.TrimSpace(c.Query("include_secrets"))) {
	case "", "0", "false":
	case "1", "true":
		include = true
	default:
		writeError(c, http.StatusBadRequest, "invalid include_secrets", "use 1 or 0")
		return
	}
	if include && !s.can(c, authz.PermAuthManage) {
		s.writePermissionDenied(c, authz.PermAuthManage)
		return
	}
	out, err := m.ExportConfig(include)
	if err != nil {
		writeError(c, http.StatusInternalServerError, "export failed", err.Error())
		return
	}
	c.Resp.Header().Set("Content-Type", "application/yaml; charset=utf-8")
	c.Resp.WriteHeader(http.StatusOK)
	_, _ = c.Resp.Write(out)
}
