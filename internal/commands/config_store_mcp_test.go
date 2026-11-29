package commands

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/inhere/gofer/internal/config"
)

// TestStoreModeAgentMCPFromServer: `agent mcp list --local` in a store deployment reads
// the server's registry (GET /v1/mcp-servers) instead of the file's: the database holds
// the entries the server merges. An unreachable server is an error, not the file's list.
func TestStoreModeAgentMCPFromServer(t *testing.T) {
	isolateConfigEnv(t)
	t.Setenv(config.EnvRunMode, "server")
	cfgPath := writeRawConfig(t, `config_store:
  id: 3f0c8a54-1111-4222-8333-444455556667
server:
  addr: 127.0.0.1:1
mcp_servers:
  file-only-mcp:
    command: file-mcp
`)
	config.InputCfgFile = cfgPath
	t.Cleanup(func() { config.InputCfgFile = "" })
	prev := agentMCPOpts.local
	agentMCPOpts.local = true
	t.Cleanup(func() { agentMCPOpts.local = prev })

	mux := http.NewServeMux()
	mux.HandleFunc("/v1/mcp-servers", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"servers": []map[string]any{{"name": "svr-mcp", "enabled": true}}})
	})
	ts := httptest.NewServer(mux)
	jobConnOpts.server = ts.URL
	t.Cleanup(func() { jobConnOpts.server = "" })

	list, src, err := loadMCPInfos()
	if err != nil {
		t.Fatalf("loadMCPInfos: %v", err)
	}
	if src != "server" || len(list) != 1 || list[0].Name != "svr-mcp" {
		t.Fatalf("got src=%q list=%+v, want the server's svr-mcp", src, list)
	}

	ts.Close()
	if _, _, err := loadMCPInfos(); err == nil || !strings.Contains(err.Error(), "not reachable") {
		t.Fatalf("server down: err = %v, want a not-reachable error (no fallback to the file)", err)
	}
}
