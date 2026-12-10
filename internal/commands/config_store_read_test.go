package commands

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gookit/gcli/v3"

	"github.com/inhere/gofer/internal/config"
)

// storeModeConfigBody is a config file that marks a store deployment (the entries —
// projects among them — live in the database) and declares NO project of its own: the
// file value and the server value can then never be confused.
const storeModeConfigBody = `config_store:
  id: 3f0c8a54-1111-4222-8333-444455556666
server:
  addr: 127.0.0.1:1
`

// storeModeMetaServer answers GET /v1/meta with one project whose host path is root
// (and nothing else), so a command that reads the file instead of the server cannot
// possibly produce "svr".
func storeModeMetaServer(t *testing.T, root string) string {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/meta", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"projects": []map[string]any{
				{"key": "svr", "host_path": root, "default_agent": "claude", "injected": false},
				{"key": "default", "host_path": filepath.Join(root, "workspace"), "injected": true},
			},
		})
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return ts.URL
}

// TestStoreModeReadsProjectTableFromServer: with the store marker in the config file,
// the project table a command works from is the SERVER's (GET /v1/meta), not the file's
// empty one — the case that used to make `job run` fall back to `default` and `project
// ls` miss every database project.
func TestStoreModeReadsProjectTableFromServer(t *testing.T) {
	isolateConfigEnv(t)
	t.Setenv(config.EnvRunMode, "server")
	cfgPath := writeRawConfig(t, storeModeConfigBody)
	config.InputCfgFile = cfgPath
	t.Cleanup(func() { config.InputCfgFile = "" })

	projRoot := t.TempDir()
	jobConnOpts.server = storeModeMetaServer(t, projRoot)
	t.Cleanup(func() { jobConnOpts.server = "" })

	cfg, _, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if !cfg.HasStoreMarker() {
		t.Fatal("test config lost its store marker")
	}
	table, terr := storeProjectTable(cfg)
	if terr != nil {
		t.Fatalf("storeProjectTable: %v", terr)
	}
	key, rel, ok := table.resolve(projRoot)
	if !ok || key != "svr" {
		t.Fatalf("resolve(%s) = %q,%q,%v want svr", projRoot, key, rel, ok)
	}
	if rel != "." {
		t.Errorf("rel cwd = %q, want \".\" for the project root itself", rel)
	}
	if !table.storeMode() {
		t.Error("table must report store mode")
	}
	if !table.injectedProjects()["default"] {
		t.Error("the server's injected project must keep its built-in mark")
	}

	projs, src, lerr := localProjects()
	if lerr != nil {
		t.Fatalf("localProjects: %v", lerr)
	}
	if _, ok := projs["svr"]; !ok {
		t.Fatalf("project list must come from the server, got %v (source %q)", projs, src)
	}
	if !localInjected["default"] {
		t.Error("the built-in mark must follow the server's list")
	}
}

// TestStoreModeProjectTableNeedsServer: in store mode an unreachable server is an
// ERROR — the file is not the truth there, so answering from it would be the silent
// wrong answer this task removes. A file WITHOUT the marker keeps its old path and
// needs no server at all.
func TestStoreModeProjectTableNeedsServer(t *testing.T) {
	isolateConfigEnv(t)
	t.Setenv(config.EnvRunMode, "server")
	jobConnOpts.server = "http://127.0.0.1:1"
	t.Cleanup(func() { jobConnOpts.server = "" })

	cfgPath := writeRawConfig(t, storeModeConfigBody)
	config.InputCfgFile = cfgPath
	t.Cleanup(func() { config.InputCfgFile = "" })

	cfg, _, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if _, terr := storeProjectTable(cfg); terr == nil {
		t.Fatal("store mode without a server must fail")
	} else if !strings.Contains(terr.Error(), "not reachable") {
		t.Errorf("error should say the server is not reachable, got: %v", terr)
	}
	if _, _, lerr := localProjects(); lerr == nil {
		t.Fatal("project list must fail instead of answering from the file")
	}

	// File mode: same unreachable address, no marker → the file answers, no error.
	fileCfgPath := writeRawConfig(t, "server:\n  addr: 127.0.0.1:1\nprojects:\n  own:\n    host_path: "+t.TempDir()+"\n")
	config.InputCfgFile = fileCfgPath
	fileCfg, _, ferr := config.Load(fileCfgPath)
	if ferr != nil {
		t.Fatalf("load file-mode config: %v", ferr)
	}
	fileTable, terr := storeProjectTable(fileCfg)
	if terr != nil {
		t.Fatalf("file mode must not need the server: %v", terr)
	}
	if _, ok := fileTable.projectConfigs()["own"]; !ok {
		t.Fatalf("file mode must keep the file's projects, got %v", fileTable.projectConfigs())
	}
}

// TestProjectAddWritesThroughServerAPI: `project add` in store mode writes the project
// through the server's project API (PUT /v1/projects/{key}) and leaves the config file
// alone — a file write there is shadowed by the database, which is what the operator
// used to be told had "saved".
func TestProjectAddWritesThroughServerAPI(t *testing.T) {
	isolateConfigEnv(t)
	t.Setenv(config.EnvRunMode, "server")
	cfgPath := writeRawConfig(t, storeModeConfigBody)
	config.InputCfgFile = cfgPath
	t.Cleanup(func() { config.InputCfgFile = "" })

	var gotBody map[string]any
	var gotMethod, gotPath string
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/meta", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"projects":[]}`))
	})
	mux.HandleFunc("/v1/projects/", func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath = r.Method, r.URL.Path
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &gotBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"key":"svr","host_path":"` + strings.ReplaceAll(strings.TrimSpace(os.TempDir()), `\`, `\\`) + `"}`))
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	jobConnOpts.server = ts.URL
	t.Cleanup(func() { jobConnOpts.server = "" })

	host := t.TempDir()
	cmd := NewProjectCmd()
	addCmd := findSub(t, cmd, "add")
	c := gcli.NewCommand(addCmd.Name, addCmd.Desc, nil)
	if addCmd.Config != nil {
		addCmd.Config(c)
	}
	if a := c.Arg("key"); a != nil {
		a.WithValue("svr")
	}
	projectAddOpts.hostPath = host
	projectAddOpts.exchangeSubdir = ""
	projectAddOpts.resultSubdir = ""
	projectAddOpts.defaultAgent = "claude"
	projectAddOpts.allowAgents = gcli.Strings{"exec"}
	projectAddOpts.allowRunners = gcli.Strings{"local"}
	projectAddOpts.allowExec = true
	projectAddOpts.force = false

	var err error
	_ = captureOutput(t, func() { err = runProjectAdd(c, []string{"svr"}) })
	if err != nil {
		t.Fatalf("project add: %v", err)
	}
	if gotMethod != http.MethodPut || gotPath != "/v1/projects/svr" {
		t.Fatalf("want PUT /v1/projects/svr, got %s %s", gotMethod, gotPath)
	}
	if gotBody["host_path"] != host {
		t.Errorf("host_path sent = %v, want %q", gotBody["host_path"], host)
	}
	if gotBody["allow_exec"] != true {
		t.Errorf("allow_exec sent = %v, want true", gotBody["allow_exec"])
	}

	// The config file keeps no project: the registry lives in the database now.
	cfg, _, cerr := config.Load(cfgPath)
	if cerr != nil {
		t.Fatalf("reload config: %v", cerr)
	}
	if _, ok := cfg.Projects["svr"]; ok {
		t.Fatal("store mode must not write the project into the config file")
	}

	// A field the project write API does not carry is refused, not silently dropped.
	projectAddOpts.exchangeSubdir = "custom-exchange"
	err = runProjectAdd(c, []string{"svr"})
	if err == nil || !strings.Contains(err.Error(), "exchange_subdir") {
		t.Fatalf("exchange_subdir in store mode must be refused, got: %v", err)
	}
	projectAddOpts.exchangeSubdir = ""
	projectAddOpts.resultSubdir = "custom-result"
	err = runProjectAdd(c, []string{"svr"})
	if err == nil || !strings.Contains(err.Error(), "result_subdir") {
		t.Fatalf("result_subdir in store mode must be refused, got: %v", err)
	}
}

// TestProjectAddStoreModeAcceptsFlagDefaults: the exchange/result subdir flags carry
// defaults, so a plain `project add demo --host-path /x` reaches the store path with both
// set. Those defaults are not a request for a value the write API cannot carry; refusing
// them made the command unusable on every fresh store deployment.
func TestProjectAddStoreModeAcceptsFlagDefaults(t *testing.T) {
	isolateConfigEnv(t)
	t.Setenv(config.EnvRunMode, "server")
	cfgPath := writeRawConfig(t, storeModeConfigBody)
	config.InputCfgFile = cfgPath
	t.Cleanup(func() { config.InputCfgFile = "" })

	var gotMethod string
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/meta", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"projects":[]}`))
	})
	mux.HandleFunc("/v1/projects/", func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"key":"demo","host_path":"/x"}`))
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	jobConnOpts.server = ts.URL
	t.Cleanup(func() { jobConnOpts.server = "" })

	addCmd := findSub(t, NewProjectCmd(), "add")
	c := gcli.NewCommand(addCmd.Name, addCmd.Desc, nil)
	addCmd.Config(c)
	c.Arg("key").WithValue("demo")
	projectAddOpts.hostPath = t.TempDir()
	// What the flag parser leaves in the options when --exchange-subdir / --result-subdir
	// are not typed: the registered defaults.
	projectAddOpts.exchangeSubdir = projectAddDefaultExchangeSubdir
	projectAddOpts.resultSubdir = projectAddDefaultResultSubdir
	projectAddOpts.defaultAgent, projectAddOpts.allowAgents, projectAddOpts.allowRunners = "", nil, nil
	projectAddOpts.allowExec, projectAddOpts.force = false, false

	var err error
	_ = captureOutput(t, func() { err = runProjectAdd(c, []string{"demo"}) })
	if err != nil {
		t.Fatalf("project add with the flag defaults: %v", err)
	}
	if gotMethod != http.MethodPut {
		t.Fatalf("the project was not written through the server API (method=%q)", gotMethod)
	}
}
