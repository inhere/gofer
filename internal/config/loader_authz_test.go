package config

import (
	"path/filepath"
	"strings"
	"testing"
)

// Loader rules of the permission design (plan T1.2, design §3「loader 规则」/「类型隔离」).

// TestLoadRejectsRemovedCapabilityKeys: the old governance switches and capability bits are
// gone (permissions are database grants), so a file that still carries one fails the load
// with a message naming the key and what to do (G032: no silently ignored removed key);
// can_admin names the root administrator and stays valid.
func TestLoadRejectsRemovedCapabilityKeys(t *testing.T) {
	tests := []struct {
		name string
		src  string
		want []string
	}{
		{"switch on", `
server:
  governance:
    require_answer_capability: true
`, []string{"server.governance.require_answer_capability has been removed"}},
		{"switch explicitly off", `
server:
  allow_empty_token: true
  governance:
    require_tunnel_capability: false
`, []string{"server.governance.require_tunnel_capability has been removed"}},
		{"all four switches", `
server:
  governance:
    require_answer_capability: true
    require_admin_capability: true
    require_attach_capability: true
    require_tunnel_capability: true
`, []string{
			"server.governance.require_answer_capability", "server.governance.require_admin_capability",
			"server.governance.require_attach_capability", "server.governance.require_tunnel_capability",
		}},
		{"caller bits", `
server:
  callers:
    - id: boss
      token: tb
      can_admin: true
    - id: bob
      token: tk
      can_answer: true
      can_attach: true
      can_tunnel: true
`, []string{
			`server.callers["bob"].can_answer has been removed`,
			`server.callers["bob"].can_attach has been removed`,
			`server.callers["bob"].can_tunnel has been removed`,
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "cfg.yaml")
			write(t, p, tc.src)
			_, _, err := Load(p)
			if err == nil {
				t.Fatal("Load accepted a file with a removed capability key")
			}
			for _, w := range tc.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error %q misses %q", err, w)
				}
			}
			if strings.Contains(err.Error(), "can_admin") {
				t.Errorf("can_admin is not removed, but the error names it: %v", err)
			}
		})
	}
}

// TestLoadAcceptsCanAdminAndGovernanceQuotas: the keys that stay (the root administrator
// marker and the quota knobs) are not caught by the removed-key probe.
func TestLoadAcceptsCanAdminAndGovernanceQuotas(t *testing.T) {
	p := filepath.Join(t.TempDir(), "cfg.yaml")
	write(t, p, `
server:
  governance:
    default_caller_max_concurrent: 3
  callers:
    - id: boss
      token: tb
      can_admin: true
`)
	if _, _, err := Load(p); err != nil {
		t.Fatalf("Load: %v", err)
	}
}

// TestLoadRejectsCallerIDMatchingWorkerID: a caller id and a worker id are two
// authenticating identities, and the worker entry is resolved first — sharing one id would
// shadow the caller's own token (design §3「类型隔离」).
func TestLoadRejectsCallerIDMatchingWorkerID(t *testing.T) {
	p := filepath.Join(t.TempDir(), "cfg.yaml")
	write(t, p, `
server:
  callers:
    - id: w1
      token: caller-token
  workers:
    w1:
      token: worker-token
`)
	_, _, err := Load(p)
	if err == nil {
		t.Fatal("Load should reject a caller id that is also a worker id")
	}
	if !strings.Contains(err.Error(), `caller id "w1" is also a server.workers id`) {
		t.Fatalf("unexpected error: %v", err)
	}
}

// TestLoadAllowsDistinctCallerAndWorkerIDs: the guard must not reject the ordinary case.
func TestLoadAllowsDistinctCallerAndWorkerIDs(t *testing.T) {
	p := filepath.Join(t.TempDir(), "cfg.yaml")
	write(t, p, `
server:
  callers:
    - id: human
      token: caller-token
  workers:
    w-docker:
      token: worker-token
`)
	if _, _, err := Load(p); err != nil {
		t.Fatalf("Load should accept distinct caller and worker ids: %v", err)
	}
}
