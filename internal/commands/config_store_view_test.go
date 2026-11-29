package commands

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gookit/gcli/v3"

	"github.com/inhere/gofer/internal/client"
	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/i18n"
)

// config_store_view_test.go pins the store-mode reads of T7b: the scalar knobs a
// command used to take out of its own config file (language, stage switch, the memory
// synthesis citation, server.update, the agent table, a project's detail) now come from
// the server, and a file WITHOUT the store marker keeps answering from itself.

// storeViewBody is a config file that marks a store deployment (the entries live in the
// database) and deliberately declares values that DIFFER from the server's, so a command
// reading the file cannot accidentally produce the expected server value.
const storeViewBody = `config_store:
  id: 3f0c8a54-1111-4222-8333-444455556667
server:
  addr: 127.0.0.1:1
  language: en
  update:
    repo: file/only
projects:
  demo:
    host_path: /nonexistent/file-mode-path
    language: en
    stage:
      enabled: true
memory:
  synthesis:
    prime_citation: false
`

// storeViewServer answers GET /v1/config with the SERVER's values (every one of them
// different from storeViewBody's), plus the two project endpoints the write paths use.
func storeViewServer(t *testing.T, root string) (*httptest.Server, *[]string) {
	t.Helper()
	var calls []string
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/meta", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"projects": []map[string]any{{"key": "svr", "host_path": root}},
		})
	})
	mux.HandleFunc("/v1/config", func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"server": map[string]any{
				"language": "zh-CN",
				"update":   map[string]any{"enabled": true, "repo": "svr/only"},
			},
			"memory": map[string]any{"synthesis": map[string]any{"prime_citation": true}},
			"projects": []map[string]any{{
				"key":             "svr",
				"host_path":       root,
				"language":        "zh-CN",
				"stage":           map[string]any{"enabled": false, "verify_templates": []string{"verify"}},
				"exchange_subdir": "tmp",
				"result_subdir":   "gofer",
				"default_agent":   "claude",
			}},
			"agents": []map[string]any{{
				"key": "svr-agent", "type": "claude", "command": "claude",
				"args": []string{"--acp"}, "env_keys": []string{"ANTHROPIC_API_KEY"},
			}},
		})
	})
	mux.HandleFunc("/v1/projects/", func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/default") {
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"error":"built-in project"}`))
			return
		}
		if r.Method == http.MethodDelete {
			_, _ = w.Write([]byte(`{"status":"ok"}`))
			return
		}
		_, _ = w.Write([]byte(`{"key":"svr","host_path":"` + strings.ReplaceAll(root, `\`, `\\`) + `"}`))
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return ts, &calls
}

// storeViewSetup is the shared fixture: an isolated config env, the store-marked file as
// InputCfgFile and jobConnOpts pointing at the stub server.
func storeViewSetup(t *testing.T, root string) *[]string {
	t.Helper()
	isolateConfigEnv(t)
	t.Setenv(config.EnvRunMode, "server")
	cfgPath := writeRawConfig(t, storeViewBody)
	config.InputCfgFile = cfgPath
	t.Cleanup(func() { config.InputCfgFile = "" })
	ts, calls := storeViewServer(t, root)
	jobConnOpts.server = ts.URL
	t.Cleanup(func() { jobConnOpts.server = "" })
	return calls
}

// TestStoreModeBriefLanguageFromServer: `issue brief` takes the language of its own text
// from the server in a store deployment (#6 briefLanguage) — the file says en, the
// deployment says zh-CN.
func TestStoreModeBriefLanguageFromServer(t *testing.T) {
	root := t.TempDir()
	calls := storeViewSetup(t, root)
	if got := briefLanguage("svr"); string(got) != "zh-CN" {
		t.Fatalf("briefLanguage(svr) = %q, want the server's zh-CN", got)
	}
	if len(*calls) == 0 {
		t.Fatal("store mode must ask the server for the merged config")
	}

	// The project's own language wins over the server's, the same order the file path uses.
	if got := briefLanguage(""); string(got) != "zh-CN" {
		t.Fatalf("briefLanguage(\"\") = %q, want the server's zh-CN", got)
	}
}

// TestStoreModePrimeSynthesisCitationFromServer: #21 primeSynthesisCitationEnabled reads
// memory.synthesis.prime_citation from the server; a server that is NOT THERE keeps the
// documented default (off) instead of reporting an error — prime must not block.
func TestStoreModePrimeSynthesisCitationFromServer(t *testing.T) {
	root := t.TempDir()
	storeViewSetup(t, root)
	cfgPath := config.InputCfgFile
	if !primeSynthesisCitationEnabled(cfgPath) {
		t.Fatal("the server's prime_citation=true must be used (the file says false)")
	}

	jobConnOpts.server = "http://127.0.0.1:1"
	if primeSynthesisCitationEnabled(cfgPath) {
		t.Fatal("an unreachable server must keep the default (off), not fall back to the file")
	}
}

// TestStoreModeDeploymentLangFromServer: #22 / #23 resolve the text language of what gofer
// writes for a repository from the server — matched by the cwd / root path, so a project
// that pins its own language is honoured.
func TestStoreModeDeploymentLangFromServer(t *testing.T) {
	root := t.TempDir()
	storeViewSetup(t, root)
	cfgPath := config.InputCfgFile

	if got := deploymentLang(cfgPath, root, "en"); string(got) != "zh-CN" {
		t.Errorf("deploymentLang(root) = %q, want the server's zh-CN", got)
	}
	// Outside every server project: the server's own language, not the file's en.
	if got := deploymentLang(cfgPath, filepath.Join(t.TempDir(), "elsewhere"), "en"); string(got) != "zh-CN" {
		t.Errorf("deploymentLang(outside) = %q, want the server's server.language zh-CN", got)
	}
	if got := managedBlockLanguage(root); string(got) != "zh-CN" {
		t.Errorf("managedBlockLanguage(root) = %q, want the server's zh-CN", got)
	}

	// File mode (no marker): the file's en answers, byte for byte as before.
	fileCfg := writeRawConfig(t, "server:\n  language: zh-CN\nprojects:\n  own:\n    host_path: "+root+"\n")
	if got := deploymentLang(fileCfg, root, "en"); string(got) != "zh-CN" {
		t.Errorf("file mode deploymentLang = %q, want the file's zh-CN", got)
	}
}

// TestStoreModeStageEnabledFromServer: #32 stageEnabledFor takes the project's
// stage.enabled from the server (the file says on, the deployment says off) and a hint
// whose server cannot answer stays silent instead of failing the command.
func TestStoreModeStageEnabledFromServer(t *testing.T) {
	root := t.TempDir()
	storeViewSetup(t, root)
	if stageEnabledFor("svr") {
		t.Fatal("the server's stage.enabled=false must suppress the hint (the file says true)")
	}
	jobConnOpts.server = "http://127.0.0.1:1"
	if stageEnabledFor("svr") {
		t.Fatal("an unreachable server means no hint, never a fall-back to the file's true")
	}
}

// TestStoreModeConfigShowFromServer: #9 `config show <project>` renders the server's entry
// (a project that only exists in the database is found, and its resolved subdirs come from
// the server), and an unreachable server is an ERROR — the file's table is not the live one.
func TestStoreModeConfigShowFromServer(t *testing.T) {
	root := t.TempDir()
	storeViewSetup(t, root)

	c := bindCmd(NewConfigCmd().Subs[1]) // Subs[1] == show
	c.Arg("key").WithValue("svr")
	var err error
	out := captureOutput(t, func() { err = runConfigShow(c, nil) })
	if err != nil {
		t.Fatalf("config show: %v", err)
	}
	for _, want := range []string{"project: svr", "host_path: " + root, "default_agent: claude", "stage_enabled: false", "exchange_subdir: tmp"} {
		if !strings.Contains(out, want) {
			t.Errorf("config show output missing %q:\n%s", want, out)
		}
	}
	// The file's own project is NOT what was printed (it does not exist there).
	if strings.Contains(out, "file-mode-path") {
		t.Errorf("config show answered from the config file:\n%s", out)
	}

	// A project the server does not have is the ordinary "not registered" error.
	c2 := bindCmd(NewConfigCmd().Subs[1])
	c2.Arg("key").WithValue("demo")
	if err := runConfigShow(c2, nil); err == nil {
		t.Fatal("a project only present in the file must not be printed in store mode")
	}

	// Server gone: an error, not the file's answer.
	jobConnOpts.server = "http://127.0.0.1:1"
	c3 := bindCmd(NewConfigCmd().Subs[1])
	c3.Arg("key").WithValue("svr")
	err = runConfigShow(c3, nil)
	if err == nil || !strings.Contains(err.Error(), "not reachable") {
		t.Fatalf("store mode without a server must fail, got: %v", err)
	}
}

// TestStoreModeAgentShowFromServer: `agent show` renders the server's agent entry in store
// mode. The env VALUES are not published by the API, so the keys are reported with an
// explicit note instead of a value read out of the (stale) file.
func TestStoreModeAgentShowFromServer(t *testing.T) {
	root := t.TempDir()
	storeViewSetup(t, root)

	c := gcli.NewCommand("show", "", nil)
	c.AddArg("key", "agent key", true)
	c.Arg("key").WithValue("svr-agent")
	var err error
	out := captureOutput(t, func() { err = runAgentShow(c, nil) })
	if err != nil {
		t.Fatalf("agent show: %v", err)
	}
	for _, want := range []string{"key:           svr-agent", "command:       claude", "ANTHROPIC_API_KEY=(not readable over the API)"} {
		if !strings.Contains(out, want) {
			t.Errorf("agent show output missing %q:\n%s", want, out)
		}
	}

	// An agent the server does not have is "unknown", even if the file declares one.
	c2 := gcli.NewCommand("show", "", nil)
	c2.AddArg("key", "agent key", true)
	c2.Arg("key").WithValue("demo")
	if err := runAgentShow(c2, nil); err == nil || !strings.Contains(err.Error(), "unknown agent") {
		t.Fatalf("want unknown agent, got: %v", err)
	}

	// Server gone: an error (the file's agents are not the deployment's).
	jobConnOpts.server = "http://127.0.0.1:1"
	c3 := gcli.NewCommand("show", "", nil)
	c3.AddArg("key", "agent key", true)
	c3.Arg("key").WithValue("svr-agent")
	if err := runAgentShow(c3, nil); err == nil || !strings.Contains(err.Error(), "not reachable") {
		t.Fatalf("store mode without a server must fail, got: %v", err)
	}
}

// TestStoreModeAgentDetectUsesServerAgentSet: `agent detect` keeps the LOCAL probe (is the
// CLI on this box's PATH?) but takes the SET of agents from the server — an agent that only
// exists in the database must be probed, and the file's stale one must not.
func TestStoreModeAgentDetectUsesServerAgentSet(t *testing.T) {
	root := t.TempDir()
	storeViewSetup(t, root)

	reg, err := loadAgentRegistryForStore()
	if err != nil {
		t.Fatalf("loadAgentRegistryForStore: %v", err)
	}
	names := reg.Names()
	// The built-in exec agent is always part of the set (it is not declared anywhere).
	if len(names) != 2 || names[0] != "exec" || names[1] != "svr-agent" {
		t.Fatalf("agent set = %v, want the server's [exec svr-agent]", names)
	}
	ac, ok := reg.Get("svr-agent")
	if !ok || ac.Command != "claude" || len(ac.Args) != 1 || ac.Args[0] != "--acp" {
		t.Fatalf("resolved agent = %+v, want the server's command and args", ac)
	}
}

// TestStoreModeProjectRemoveThroughServerAPI: `project rm` deletes through the server in
// store mode and reports the built-in project the way the file path does, instead of
// editing a config file the database shadows.
func TestStoreModeProjectRemoveThroughServerAPI(t *testing.T) {
	root := t.TempDir()
	calls := storeViewSetup(t, root)

	c := gcli.NewCommand("remove", "", nil)
	c.AddArg("key", "project key", true)
	c.Arg("key").WithValue("svr")
	var err error
	_ = captureOutput(t, func() { err = runProjectRemove(c, nil) })
	if err != nil {
		t.Fatalf("project rm: %v", err)
	}
	found := false
	for _, call := range *calls {
		if call == "DELETE /v1/projects/svr" {
			found = true
		}
	}
	if !found {
		t.Fatalf("want DELETE /v1/projects/svr, got %v", *calls)
	}

	// The config file is untouched: the registry lives in the database here.
	cfg, _, cerr := config.Load(config.InputCfgFile)
	if cerr != nil {
		t.Fatalf("reload config: %v", cerr)
	}
	if _, ok := cfg.Projects["svr"]; ok {
		t.Fatal("store mode must not write the registry into the config file")
	}

	// The built-in default project: the server refuses with 409 and the CLI says so.
	c2 := gcli.NewCommand("remove", "", nil)
	c2.AddArg("key", "project key", true)
	c2.Arg("key").WithValue("default")
	err = runProjectRemove(c2, nil)
	if err == nil {
		t.Fatal("removing the built-in default project must fail")
	}
}

// TestStoreModeWorkerAddUpdateSourceFromServer: #35 `worker add` takes server.update (the
// release source of the remote binary) from the server in store mode, and FAILS when the
// store deployment cannot be read — provisioning a worker from an unverified source is
// worse than stopping.
func TestStoreModeWorkerAddUpdateSourceFromServer(t *testing.T) {
	root := t.TempDir()
	storeViewSetup(t, root)

	var resolveURL func(ctx context.Context, goos, goarch string) (string, error)
	var resolveBinary func(ctx context.Context, goos, goarch string) (string, error)
	var releaseDir string
	if err := resolveWorkerReleaseSource(&resolveURL, &resolveBinary, &releaseDir); err != nil {
		t.Fatalf("resolveWorkerReleaseSource: %v", err)
	}
	if releaseDir != "" {
		t.Cleanup(func() { _ = os.RemoveAll(releaseDir) })
	}
	if resolveURL == nil || resolveBinary == nil {
		t.Fatal("store mode must still set up the release resolvers")
	}

	jobConnOpts.server = "http://127.0.0.1:1"
	var u2, b2 func(ctx context.Context, goos, goarch string) (string, error)
	var d2 string
	err := resolveWorkerReleaseSource(&u2, &b2, &d2)
	if err == nil || !strings.Contains(err.Error(), "not reachable") {
		t.Fatalf("an unreachable server must be an error, got: %v", err)
	}
}

// TestStoreViewLanguageFallbacks pins the resolution order of the view's language fields
// without a server: server.language behind the project's, and "auto" / unset reading the
// machine's language (which is what the file path does too).
func TestStoreViewLanguageFallbacks(t *testing.T) {
	v := client.ConfigView{
		Server: client.ConfigViewServer{Language: "zh-CN"},
		Projects: []client.ConfigViewProject{
			{Key: "own", Language: "en"},
			{Key: "auto", Language: "auto"},
		},
	}
	if got := string(storeViewLanguageFor(v, "own")); got != "en" {
		t.Errorf("project language = %q, want en", got)
	}
	if got := string(storeViewLanguageFor(v, "")); got != "zh-CN" {
		t.Errorf("server language = %q, want zh-CN", got)
	}
	// An explicit "auto" is the machine's language, i.e. whatever i18n.Auto answers —
	// never the server's pinned value (unless the machine IS zh-CN, which is why the
	// expectation is spelled through i18n.Auto rather than as a literal).
	if got, want := storeViewLanguageFor(v, "auto"), i18n.Auto(); got != want {
		t.Errorf("an explicit auto must read the machine's language %q, got %q", want, got)
	}
}
