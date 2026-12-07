package commands

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/inhere/gofer/internal/agent"
	"github.com/inhere/gofer/internal/authz"
	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/httpapi"
	"github.com/inhere/gofer/internal/job"
	"github.com/inhere/gofer/internal/job/workflow"
	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/project"
	"github.com/inhere/gofer/internal/rule"
	"github.com/inhere/gofer/internal/runner"
	localrunner "github.com/inhere/gofer/internal/runner/local"
	"github.com/inhere/gofer/internal/skill"
)

// libraryTestServer starts a real HTTP server over real skill and rule libraries (a temp
// library root plus a jobstore, the pair core.Build assembles) and returns its URL. The
// `agent skill` / `agent rule` commands only talk to a server (config-into-db D4), so the
// command tests need one.
func libraryTestServer(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	cfg := &config.Config{
		Storage:  config.StorageConfig{Root: filepath.Join(root, "store")},
		Projects: map[string]config.ProjectConfig{},
		Agents:   map[string]config.AgentConfig{},
		Runners:  map[string]config.RunnerConfig{},
	}
	st, err := jobstore.Open(filepath.Join(root, "gofer.db"))
	if err != nil {
		t.Fatalf("open jobstore: %v", err)
	}
	projects := project.NewRegistry(cfg, "")
	agents := agent.NewRegistry(cfg)
	runners := map[string]runner.Runner{localrunner.Name: localrunner.New()}
	jobs := job.NewService(cfg, projects, agents, runners, st, nil)
	eng := workflow.NewEngine(jobs)
	jobs.SetWorkflow(eng)
	if _, err := jobs.Meta().ApplyLegacyCapabilityGrants(authz.LegacyCapabilityGrants(&cfg.Server)); err != nil {
		t.Fatalf("convert the old capability keys: %v", err)
	}
	srv := httpapi.New(&cfg.Server, "", true, jobs, eng, projects, agents, nil, nil, nil, nil)
	skills, err := skill.NewStore(filepath.Join(root, "skills"), st, skill.DefaultLimits())
	if err != nil {
		t.Fatalf("new skill store: %v", err)
	}
	srv.SetSkills(skills)
	rules, err := rule.NewStore(filepath.Join(root, "rules"), st)
	if err != nil {
		t.Fatalf("new rule store: %v", err)
	}
	srv.SetRules(rules)
	ts := httptest.NewServer(srv.Handler())
	// Registered last, so it runs first: stop the server, drain the job service, then close the db.
	t.Cleanup(func() { _ = st.Close() })
	t.Cleanup(func() { _ = jobs.Drain(context.Background()) })
	t.Cleanup(ts.Close)
	return ts.URL
}

// TestAgentLibraryCommandsNeedServer: with no server answering, every `agent rule` and
// `agent skill` command fails with the server-not-reachable text and leaves no database
// behind (they used to open the metadata database directly).
func TestAgentLibraryCommandsNeedServer(t *testing.T) {
	isolateConfigEnv(t)
	t.Setenv(config.EnvRunMode, "server")
	cfgPath := writeRawConfig(t, "# gofer library CLI test\n")
	config.InputCfgFile = cfgPath
	t.Cleanup(func() { config.InputCfgFile = "" })

	for _, args := range [][]string{
		{"agent", "rule", "ls"},
		{"agent", "rule", "show", "x"},
		{"agent", "rule", "rm", "x"},
		{"agent", "skill", "ls"},
		{"agent", "skill", "show", "x"},
		{"agent", "skill", "rm", "x"},
	} {
		args = append(args, "-c", cfgPath, "--server", "http://127.0.0.1:1")
		var code int
		out := captureOutput(t, func() { code = NewApp("test").Run(args) })
		if code == 0 {
			t.Fatalf("%v must fail without a server, out=%s", args, out)
		}
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(cfgPath), config.DBFileName)); err == nil {
		t.Fatal("a failed library command must not create a database")
	}
}
