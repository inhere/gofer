package httpapi

import (
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inhere/gofer/internal/agent"
	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/job"
	"github.com/inhere/gofer/internal/job/workflow"
	"github.com/inhere/gofer/internal/project"
	"github.com/inhere/gofer/internal/runner"
	localrunner "github.com/inhere/gofer/internal/runner/local"
)

// refusingApplier stands in for the store-mode project write seam: every write is refused
// the way config.CheckStoreWrite refuses a file-only field.
func refusingApplier(func(map[string]config.ProjectConfig) error) error {
	return fmt.Errorf("update project: %w", &config.WriteRefusal{Path: "projects.demo.allow_exec", Reason: "exec fields are read from the configuration file only"})
}

func newRefusingProjectServer(t *testing.T) *Server {
	t.Helper()
	root := t.TempDir()
	cfg := &config.Config{
		Server:   config.ServerConfig{Token: testToken},
		Storage:  config.StorageConfig{Root: filepath.Join(root, "store")},
		Projects: map[string]config.ProjectConfig{},
		Agents:   map[string]config.AgentConfig{"claude": {Type: "cli"}},
		Runners:  map[string]config.RunnerConfig{},
	}
	projects := project.NewRegistry(cfg, filepath.Join(root, "config.yaml"), project.WithProjectApplier(refusingApplier))
	agents := agent.NewRegistry(cfg)
	runners := map[string]runner.Runner{localrunner.Name: localrunner.New()}
	jobs := drainOnCleanup(t, job.NewService(cfg, projects, agents, runners, openTestStore(t, root), nil))
	eng := workflow.NewEngine(jobs)
	jobs.SetWorkflow(eng)
	return New(&cfg.Server, cfg.Server.Token, cfg.Server.AllowEmptyToken, jobs, eng, projects, agents, nil, cfg.Runners, nil, nil)
}

// A refused write (store mode: a file-only field) is the caller's error, not a server
// failure: PUT/POST/DELETE /v1/projects answer 400 and keep the refusal text.
func TestProjectWriteRefusalAnswers400(t *testing.T) {
	t.Parallel()
	s := newRefusingProjectServer(t)
	host := t.TempDir()
	cases := []struct {
		name, method, path string
		body               any
	}{
		{"update", http.MethodPut, "/v1/projects/demo", projectWriteReq{HostPath: strPtr(host), AllowExec: boolptr(true)}},
		{"create", http.MethodPost, "/v1/projects", projectWriteReq{Key: "demo", HostPath: strPtr(host), AllowExec: boolptr(true)}},
		{"delete", http.MethodDelete, "/v1/projects/demo", nil},
	}
	for _, tc := range cases {
		resp := do(t, s, tc.method, tc.path, testToken, tc.body)
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("%s: status=%d, want 400: %s", tc.name, resp.StatusCode, bodyText(t, resp))
		}
		var body errorBody
		decode(t, resp, &body)
		if !strings.Contains(body.Detail, "config write refused: projects.demo.allow_exec") {
			t.Fatalf("%s: detail=%q lost the refusal text", tc.name, body.Detail)
		}
	}
}

func TestWriteFailureStatus(t *testing.T) {
	t.Parallel()
	refusal := fmt.Errorf("wrapped: %w", &config.WriteRefusal{Path: "p", Reason: "r"})
	if got := writeFailureStatus(refusal); got != http.StatusBadRequest {
		t.Fatalf("refusal status=%d, want 400", got)
	}
	if got := writeFailureStatus(fmt.Errorf("disk full")); got != http.StatusInternalServerError {
		t.Fatalf("other status=%d, want 500", got)
	}
}
