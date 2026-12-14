package worker

import (
	"reflect"
	"slices"
	"testing"

	"github.com/inhere/gofer/internal/config"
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

func boolPtr(b bool) *bool { return &b }

// TestProjectPolicyRejectsUnmappablePath (verification 8): a project whose host_path is
// outside every root is REJECTED, never admitted with an empty HostPath (which
// filepath.Abs would resolve to the process CWD).
//
// Falsification: make ProjectPolicy emit a ProjectConfig on a MapRoot miss. The rejected
// key then appears in cfg.Projects with HostPath=="" and the assertions below fail.
func TestProjectPolicyRejectsUnmappablePath(t *testing.T) {
	wc := policyWC("/host", config.WorkerGuards{})
	p := wsproto.Policy{Rev: 1, Projects: []wsproto.PolicyProject{
		{Key: "ok", HostPath: "/srv/ok"},
		{Key: "bad", HostPath: "/elsewhere/bad"}, // no root covers /elsewhere
	}}
	cfg, rejected := ProjectPolicy(wc, p)

	if _, ok := cfg.Projects["bad"]; ok {
		t.Fatalf("unmappable project must NOT be admitted: %v", cfg.Projects)
	}
	if _, ok := cfg.Projects["ok"]; !ok {
		t.Fatalf("mappable project must be admitted: %v", cfg.Projects)
	}
	foundReject := false
	for _, r := range rejected {
		if r.Key == "bad" && r.Reason == "path_outside_roots" {
			foundReject = true
		}
	}
	if !foundReject {
		t.Fatalf("rejected = %v, want {bad, path_outside_roots}", rejected)
	}
	for k, pc := range cfg.Projects {
		if pc.HostPath == "" {
			t.Fatalf("project %q has an empty HostPath (would resolve to the process CWD)", k)
		}
	}
}

// TestProjectPolicyWhitelistVerbatim (verification 13): allowed_agents is passed through
// EXACTLY — never intersected with the worker's installed agents (which would silently
// open all agents when the intersection is empty).
//
// Falsification: intersect AllowedAgents with cfg.Agents in ProjectPolicy. With codex not
// installed here, the list would drop my-codex (or empty out), and the verbatim assertion
// fails.
func TestProjectPolicyWhitelistVerbatim(t *testing.T) {
	wc := policyWC("/host", config.WorkerGuards{})
	p := wsproto.Policy{Rev: 1, Projects: []wsproto.PolicyProject{{
		Key: "svc", HostPath: "/srv/svc",
		AllowedAgents: []string{"claude", "my-codex"},
	}}}
	cfg, _ := ProjectPolicy(wc, p)
	got := cfg.Projects["svc"].AllowedAgents
	if !reflect.DeepEqual(got, []string{"claude", "my-codex"}) {
		t.Fatalf("allowed_agents = %v, want verbatim [claude my-codex] (no intersection)", got)
	}
}

// TestProjectPolicyH2Fields (verification 14): max_concurrent_jobs and capture_diff are
// projected verbatim — dropping them would silently mean unlimited concurrency / diff-on.
//
// Falsification: stop projecting MaxConcurrentJobs (→ 0 = unlimited) or CaptureDiff (→ nil
// = default-on); the assertions below fail.
func TestProjectPolicyH2Fields(t *testing.T) {
	wc := policyWC("/host", config.WorkerGuards{})
	p := wsproto.Policy{Rev: 1, Projects: []wsproto.PolicyProject{{
		Key: "svc", HostPath: "/srv/svc",
		MaxConcurrentJobs: 1,
		CaptureDiff:       boolPtr(false),
	}}}
	cfg, _ := ProjectPolicy(wc, p)
	pc := cfg.Projects["svc"]
	if pc.MaxConcurrentJobs != 1 {
		t.Fatalf("max_concurrent_jobs = %d, want 1 (dropping it means unlimited)", pc.MaxConcurrentJobs)
	}
	if pc.CaptureDiff == nil || *pc.CaptureDiff != false {
		t.Fatalf("capture_diff = %v, want explicit false (dropping it defaults diff on)", pc.CaptureDiff)
	}
}

func TestProjectPolicyUncommittedGuard(t *testing.T) {
	wc := policyWC("/host", config.WorkerGuards{})
	p := wsproto.Policy{Rev: 1, Projects: []wsproto.PolicyProject{{
		Key: "svc", HostPath: "/srv/svc", OnUncommitted: "resume",
		UncommittedIgnore: []string{"generated/*"},
	}}}
	cfg, _ := ProjectPolicy(wc, p)
	got := cfg.Projects["svc"]
	if got.OnUncommitted != "resume" || !reflect.DeepEqual(got.UncommittedIgnore, []string{"generated/*"}) {
		t.Fatalf("worker detection policy = %+v", got)
	}
	p.Projects[0].OnUncommitted = "off"
	cfg, _ = ProjectPolicy(wc, p)
	if cfg.Projects["svc"].OnUncommitted != "off" {
		t.Fatal("off must remain off on worker")
	}
}

// TestProjectPolicyGuardsOnlyTighten (verification 11): a worker guard set to false
// overrides a policy's allow_exec: true, and the interactive guard denies the project's
// interactive jobs even when the pushed policy asked for them. The
// exec-gated project is flagged in Degraded (diagnostic).
func TestProjectPolicyGuardsOnlyTighten(t *testing.T) {
	wc := policyWC("/host", config.WorkerGuards{AllowExec: boolPtr(false), AllowInteractive: boolPtr(false)})
	p := wsproto.Policy{Rev: 1, Projects: []wsproto.PolicyProject{{
		Key: "svc", HostPath: "/srv/svc",
		AllowExec:        true,
		AllowInteractive: boolPtr(true),
	}}}
	cfg, _ := ProjectPolicy(wc, p)
	pc := cfg.Projects["svc"]
	if pc.AllowExec {
		t.Fatal("worker allow_exec:false must override the policy's allow_exec:true")
	}
	if pc.AllowInteractive == nil || *pc.AllowInteractive || pc.IsInteractiveAllowed() {
		t.Fatalf("allow_interactive guard must deny the project, got %v", pc.AllowInteractive)
	}
	deg := DiagnosePolicy(cfg, p, wc, nil)
	if !slices.ContainsFunc(deg, func(d wsproto.AppliedDegrade) bool { return d.Key == "svc" && d.Gate == "exec" }) {
		t.Fatalf("degraded = %v, want an exec gate for svc", deg)
	}
}

// TestProjectPolicyAllowInteractiveSwitch pins the AGT-02 switch on the WORKER side:
// the pushed value is honoured verbatim (including an explicit false sitting next to a
// leftover narrowing list — the case a plain bool could not express, since "absent"
// must keep meaning "pre-AGT-02 server"), an absent switch falls back to the legacy
// list reading, and the worker's own guard can only tighten.
func TestProjectPolicyAllowInteractiveSwitch(t *testing.T) {
	cases := []struct {
		name   string
		guards config.WorkerGuards
		policy wsproto.PolicyProject
		want   bool
	}{
		{
			name:   "explicit true from the server",
			policy: wsproto.PolicyProject{Key: "svc", HostPath: "/srv/svc", AllowInteractive: boolPtr(true)},
			want:   true,
		},
		{
			name:   "explicit false from the server",
			policy: wsproto.PolicyProject{Key: "svc", HostPath: "/srv/svc", AllowInteractive: boolPtr(false)},
			want:   false,
		},
		{
			name:   "absent switch means denied",
			policy: wsproto.PolicyProject{Key: "svc", HostPath: "/srv/svc"},
			want:   false,
		},
		{
			name:   "worker guard tightens a pushed true",
			guards: config.WorkerGuards{AllowInteractive: boolPtr(false)},
			policy: wsproto.PolicyProject{Key: "svc", HostPath: "/srv/svc", AllowInteractive: boolPtr(true)},
			want:   false,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cfg, _ := ProjectPolicy(policyWC("/host", c.guards), wsproto.Policy{Rev: 1, Projects: []wsproto.PolicyProject{c.policy}})
			pc := cfg.Projects["svc"]
			if pc.AllowInteractive == nil {
				t.Fatalf("AllowInteractive = nil, want an explicit %v (the worker resolves the switch, it never re-derives)", c.want)
			}
			if *pc.AllowInteractive != c.want || pc.IsInteractiveAllowed() != c.want {
				t.Fatalf("AllowInteractive = %v / IsInteractiveAllowed() = %v, want %v", *pc.AllowInteractive, pc.IsInteractiveAllowed(), c.want)
			}
		})
	}
}

// TestProjectPolicyAdoptsServerTimeoutCeiling pins the bd h-aii-s9ck ceiling handoff:
// the policy's RESOLVED job-timeout ceiling lands on the worker's projected project, so
// the worker's own submit clamp cannot re-clamp a dispatched timeout that the server
// already admitted (a worker-local 1h default would silently truncate a raised ceiling).
// An absent value (pre-change server) stays 0 => the worker keeps its own config ceiling.
func TestProjectPolicyAdoptsServerTimeoutCeiling(t *testing.T) {
	cfg, _ := ProjectPolicy(policyWC("/host", config.WorkerGuards{}), wsproto.Policy{Rev: 1, Projects: []wsproto.PolicyProject{
		{Key: "svc", HostPath: "/srv/svc", MaxTimeoutSec: 7200},
		{Key: "old", HostPath: "/srv/old"},
	}})
	if got := cfg.Projects["svc"].MaxTimeoutSec; got != 7200 {
		t.Errorf("projected max_timeout_sec = %d, want 7200 (the server-admitted ceiling)", got)
	}
	if got := cfg.EffectiveMaxTimeoutSec("svc"); got != 7200 {
		t.Errorf("EffectiveMaxTimeoutSec(svc) = %d, want 7200 (the worker clamps to the same ceiling)", got)
	}
	if got := cfg.Projects["old"].MaxTimeoutSec; got != 0 {
		t.Errorf("pre-change policy ceiling = %d, want 0 (the worker falls back to its own config)", got)
	}
}

// TestProjectPolicyCompleteSnapshotReplace (verification 26): each projection is a
// COMPLETE snapshot — a shorter policy revokes the missing project, and an empty policy
// revokes everything. There is no merge that keeps a key the server dropped.
//
// Falsification: merge the projection into wc.Projects (or carry keys forward). The
// "B is gone" / "empty ⇒ zero" assertions then fail.
func TestProjectPolicyCompleteSnapshotReplace(t *testing.T) {
	wc := policyWC("/host", config.WorkerGuards{})
	// A leftover LOCAL project (POLICY mode must ignore it): the projection replaces the
	// whole set, so it must never survive into the projected cfg. If ProjectPolicy merged
	// the policy into wc.Projects (instead of replacing), this key would leak through.
	wc.Projects = map[string]config.ProjectConfig{"leftover": {HostPath: "/host/leftover"}}

	full, _ := ProjectPolicy(wc, wsproto.Policy{Rev: 1, Projects: []wsproto.PolicyProject{
		{Key: "A", HostPath: "/srv/A"}, {Key: "B", HostPath: "/srv/B"},
	}})
	if len(full.Projects) != 2 {
		t.Fatalf("first projection = %v, want {A,B} (local leftover excluded)", keysOf(full.Projects))
	}
	if _, ok := full.Projects["leftover"]; ok {
		t.Fatalf("POLICY projection must ignore the local leftover project: %v", keysOf(full.Projects))
	}

	dropB, _ := ProjectPolicy(wc, wsproto.Policy{Rev: 2, Projects: []wsproto.PolicyProject{
		{Key: "A", HostPath: "/srv/A"},
	}})
	if _, ok := dropB.Projects["B"]; ok {
		t.Fatalf("a shorter policy must REVOKE B, got %v", keysOf(dropB.Projects))
	}
	if _, ok := dropB.Projects["A"]; !ok {
		t.Fatalf("A must remain, got %v", keysOf(dropB.Projects))
	}

	empty, _ := ProjectPolicy(wc, wsproto.Policy{Rev: 3})
	if len(empty.Projects) != 0 {
		t.Fatalf("an empty policy must revoke everything, got %v", keysOf(empty.Projects))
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
