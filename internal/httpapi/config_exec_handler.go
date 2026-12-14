package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/gookit/rux/v2"

	"github.com/inhere/gofer/internal/config"
)

// The exec write routes (配置入库 P3 T12, design
// docs/design/2026-11-03-config-into-db-design.md §路由): the high-risk configuration —
// event / decision hooks, triggers, the update source, MCP servers, the proxy, peer-http
// runners and the command-running fields inside an entry — is read (masked) and written
// here under config.exec.write, declared on the routes (authz_routes.go). The plain
// config write routes refuse all of it. The value logic is config.SetExecValue /
// ClearExecValue / ExecView; the write rides the same store transaction as every other
// write (staging of restart-class entries, config_audit with masked before / after).

// execActorWriter is the optional ConfigWriter capability of the exec write path.
type execActorWriter interface {
	UpdateExecBy(actor string, mut func(*config.Config) error) error
}

// pendingConfigReader is the optional ConfigWriter capability that returns the
// configuration with the staged (restart-pending) values in place.
type pendingConfigReader interface {
	PendingConfig() (*config.Config, error)
}

type configExecViewResp struct {
	Items []config.ExecItem `json:"items"`
}

type configExecPutBody struct {
	Value json.RawMessage `json:"value"`
}

type configExecWriteResp struct {
	Status string `json:"status"`
	Path   string `json:"path"`
	// RestartRequired reports that the entry is read when the process starts: the value
	// is stored and takes effect after the next restart.
	RestartRequired bool `json:"restart_required"`
}

// execWriteCaller is configWriteCaller for the exec routes (a person's credential only).
func (s *Server) execWriteCaller(c *rux.Context) (string, bool) {
	caller := callerFromCtx(c)
	if !adminUserOnly(c, "write the high-risk configuration") {
		return "", false
	}
	return caller, true
}

// handleGetConfigExec answers GET /v1/config/exec: the high-risk values with every secret masked.
func (s *Server) handleGetConfigExec(c *rux.Context) {
	if _, ok := s.execWriteCaller(c); !ok {
		return
	}
	cfg, ok := s.configLiveConfig(c)
	if !ok {
		return
	}
	// Show what a restart will bring: a staged high-risk value (e.g. a messenger_command
	// written while the process runs) is listed with pending_restart instead of hidden
	// behind the running value.
	if s.core != nil {
		if pr, ok := s.core.(pendingConfigReader); ok {
			pc, err := pr.PendingConfig()
			if err != nil {
				writeError(c, http.StatusInternalServerError, "read pending config failed", err.Error())
				return
			}
			cfg = pc
		}
	}
	items := config.ExecView(cfg)
	if items == nil {
		items = []config.ExecItem{}
	}
	c.JSON(http.StatusOK, configExecViewResp{Items: items})
}

// handlePutConfigExec answers PUT /v1/config/exec/{path}.
func (s *Server) handlePutConfigExec(c *rux.Context) {
	s.writeConfigExec(c, false)
}

// handleDeleteConfigExec answers DELETE /v1/config/exec/{path}.
func (s *Server) handleDeleteConfigExec(c *rux.Context) {
	s.writeConfigExec(c, true)
}

func (s *Server) writeConfigExec(c *rux.Context, del bool) {
	caller, ok := s.execWriteCaller(c)
	if !ok {
		return
	}
	cw, ok := s.configWriter(c)
	if !ok {
		return
	}
	ew, ok := cw.(execActorWriter)
	if !ok {
		writeError(c, http.StatusServiceUnavailable, "config write unavailable", "this server cannot write high-risk configuration")
		return
	}
	path := strings.Trim(strings.TrimSpace(c.Param("path")), "/")
	target, err := config.ParseExecPath(path)
	if err != nil {
		writeError(c, http.StatusBadRequest, "not a high-risk path", err.Error())
		return
	}
	var value json.RawMessage
	if !del {
		raw, err := readConfigBody(c)
		if err != nil {
			writeError(c, http.StatusBadRequest, "invalid request body", err.Error())
			return
		}
		var body configExecPutBody
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&body); err != nil || len(bytes.TrimSpace(body.Value)) == 0 {
			writeError(c, http.StatusBadRequest, "invalid request body", `the body is {"value": <the value>}`)
			return
		}
		value = body.Value
	}
	restart := false
	err = ew.UpdateExecBy(caller, func(next *config.Config) error {
		var err error
		if del {
			err = config.ClearExecValue(next, path)
		} else {
			err = config.SetExecValue(next, path, value)
		}
		if err != nil {
			return &configWriteError{status: http.StatusBadRequest, msg: "invalid value", detail: err.Error(), fields: []string{path}}
		}
		if err := validateCandidate(next); err != nil {
			return &configWriteError{status: http.StatusBadRequest, msg: "config validation failed", detail: err.Error(), fields: []string{path}}
		}
		restart = next.IsRestartEntry(target.Entry)
		return nil
	})
	if err != nil {
		if errors.Is(err, config.ErrExecNeedsStore) {
			writeError(c, http.StatusConflict, "configuration is in the file", err.Error())
			return
		}
		s.writeConfigError(c, err)
		return
	}
	s.recordConfigUpdate(caller, "exec", path, []string{"*"})
	c.JSON(http.StatusOK, configExecWriteResp{Status: "ok", Path: path, RestartRequired: restart})
}
