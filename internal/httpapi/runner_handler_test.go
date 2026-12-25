package httpapi

import (
	"encoding/json"
	"net/http"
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

// fakeProber is a static runnerProber for the /v1/runners handler tests.
type fakeProber struct{ results []runner.ProbeResult }

func (f fakeProber) Snapshot() []runner.ProbeResult { return f.results }

// fakeWorkers is a static workerRegistry keyed by worker_id.
type fakeWorkers map[string]WorkerStatus

func (f fakeWorkers) WorkerStatus(id string) (WorkerStatus, bool) { ws, ok := f[id]; return ws, ok }

// newRunnersServer builds a Server with a configured runner set + injected
// prober / workers, reusing the standard "self" project so auth fixtures match
// the rest of the suite. Either prober or workers may be nil to exercise the
// `unknown` fallbacks.
func newRunnersServer(t *testing.T, runnersCfg map[string]config.RunnerConfig, prober runnerProber, workers workerRegistry) *Server {
	t.Helper()
	root := t.TempDir()
	cfg := &config.Config{
		Server:  config.ServerConfig{Token: testToken, Workers: map[string]config.WorkerAuthConfig{"w1": {Token: "w-token"}}},
		Storage: config.StorageConfig{Root: root},
		Projects: map[string]config.ProjectConfig{
			"self": {HostPath: root, AllowedAgents: []string{"exec"}, AllowedRunners: []string{"local"}, AllowExec: true},
		},
		Runners: runnersCfg,
	}
	projects := project.NewRegistry(cfg, "")
	agents := agent.NewRegistry(cfg)
	runners := map[string]runner.Runner{localrunner.Name: localrunner.New()}
	jobs := drainOnCleanup(t, job.NewService(cfg, projects, agents, runners, openTestStore(t, root), nil))
	jobsEng := workflow.NewEngine(jobs)
	jobs.SetWorkflow(jobsEng)
	return New(&cfg.Server, testToken, false, jobs, jobsEng, projects, agents, nil, runnersCfg, prober, workers)
}

func TestWorkerViewAndProjectsExposePolicyState(t *testing.T) {
	t.Parallel()
	status := WorkerStatus{Connected: true, Projects: []string{"alpha"}, PolicyPending: true, PolicyRev: 7, AppliedRev: 6, PolicyRejected: []PolicyRejection{{Key: "bad", Reason: "path_outside_roots"}}, PolicyDegraded: []PolicyDegrade{{Key: "slow", Gate: "exec"}}}
	s := newRunnersServer(t, nil, nil, fakeWorkers{"w1": status})
	resp := do(t, s, http.MethodGet, "/v1/workers/w1", testToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("show status=%d", resp.StatusCode)
	}
	var got workerDetailView
	decode(t, resp, &got)
	if !got.Connected || got.Worker == nil || !got.Worker.PolicyPending || len(got.Worker.PolicyRejected) != 1 {
		t.Fatalf("worker detail=%+v", got)
	}
	resp = do(t, s, http.MethodGet, "/v1/workers/w1/projects", testToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("projects status=%d", resp.StatusCode)
	}
	var projects struct {
		Projects []string `json:"projects"`
	}
	decode(t, resp, &projects)
	if len(projects.Projects) != 1 || projects.Projects[0] != "alpha" {
		t.Fatalf("projects=%v", projects.Projects)
	}
}

// listRunners GETs /v1/runners and returns the decoded rows.
func listRunners(t *testing.T, s *Server) []runnerView {
	t.Helper()
	resp := do(t, s, http.MethodGet, "/v1/runners", testToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list runners status=%d, want 200", resp.StatusCode)
	}
	var body struct {
		Runners []runnerView `json:"runners"`
	}
	decode(t, resp, &body)
	return body.Runners
}

// byName indexes runner rows by name for assertions.
func byName(rows []runnerView) map[string]runnerView {
	m := make(map[string]runnerView, len(rows))
	for _, r := range rows {
		m[r.Name] = r
	}
	return m
}

func TestListRunnersRequiresAuth(t *testing.T) {
	t.Parallel()
	s := newRunnersServer(t, nil, nil, nil)
	resp := do(t, s, http.MethodGet, "/v1/runners", "", nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("no-bearer status=%d, want 401", resp.StatusCode)
	}
	resp = do(t, s, http.MethodGet, "/v1/runners", "wrong", nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("wrong-token status=%d, want 401", resp.StatusCode)
	}
}

// TestListRunnersOnlyLocal: with no configured runners the endpoint reports just
// the implicit local row (status up), as a non-nil array.
func TestListRunnersOnlyLocal(t *testing.T) {
	t.Parallel()
	s := newRunnersServer(t, nil, nil, nil)
	rows := listRunners(t, s)
	if len(rows) != 1 {
		t.Fatalf("want exactly the local row, got %d: %+v", len(rows), rows)
	}
	if rows[0].Name != "local" || rows[0].Type != "local" || rows[0].Status != "up" {
		t.Fatalf("local row wrong: %+v", rows[0])
	}
}

// TestListRunnersPeerHTTP: a peer-http runner with an up probe shows `up` + probe
// detail; one with a down probe shows `down` + error; one with no probe result
// (prober has no entry) shows `unknown`.
func TestListRunnersPeerHTTP(t *testing.T) {
	t.Parallel()
	runnersCfg := map[string]config.RunnerConfig{
		"peer-up":      {Type: "peer-http", BaseURL: "https://up.internal:8765"},
		"peer-down":    {Type: "peer-http", BaseURL: "https://down.internal:8765"},
		"peer-unknown": {Type: "peer-http", BaseURL: "https://unk.internal:8765"},
	}
	prober := fakeProber{results: []runner.ProbeResult{
		{Name: "peer-up", Up: true, CheckedAt: 1750300000000, LatencyMS: 12},
		{Name: "peer-down", Up: false, CheckedAt: 1750300000000, Err: "connection refused"},
	}}
	rows := byName(listRunners(t, newRunnersServer(t, runnersCfg, prober, nil)))

	up := rows["peer-up"]
	if up.Type != "peer-http" || up.Status != "up" || up.BaseURL == "" || up.Probe == nil || up.Probe.LatencyMS != 12 {
		t.Fatalf("peer-up row wrong: %+v / probe %+v", up, up.Probe)
	}
	down := rows["peer-down"]
	if down.Status != "down" || down.Probe == nil || down.Probe.Error == "" {
		t.Fatalf("peer-down row wrong: %+v / probe %+v", down, down.Probe)
	}
	unk := rows["peer-unknown"]
	if unk.Status != "unknown" || unk.Probe != nil {
		t.Fatalf("peer-unknown row wrong: %+v", unk)
	}
}

// TestListRunnersPeerHTTPNoProber: with a nil prober every peer-http row is
// `unknown` (no probing wired).
func TestListRunnersPeerHTTPNoProber(t *testing.T) {
	t.Parallel()
	runnersCfg := map[string]config.RunnerConfig{
		"peer-x": {Type: "peer-http", BaseURL: "https://x.internal:8765"},
	}
	rows := byName(listRunners(t, newRunnersServer(t, runnersCfg, nil, nil)))
	if rows["peer-x"].Status != "unknown" {
		t.Fatalf("nil prober should yield unknown, got %+v", rows["peer-x"])
	}
}

// TestListRunnersWorker: a connected worker shows `connected` + heartbeat
// age / in-flight / labels; an unknown/offline worker shows `disconnected`.
func TestListRunnersWorker(t *testing.T) {
	// Pin the clock so heartbeat_age_ms is deterministic.
	const now = int64(1750300005000)
	orig := nowMillis
	nowMillis = func() int64 { return now }
	defer func() { nowMillis = orig }()

	runnersCfg := map[string]config.RunnerConfig{
		"r-online":  {Type: "worker", WorkerID: "w-online"},
		"r-offline": {Type: "worker", WorkerID: "w-offline"},
	}
	workers := fakeWorkers{
		"w-online": {
			Connected:     true,
			LastHeartbeat: now - 1200,
			InFlight:      2,
			Labels:        []string{"gpu", "linux"},
			Projects:      []string{"proj-a"},
			Agents:        []string{"codex"},
		},
	}
	rows := byName(listRunners(t, newRunnersServer(t, runnersCfg, nil, workers)))

	on := rows["r-online"]
	if on.Type != "worker" || on.Status != "connected" || on.WorkerID != "w-online" || on.Worker == nil {
		t.Fatalf("online worker row wrong: %+v / worker %+v", on, on.Worker)
	}
	if on.Worker.HeartbeatAgeMS != 1200 || on.Worker.InFlight != 2 || len(on.Worker.Labels) != 2 {
		t.Fatalf("online worker detail wrong: %+v", on.Worker)
	}
	if len(on.Worker.Projects) != 1 || on.Worker.Projects[0] != "proj-a" ||
		len(on.Worker.Agents) != 1 || on.Worker.Agents[0] != "codex" {
		t.Fatalf("online worker projects/agents wrong: %+v", on.Worker)
	}
	off := rows["r-offline"]
	if off.Status != "disconnected" || off.Worker != nil {
		t.Fatalf("offline worker row wrong: %+v", off)
	}
}

// TestListRunnersWorkerAgentCapsAndNode (P4 T4.3): a connected worker row carries
// the typed agent_caps + node info in .worker, and the same caps surface uniformly
// on the runner row's .capabilities so the web can cascade project→agent.
func TestListRunnersWorkerAgentCapsAndNode(t *testing.T) {
	const now = int64(1750300005000)
	orig := nowMillis
	nowMillis = func() int64 { return now }
	defer func() { nowMillis = orig }()

	runnersCfg := map[string]config.RunnerConfig{
		"r-online": {Type: "worker", WorkerID: "w-online"},
	}
	workers := fakeWorkers{
		"w-online": {
			Connected:     true,
			LastHeartbeat: now - 500,
			InFlight:      1,
			Projects:      []string{"proj-a"},
			Agents:        []string{"exec", "claude"},
			AgentCaps: []AgentBrief{
				{Key: "exec", Type: "exec"},
				{Key: "claude", Type: "cli-agent", Interactive: true},
			},
			OS:              "linux",
			Arch:            "amd64",
			GoferVersion:    "v1.2.3",
			StartedAt:       1750299000,
			ProtocolVersion: 4,
		},
	}
	rows := byName(listRunners(t, newRunnersServer(t, runnersCfg, nil, workers)))
	on := rows["r-online"]
	if on.Worker == nil {
		t.Fatalf("online worker row missing worker detail: %+v", on)
	}
	if on.Worker.OS != "linux" || on.Worker.Arch != "amd64" ||
		on.Worker.GoferVersion != "v1.2.3" || on.Worker.StartedAt != 1750299000 {
		t.Fatalf("worker node info wrong: %+v", on.Worker)
	}
	// tools-edr: protocol_version must surface on the worker row so ops can spot a
	// too-old worker before a reload/policy push 409s.
	if on.Worker.ProtocolVersion != 4 {
		t.Fatalf("worker protocol_version wrong: %+v", on.Worker)
	}
	caps := map[string]AgentBrief{}
	for _, c := range on.Worker.AgentCaps {
		caps[c.Key] = c
	}
	if caps["claude"].Type != "cli-agent" || !caps["claude"].Interactive {
		t.Fatalf("worker agent_caps claude wrong: %+v", on.Worker.AgentCaps)
	}
	if caps["exec"].Type != "exec" || caps["exec"].Interactive {
		t.Fatalf("worker agent_caps exec wrong: %+v", on.Worker.AgentCaps)
	}
	if on.Capabilities == nil || len(on.Capabilities.AgentCaps) != 2 ||
		len(on.Capabilities.Projects) != 1 || on.Capabilities.Projects[0] != "proj-a" {
		t.Fatalf("worker row .capabilities should mirror worker caps: %+v", on.Capabilities)
	}
}

// TestListRunnersLocalCapabilities (P4 T4.3): the implicit local row carries
// synthesized capabilities — every configured project + the resolved agent set
// (built-in exec included) — so the web can cascade on local too.
func TestListRunnersLocalCapabilities(t *testing.T) {
	t.Parallel()
	rows := byName(listRunners(t, newRunnersServer(t, nil, nil, nil)))
	local := rows["local"]
	if local.Capabilities == nil {
		t.Fatalf("local row must carry synthesized capabilities: %+v", local)
	}
	if len(local.Capabilities.Projects) != 1 || local.Capabilities.Projects[0] != "self" {
		t.Fatalf("local capabilities projects wrong: %+v", local.Capabilities.Projects)
	}
	caps := map[string]AgentBrief{}
	for _, c := range local.Capabilities.AgentCaps {
		caps[c.Key] = c
	}
	if a, ok := caps["exec"]; !ok || a.Type != "exec" {
		t.Fatalf("local capabilities must include built-in exec with type exec: %+v", local.Capabilities.AgentCaps)
	}
	// tools-3sb: local row must fill available (not the always-null placeholder) —
	// same cache /v1/agents reads, so exec (built-in) reports true.
	if a := caps["exec"]; a.Available == nil || !*a.Available {
		t.Fatalf("local capabilities exec.available should be true, got: %+v", a)
	}
}

// TestListRunnersWorkerNoRegistry: with a nil workers registry every worker row
// is `unknown` (P3/registry not wired).
func TestListRunnersWorkerNoRegistry(t *testing.T) {
	t.Parallel()
	runnersCfg := map[string]config.RunnerConfig{
		"r-w": {Type: "worker", WorkerID: "w1"},
	}
	rows := byName(listRunners(t, newRunnersServer(t, runnersCfg, nil, nil)))
	if rows["r-w"].Status != "unknown" {
		t.Fatalf("nil registry should yield unknown, got %+v", rows["r-w"])
	}
}

// TestListRunnersLocalFirstAndStable: local is always first; the rest are sorted
// by name for a deterministic response regardless of config map order.
func TestListRunnersLocalFirstAndStable(t *testing.T) {
	t.Parallel()
	runnersCfg := map[string]config.RunnerConfig{
		"zeta":  {Type: "peer-http", BaseURL: "https://z:8765"},
		"alpha": {Type: "worker", WorkerID: "a"},
	}
	rows := listRunners(t, newRunnersServer(t, runnersCfg, nil, nil))
	if len(rows) != 3 || rows[0].Name != "local" {
		t.Fatalf("local must be first row: %+v", rows)
	}
	if rows[1].Name != "alpha" || rows[2].Name != "zeta" {
		t.Fatalf("non-local rows not name-sorted: %+v", rows)
	}
}

// TestWorkerViewSerializesSnakeCase: /v1/workers/{id} serialized WorkerStatus with
// Go field names (Connected, ProtocolVersion, ...) while the CLI decodes
// protocol_version / policy_rev, so `gofer worker show` printed v0 and rev 0 for a
// connected v13 worker with an applied policy.
func TestWorkerViewSerializesSnakeCase(t *testing.T) {
	t.Parallel()
	b, err := json.Marshal(WorkerStatus{Connected: true, ProtocolVersion: 13, PolicyRev: 2, AppliedRev: 2, GoferVersion: "0.88.0"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"connected":true`, `"protocol_version":13`, `"policy_rev":2`, `"applied_rev":2`, `"gofer_version":"0.88.0"`} {
		if !strings.Contains(string(b), want) {
			t.Fatalf("WorkerStatus JSON %s lacks %s", b, want)
		}
	}
}

// TestListRunnersExposeTools (CFG-16): the local row carries the server's own
// top-level tools in .capabilities, and a worker row carries the worker's reported
// tools in both .worker and .capabilities; GET /v1/workers/{id} serializes them too.
func TestListRunnersExposeTools(t *testing.T) {
	t.Parallel()
	runnersCfg := map[string]config.RunnerConfig{"r1": {Type: "worker", WorkerID: "w1"}}
	workerTools := []config.Tool{{Name: "ffmpeg", Desc: "transcoder"}, {Name: "sim", Bin: "/opt/sim"}}
	workers := fakeWorkers{"w1": {Connected: true, Tools: workerTools}}
	s := newRunnersServer(t, runnersCfg, nil, workers)
	s.projects.Config().Tools = []config.Tool{{Name: "docker", Desc: "containers"}}

	rows := byName(listRunners(t, s))
	local := rows["local"]
	if local.Capabilities == nil || len(local.Capabilities.Tools) != 1 || local.Capabilities.Tools[0].Name != "docker" {
		t.Fatalf("local row tools = %+v, want the server's declaration", local.Capabilities)
	}
	w := rows["r1"]
	if w.Worker == nil || len(w.Worker.Tools) != 2 || w.Worker.Tools[1].Bin != "/opt/sim" {
		t.Fatalf("worker row .worker.tools = %+v", w.Worker)
	}
	if w.Capabilities == nil || len(w.Capabilities.Tools) != 2 || w.Capabilities.Tools[0].Desc != "transcoder" {
		t.Fatalf("worker row .capabilities.tools = %+v", w.Capabilities)
	}

	resp := do(t, s, http.MethodGet, "/v1/workers/w1", testToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("worker view status=%d", resp.StatusCode)
	}
	var raw map[string]any
	decode(t, resp, &raw)
	tools, _ := raw["worker"].(map[string]any)["tools"].([]any)
	if len(tools) != 2 || tools[0].(map[string]any)["name"] != "ffmpeg" {
		t.Fatalf("GET /v1/workers/w1 tools = %v, want the snake_case list", raw["worker"])
	}
}
