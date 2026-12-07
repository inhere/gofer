package config

import (
	"path/filepath"
	"strings"
	"testing"
)

// Loader rules of the permission design (plan T1.2, design §3「loader 规则」/「类型隔离」).

// TestLoadOldCapabilityKeysStillLoad: the old governance switches and capability bits no
// longer decide anything (they are read once by the upgrade conversion), so a file that
// still carries them loads — including the shapes the loader used to reject because a
// switch was on with nobody able to pass it.
func TestLoadOldCapabilityKeysStillLoad(t *testing.T) {
	tests := []struct {
		name string
		src  string
	}{
		{"switch on, declared callers, no root", `
server:
  governance:
    require_answer_capability: true
    require_admin_capability: true
    require_attach_capability: true
    require_tunnel_capability: true
  callers:
    - id: readonly
      token: ro
`},
		{"switch on, anonymous deployment", `
server:
  allow_empty_token: true
  governance:
    require_tunnel_capability: true
`},
		{"bits with the switches on and a root", `
server:
  governance:
    require_answer_capability: true
    require_attach_capability: true
  callers:
    - id: boss
      token: tb
      can_admin: true
    - id: bob
      token: tk
      can_answer: true
      can_attach: true
      can_tunnel: true
`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "cfg.yaml")
			write(t, p, tc.src)
			cfg, _, err := Load(p)
			if err != nil {
				t.Fatalf("Load rejected a file with the old capability keys: %v", err)
			}
			if tc.name == "bits with the switches on and a root" {
				g := cfg.Server.Governance
				if !g.RequireAnswerCapability || !g.RequireAttachCapability || !cfg.Server.Callers[1].CanAnswer {
					t.Errorf("the old keys must still be parsed for the one-time conversion: %+v", cfg.Server)
				}
			}
		})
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
