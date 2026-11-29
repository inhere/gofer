package httpapi

import (
	"net/http"
	"strings"
	"testing"

	"github.com/inhere/gofer/internal/config"
)

// TestConfigViewStoreReadFields: GET /v1/config publishes the knobs a STORE-mode CLI
// needs to answer from the server instead of its own (incomplete) config file
// (config-into-db P2 T7b). Each value here is one a command used to read out of the
// file: the deployment language, a project's own language, its resolved storage
// subdirs, its stage switch, its optional switches and the memory synthesis citation.
func TestConfigViewStoreReadFields(t *testing.T) {
	t.Parallel()
	no := false
	s := newTestServerCfgWith(t, config.ServerConfig{Token: "tk", Language: "zh-CN"}, func(cfg *config.Config) {
		cfg.Storage.DefaultExchangeSubdir = "xchg"
		cfg.Storage.DefaultResultSubdir = "out"
		cfg.Memory.Synthesis.PrimeCitation = true
		p := cfg.Projects["self"]
		p.Language = "en"
		// The stage block is set explicitly: the default is ON, so only an explicit
		// false proves the value came from the config.
		p.Stage = &config.ProjectStage{Enabled: &no}
		p.NotifyEnabled = &no
		cfg.Projects["self"] = p
	})

	v := getConfigView(t, s, "tk")
	if v.Server.Language != "zh-CN" {
		t.Errorf("server.language = %q, want zh-CN", v.Server.Language)
	}
	if !v.Memory.Synthesis.PrimeCitation {
		t.Error("memory.synthesis.prime_citation must be published")
	}
	var self *projectView
	for i := range v.Projects {
		if v.Projects[i].Key == "self" {
			self = &v.Projects[i]
		}
	}
	if self == nil {
		t.Fatalf("project self missing from the view: %+v", v.Projects)
	}
	if self.Language != "en" {
		t.Errorf("project language = %q, want en", self.Language)
	}
	if self.ExchangeSubdir != "xchg" || self.ResultSubdir != "out" {
		t.Errorf("subdirs = %q/%q, want the storage defaults xchg/out", self.ExchangeSubdir, self.ResultSubdir)
	}
	if self.Stage.Enabled {
		t.Error("the explicit stage.enabled=false of the project must be published")
	}
	if self.NotifyEnabled == nil || *self.NotifyEnabled {
		t.Errorf("notify_enabled = %v, want an explicit false", self.NotifyEnabled)
	}
	// The server's own language is the RAW value; resolving "auto"/unset is the CLI's
	// job (it is the machine-dependent part).
	if v.Server.Language == "" {
		t.Error("server.language must be echoed even when it only carries the default decision")
	}
}

// TestConfigViewProjectSubdirsResolved: a project that names no subdir of its own gets
// the RESOLVED ones (built-in defaults), because that is what `config show <key>` prints
// for a file and a store-mode CLI has no other source for it.
func TestConfigViewProjectSubdirsResolved(t *testing.T) {
	t.Parallel()
	s := newTestServerCfg(t, config.ServerConfig{Token: "tk"})
	v := getConfigView(t, s, "tk")
	if len(v.Projects) == 0 {
		t.Fatal("fixture has no project")
	}
	p := v.Projects[0]
	if p.ExchangeSubdir != config.DefaultExchangeSubdir {
		t.Errorf("exchange_subdir = %q, want the built-in default %q", p.ExchangeSubdir, config.DefaultExchangeSubdir)
	}
	if p.ResultSubdir == "" {
		t.Error("result_subdir must be resolved for a project that names none")
	}
}

// TestConfigViewHasNoSecretAgentEnv: the new fields must not have opened a secret path —
// agent env VALUES stay unpublished (only the key names travel), which is what lets a
// store-mode `agent show` tell the truth about what it can and cannot print.
func TestConfigViewHasNoSecretAgentEnv(t *testing.T) {
	t.Parallel()
	s := newTestServerCfgWith(t, config.ServerConfig{Token: "tk"}, func(cfg *config.Config) {
		cfg.Agents = map[string]config.AgentConfig{
			"claude": {Type: "claude", Command: "claude", Env: map[string]string{"ANTHROPIC_API_KEY": "sk-secret"}},
		}
	})
	v := getConfigView(t, s, "tk")
	a := agentFromConfig(t, v, "claude")
	if len(a.EnvKeys) != 1 || a.EnvKeys[0] != "ANTHROPIC_API_KEY" {
		t.Errorf("env_keys = %v, want the key name only", a.EnvKeys)
	}
	resp := do(t, s, http.MethodGet, "/v1/config", "tk", nil)
	body := bodyString(t, resp)
	if strings.Contains(body, "sk-secret") {
		t.Fatal("GET /v1/config leaks an agent env value")
	}
}
