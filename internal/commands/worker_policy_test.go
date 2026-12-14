package commands

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/inhere/gofer/internal/agent"
	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/core"
	"github.com/inhere/gofer/internal/worker"
	"github.com/inhere/gofer/internal/wsproto"
)

// policyWC builds a POLICY-mode worker config: one root mapping /srv → <hostRoot>, with
// the given guards. Projects intentionally stays empty (POLICY ignores local projects).
func policyWC(hostRoot string, guards config.WorkerGuards) *config.WorkerConfig {
	return &config.WorkerConfig{
		WorkerID:      "w1",
		ServerLink:    config.WorkerServerLink{URLs: []string{"ws://hub"}},
		Roots:         []config.WorkerRoot{{From: "/srv", To: hostRoot}},
		Guards:        guards,
		MaxConcurrent: 4,
		Labels:        []string{"linux"},
	}
}

// TestWorkerModeOf (verification 2): the (roots, projects) matrix maps to the three
// modes. This is the wall against a well-meaning implementer flipping the switch back
// to a protocol-version gate.
func TestWorkerModeOf(t *testing.T) {
	roots := []config.WorkerRoot{{From: "/srv", To: "/host"}}
	projs := map[string]config.ProjectConfig{"a": {HostPath: "/host/a"}}
	cases := []struct {
		name string
		wc   config.WorkerConfig
		want workerMode
	}{
		{"legacy: projects, no roots", config.WorkerConfig{Projects: projs}, modeLegacy},
		{"policy: roots (projects ignored)", config.WorkerConfig{Roots: roots, Projects: projs}, modePolicy},
		{"policy: roots only", config.WorkerConfig{Roots: roots}, modePolicy},
		{"empty: neither", config.WorkerConfig{}, modeEmpty},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := workerModeOf(&c.wc); got != c.want {
				t.Fatalf("workerModeOf = %d, want %d", got, c.want)
			}
		})
	}
}

// TestInitialWorkerConfigSource (verification 2): the startup config's project source
// per mode — LEGACY from wc.Projects, EMPTY none, POLICY none-without-cache.
func TestInitialWorkerConfigSource(t *testing.T) {
	t.Setenv(config.EnvConfigDir, t.TempDir())

	legacy := &config.WorkerConfig{WorkerID: "w1", Projects: map[string]config.ProjectConfig{"a": {HostPath: "/x/a"}, "b": {HostPath: "/x/b"}}}
	cfg, projs, ip := initialWorkerConfig(modeLegacy, legacy, "")
	if len(cfg.Projects) != 2 || ip != nil {
		t.Fatalf("legacy: cfg.Projects=%d ip=%v, want 2 local projects and no seed policy", len(cfg.Projects), ip)
	}
	if len(projs) != 2 {
		t.Fatalf("legacy advertised projects = %v, want the 2 local ones", projs)
	}

	pol := policyWC("/host", config.WorkerGuards{})
	cfg, projs, ip = initialWorkerConfig(modePolicy, pol, filepath.Join(t.TempDir(), "missing.json"))
	if len(cfg.Projects) != 0 || projs != nil || ip != nil {
		t.Fatalf("policy cold start (no cache): cfg.Projects=%d projs=%v ip=%v, want all empty", len(cfg.Projects), projs, ip)
	}

	empty := &config.WorkerConfig{WorkerID: "w1"}
	cfg, projs, _ = initialWorkerConfig(modeEmpty, empty, "")
	if len(cfg.Projects) != 0 || projs != nil {
		t.Fatalf("empty: cfg.Projects=%d projs=%v, want none", len(cfg.Projects), projs)
	}
}

// TestInitialWorkerConfigRecoversCache (verification 9, cache cold start): a POLICY
// worker cold-starting with a valid cache projects the cached policy at boot (so its
// projects survive a restart with an unreachable server) and seeds it as the LKG.
func TestInitialWorkerConfigRecoversCache(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(config.EnvConfigDir, dir)
	hostRoot := t.TempDir()
	cachePath := workerPolicyCachePath("w1")
	// A cache holding one project whose host_path maps under the worker's root.
	cached := wsproto.Policy{Rev: 12, Projects: []wsproto.PolicyProject{
		{Key: "svc", HostPath: "/srv/svc", AllowedAgents: []string{"claude"}},
	}}
	if err := worker.WritePolicyCacheFile(cachePath, "w1", &cached, 1); err != nil {
		t.Fatalf("seed cache: %v", err)
	}

	cfg, projs, ip := initialWorkerConfig(modePolicy, policyWC(hostRoot, config.WorkerGuards{}), cachePath)
	if ip == nil || ip.Rev != 12 {
		t.Fatalf("cold start must seed the cached policy as LKG, got %+v", ip)
	}
	if _, ok := cfg.Projects["svc"]; !ok {
		t.Fatalf("cold start must project the cached project, got %v", cfg.Projects)
	}
	if !slices.Contains(projs, "svc") {
		t.Fatalf("cold start advertised projects = %v, want svc", projs)
	}
	// MapRoot returns slash-normalized host paths (cross-platform logical form).
	if got := cfg.Projects["svc"].HostPath; got != filepath.ToSlash(filepath.Join(hostRoot, "svc")) {
		t.Fatalf("recovered host_path = %q, want it mapped under the root", got)
	}
}

// TestReloadSeamNoopKeepsRunningProjects (verification 9, LEGACY→roots→SIGHUP no-op):
// a POLICY-mode SIGHUP with no last-known-good (p == nil) must KEEP the running project
// set — never rebuild an empty config and ReloadWith it.
//
// Falsification: replace the no-op branch with `cfg,_ := worker.ProjectPolicy(wc, empty);
// cr.ReloadWith(cfg)`. The running projects are then wiped to zero and the assertion fails.
func TestReloadSeamNoopKeepsRunningProjects(t *testing.T) {
	t.Setenv(config.EnvConfigDir, t.TempDir())
	// A worker.yaml now in POLICY mode (roots added).
	path := filepath.Join(t.TempDir(), "worker.yaml")
	if err := os.WriteFile(path, []byte("worker_id: w1\nserver_link:\n  urls: [ws://hub]\nroots:\n  - {from: /srv, to: /host}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The RUNNING config still has the projects it had while LEGACY.
	active := &config.Config{Projects: map[string]config.ProjectConfig{
		"a": {HostPath: "/host/a", AllowedRunners: []string{"local"}},
		"b": {HostPath: "/host/b", AllowedRunners: []string{"local"}},
	}}
	config.ApplyDefaults(active)
	active.Storage.DBPath = filepath.Join(t.TempDir(), "w.db")
	det := &availabilityRecorder{inner: agent.NoopDetector{}}
	cr, err := core.Build(active, core.WithAgentDetector(det))
	if err != nil {
		t.Fatalf("core.Build: %v", err)
	}
	defer func() { _ = cr.Close() }()

	before := cr.Snapshot().Rev
	out, err := newWorkerReloadFn(cr, det, path, "w1")(nil) // SIGHUP, no LKG
	if err != nil {
		t.Fatalf("seam(nil): %v", err)
	}
	if got := cr.Snapshot().Rev; got != before {
		t.Fatalf("no-op SIGHUP must NOT ReloadWith (Rev changed %d→%d)", before, got)
	}
	if len(cr.Config().Projects) != 2 {
		t.Fatalf("no-op SIGHUP wiped the running projects: %v", keysOf(cr.Config().Projects))
	}
	if len(out.Caps.Projects) != 2 {
		t.Fatalf("no-op SIGHUP caps.Projects = %v, want the 2 running projects kept", out.Caps.Projects)
	}
}

// TestWorkerCapsPolicyProjects (verification 1/T5-F): POLICY caps report the PROJECTED
// cfg.Projects, LEGACY caps report the local wc.Projects.
func TestWorkerCapsPolicyProjects(t *testing.T) {
	wc := policyWC("/host", config.WorkerGuards{})
	cfg, _ := worker.ProjectPolicy(wc, wsproto.Policy{Rev: 1, Projects: []wsproto.PolicyProject{
		{Key: "svc", HostPath: "/srv/svc"},
	}})
	caps := workerCaps(wc, cfg, nil, mapKeys(cfg.Projects))
	if !slices.Contains(caps.Projects, "svc") || len(caps.Projects) != 1 {
		t.Fatalf("policy caps projects = %v, want [svc] from the projection", caps.Projects)
	}
}

func keysOf(m map[string]config.ProjectConfig) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// TestWorkerDefaultProjectIsNodeLocal pins the node-local `default` (design
// 2026-12-14-default-project-node-local-design.md) on the two sides that decide it:
//
//   - the projection ACCEPTS a pushed `default` whose host_path is outside every local
//     root, and points it at THIS node's workspace (before the change it was rejected
//     with path_outside_roots and the worker fell back to its injected `default`);
//   - after core.ReloadWith the worker has exactly ONE `default` — the pushed one, not
//     the injected one; a policy WITHOUT `default` leaves the injected local project in
//     place, unchanged.
func TestWorkerDefaultProjectIsNodeLocal(t *testing.T) {
	t.Setenv(config.EnvConfigDir, t.TempDir())
	ws := t.TempDir()
	t.Setenv(config.EnvWorkspace, ws) // this node's workspace (WorkspaceDir(""))
	want := filepath.Clean(ws)

	wc := policyWC("/host", config.WorkerGuards{})
	// The server's default host_path is a path on the SERVER: no root covers it.
	pushed := wsproto.Policy{Rev: 1, Projects: []wsproto.PolicyProject{
		{Key: config.DefaultProjectKey, HostPath: "/home/server/.gofer/workspace", AllowedAgents: []string{"claude"}},
	}}
	cfg, rejected := worker.ProjectPolicy(wc, pushed)
	if len(rejected) != 0 {
		t.Fatalf("the node-local default must not be rejected: %v", rejected)
	}
	if got := cfg.Projects[config.DefaultProjectKey].HostPath; got != want {
		t.Fatalf("projected default host_path = %q, want this node's workspace %q", got, want)
	}
	if got := cfg.Projects[config.DefaultProjectKey].AllowedAgents; !slices.Equal(got, []string{"claude"}) {
		t.Fatalf("default allowed_agents = %v, want the pushed list (admission stays the server's)", got)
	}

	cr, err := core.Build(cfg, core.WithAgentDetector(agent.NoopDetector{}), core.WithBuiltinDefaultProject())
	if err != nil {
		t.Fatalf("core.Build: %v", err)
	}
	defer func() { _ = cr.Close() }()
	active := cr.Config()
	if len(active.Projects) != 1 {
		t.Fatalf("applied projects = %v, want only the pushed default", keysOf(active.Projects))
	}
	if active.IsInjectedProject(config.DefaultProjectKey) {
		t.Fatal("the applied default must be the PUSHED project, not the machine's injected one")
	}
	if got := active.Projects[config.DefaultProjectKey].HostPath; got != want {
		t.Fatalf("applied default host_path = %q, want %q", got, want)
	}

	// No default in the policy (the server does not push it here): the machine's own
	// injected default stays, marked as injected.
	cfg2, _ := worker.ProjectPolicy(wc, wsproto.Policy{Rev: 2, Projects: []wsproto.PolicyProject{{
		Key: "svc", HostPath: "/srv/svc",
	}}})
	cr2, err := core.Build(cfg2, core.WithAgentDetector(agent.NoopDetector{}), core.WithBuiltinDefaultProject())
	if err != nil {
		t.Fatalf("core.Build (no default pushed): %v", err)
	}
	defer func() { _ = cr2.Close() }()
	active2 := cr2.Config()
	if _, ok := active2.Projects["svc"]; !ok {
		t.Fatalf("applied projects = %v, want the projected svc", keysOf(active2.Projects))
	}
	if !active2.IsInjectedProject(config.DefaultProjectKey) {
		t.Fatalf("without a pushed default the machine's injected one must stay: %v", keysOf(active2.Projects))
	}
	if got := active2.Projects[config.DefaultProjectKey].HostPath; got != want {
		t.Fatalf("injected default host_path = %q, want %q", got, want)
	}
}
