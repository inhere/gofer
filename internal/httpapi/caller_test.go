package httpapi

import (
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/inhere/gofer/internal/agent"
	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/job"
	"github.com/inhere/gofer/internal/job/workflow"
	"github.com/inhere/gofer/internal/jobstore/jobstoretest"
	"github.com/inhere/gofer/internal/project"
	"github.com/inhere/gofer/internal/runner"
	localrunner "github.com/inhere/gofer/internal/runner/local"
)

// waitDoneTok polls GET /v1/jobs/{id} with an explicit bearer token (the shared
// waitDone hardcodes testToken, which the caller-scoped servers do not accept).
func waitDoneTok(t *testing.T, s *Server, id, token string) job.JobResult {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		resp := do(t, s, http.MethodGet, "/v1/jobs/"+id, token, nil)
		var jr job.JobResult
		decode(t, resp, &jr)
		switch jr.Status {
		case job.StatusDone, job.StatusFailed, job.StatusCancelled, job.StatusTimeout:
			// Terminal status is visible before finish has run its tail (persist,
			// credential revoke): a caller that seeds a job credential next must not
			// race that revoke (gofer-6l5p, G051).
			s.jobs.Wait(id)
			return jr
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("job %s did not reach terminal state in time", id)
	return job.JobResult{}
}

// newTestServerCfg builds a Server from an explicit ServerConfig (so tests can
// exercise the multi-caller Callers set), wiring the same single "self" project
// as newTestServer. The effective legacy token is sc.Token.
func newTestServerCfg(t *testing.T, sc config.ServerConfig) *Server {
	t.Helper()
	return newTestServerCfgWith(t, sc, nil)
}

// newTestServerCfgWith is newTestServerCfg with a last chance to adjust the fixture config before
// the registries are built from it. The reverse-case harness of the job domain's comment route needs
// an agent a mention can really dispatch (a comment only starts an agent its project allows), and
// adding one to every fixture would change what the other tests see.
func newTestServerCfgWith(t *testing.T, sc config.ServerConfig, adjust func(cfg *config.Config)) *Server {
	t.Helper()
	root := t.TempDir()
	cfg := &config.Config{
		Server:  sc,
		Storage: config.StorageConfig{Root: root},
		Projects: map[string]config.ProjectConfig{
			"self": {
				HostPath:       root,
				AllowedAgents:  []string{"exec"},
				AllowedRunners: []string{"local"},
				AllowExec:      true,
			},
		},
	}
	if adjust != nil {
		adjust(cfg)
	}
	projects := project.NewRegistry(cfg, "")
	agents := agent.NewRegistry(cfg)
	runners := map[string]runner.Runner{localrunner.Name: localrunner.New()}
	st, err := jobstoretest.Open(t, filepath.Join(root, "gofer.db"))
	if err != nil {
		t.Fatalf("open jobstore: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	applyLegacyCaps(t, st, &cfg.Server)
	jobs := drainOnCleanup(t, job.NewService(cfg, projects, agents, runners, st, nil))
	jobsEng := workflow.NewEngine(jobs)
	jobs.SetWorkflow(jobsEng)
	return New(&cfg.Server, sc.Token, sc.AllowEmptyToken, jobs, jobsEng, projects, agents, nil, nil, nil, nil)
}

// createJob posts a job with the given bearer token and returns the decoded
// JobResult plus the HTTP status.
func createJob(t *testing.T, s *Server, token string) (job.JobResult, int) {
	t.Helper()
	resp := do(t, s, http.MethodPost, "/v1/jobs", token, job.JobRequest{
		ProjectKey: "self", Agent: "exec", Runner: "local",
		Cmd: []string{"go", "version"}, Cwd: ".", TimeoutSec: 30,
	})
	var created job.JobResult
	if resp.StatusCode == http.StatusOK {
		decode(t, resp, &created)
	} else {
		resp.Body.Close()
	}
	return created, resp.StatusCode
}

// TestUnknownTokenRejected: an unrelated token is 401 (multi-caller path).
func TestUnknownTokenRejected(t *testing.T) {
	t.Parallel()
	s := newTestServerCfg(t, config.ServerConfig{
		Callers: []config.CallerConfig{{ID: "alice", Token: "tok-alice"}},
	})
	resp := do(t, s, http.MethodGet, "/v1/projects", "tok-bogus", nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status=%d, want 401 for unknown token", resp.StatusCode)
	}
}

// TestCallerStampedFromToken: a configured caller's token authenticates and the
// created job carries THAT caller id (server-stamped, not client-supplied).
func TestCallerStampedFromToken(t *testing.T) {
	t.Parallel()
	s := newTestServerCfg(t, config.ServerConfig{
		Callers: []config.CallerConfig{{ID: "alice", Token: "tok-alice"}},
	})
	created, status := createJob(t, s, "tok-alice")
	if status != http.StatusOK {
		t.Fatalf("create status=%d, want 200", status)
	}
	if created.CallerID != "alice" {
		t.Fatalf("job caller_id=%q, want alice", created.CallerID)
	}
	final := waitDoneTok(t, s, created.ID, "tok-alice")
	if final.CallerID != "alice" {
		t.Fatalf("persisted caller_id=%q, want alice", final.CallerID)
	}
}

// TestCallerIDNotSpoofable: a client-supplied caller_id in the body is
// overwritten by the authenticated identity.
func TestCallerIDNotSpoofable(t *testing.T) {
	t.Parallel()
	s := newTestServerCfg(t, config.ServerConfig{
		Callers: []config.CallerConfig{{ID: "alice", Token: "tok-alice"}},
	})
	resp := do(t, s, http.MethodPost, "/v1/jobs", "tok-alice", job.JobRequest{
		ProjectKey: "self", Agent: "exec", Runner: "local",
		Cmd: []string{"go", "version"}, Cwd: ".", TimeoutSec: 30,
		CallerID: "attacker",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("create status=%d, want 200", resp.StatusCode)
	}
	var created job.JobResult
	decode(t, resp, &created)
	if created.CallerID != "alice" {
		t.Fatalf("caller_id=%q, want alice (client value must be overridden)", created.CallerID)
	}
	final, ok := s.jobs.Wait(created.ID)
	if !ok {
		t.Fatalf("Wait: job %s not found", created.ID)
	}
	if final.CallerID != "alice" {
		t.Fatalf("persisted caller_id=%q, want alice", final.CallerID)
	}
}

// TestMultiCallerEachAuthenticates: two callers each authenticate with their own
// token and their jobs carry the right id; each token rejects the other's job
// only insofar as identity is concerned (both are valid callers).
func TestMultiCallerEachAuthenticates(t *testing.T) {
	t.Parallel()
	s := newTestServerCfg(t, config.ServerConfig{
		Callers: []config.CallerConfig{
			{ID: "alice", Token: "tok-alice"},
			{ID: "bob", Token: "tok-bob"},
		},
	})

	a, st := createJob(t, s, "tok-alice")
	if st != http.StatusOK || a.CallerID != "alice" {
		t.Fatalf("alice: status=%d caller=%q", st, a.CallerID)
	}
	b, st := createJob(t, s, "tok-bob")
	if st != http.StatusOK || b.CallerID != "bob" {
		t.Fatalf("bob: status=%d caller=%q", st, b.CallerID)
	}

	// Filter by caller via the list endpoint.
	waitDoneTok(t, s, a.ID, "tok-alice")
	waitDoneTok(t, s, b.ID, "tok-bob")
	resp := do(t, s, http.MethodGet, "/v1/jobs?caller=alice", "tok-alice", nil)
	var body struct {
		Jobs []job.JobResult `json:"jobs"`
	}
	decode(t, resp, &body)
	if len(body.Jobs) != 1 || body.Jobs[0].CallerID != "alice" {
		t.Fatalf("caller filter returned %+v, want only alice's job", body.Jobs)
	}
}

// TestConstantTimePathRejectsEqualLengthWrongToken: a wrong token of the SAME
// length as a valid one is still rejected (constant-time compare path).
func TestConstantTimePathRejectsEqualLengthWrongToken(t *testing.T) {
	t.Parallel()
	s := newTestServerCfg(t, config.ServerConfig{
		Callers: []config.CallerConfig{{ID: "alice", Token: "abcdefgh"}},
	})
	// Same length (8), different bytes.
	resp := do(t, s, http.MethodGet, "/v1/projects", "abcdefgX", nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status=%d, want 401 for equal-length wrong token", resp.StatusCode)
	}
}

// TestLegacyTokenIsDefaultCaller: the legacy single Token still authenticates
// and stamps caller id "default" (back-compat).
func TestLegacyTokenIsDefaultCaller(t *testing.T) {
	t.Parallel()
	s := newTestServerCfg(t, config.ServerConfig{Token: "legacy-tok"})
	created, status := createJob(t, s, "legacy-tok")
	if status != http.StatusOK {
		t.Fatalf("create status=%d, want 200", status)
	}
	if created.CallerID != "default" {
		t.Fatalf("legacy token caller_id=%q, want default", created.CallerID)
	}
}

// A callers entry with the id "default" and no token only grants capabilities to the
// server token itself (caller "default"), so the operator keeps the existing token
// while agents get their own: with require_admin_capability on, the server token
// still passes the admin gate and the agent token is refused.
func TestTokenlessDefaultCallerGrantsServerTokenCapabilities(t *testing.T) {
	t.Parallel()
	s := newTestServerCfg(t, config.ServerConfig{
		Token: testToken,
		Callers: []config.CallerConfig{
			{ID: "default", CanAdmin: true},
			{ID: "agent-dev", Token: "tok-agent"},
		},
		Governance: config.GovernanceConfig{RequireAdminCapability: true},
	})
	// The admin gate runs first; past it, this server has no update checker (503).
	if resp := do(t, s, http.MethodPost, "/v1/update/apply", testToken, nil); resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("server token: status=%d, want 503 (past the admin gate)", resp.StatusCode)
	}
	if resp := do(t, s, http.MethodPost, "/v1/update/apply", "tok-agent", nil); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("agent token: status=%d, want 403", resp.StatusCode)
	}
	// gofer-dzv3: cancelling a waiting update is an administrator's too. Past the gate
	// there is nothing waiting (409); a job/non-admin caller is refused before that.
	if resp := do(t, s, http.MethodDelete, "/v1/update/apply", testToken, nil); resp.StatusCode != http.StatusConflict {
		t.Fatalf("server token cancel: status=%d, want 409 (past the admin gate)", resp.StatusCode)
	}
	if resp := do(t, s, http.MethodDelete, "/v1/update/apply", "tok-agent", nil); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("agent token cancel: status=%d, want 403", resp.StatusCode)
	}
	created, status := createJob(t, s, "tok-agent")
	if status != http.StatusOK || created.CallerID != "agent-dev" {
		t.Fatalf("agent submit: status=%d caller=%q", status, created.CallerID)
	}
	waitDoneTok(t, s, created.ID, "tok-agent")
}
