package core

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/gookit/goutil/testutil/assert"

	"github.com/inhere/gofer/internal/config"
)

func execSet(t *testing.T, cr *Core, actor, path, js string) error {
	t.Helper()
	return cr.UpdateExecBy(actor, func(next *config.Config) error { return config.SetExecValue(next, path, []byte(js)) })
}

func isRefusal(err error) (*config.WriteRefusal, bool) {
	var r *config.WriteRefusal
	return r, errors.As(err, &r)
}

// The plain write refuses every high-risk entry (changed, created, removed) and a runner turned
// into peer-http; nothing changes.
func TestPlainWriteRefusesHighRiskEntries(t *testing.T) {
	d := newMarkedDeployment(t, map[string]string{
		"projects.sp":    "host_path: /srv/sp\n",
		"runners.plain":  "type: local\n",
		"http_proxy":     "proxy_url: http://proxy.example:3128\n",
		"mcp_servers.m1": "command: echo\n",
	}, fileProject)
	cr, st := buildStoreMode(t, d)
	dbBefore := storedEntries(t, st)
	cases := map[string]func(next *config.Config){
		"server.event_hooks": func(n *config.Config) {
			n.Server.EventHooks = []config.EventHookConfig{{Name: "h", Command: []string{"echo"}}}
		},
		"http_proxy":     func(n *config.Config) { n.HTTPProxy.ProxyURL = "http://other.example:1" },
		"mcp_servers.m1": func(n *config.Config) { delete(n.MCPServers, "m1") },
		"mcp_servers.m2": func(n *config.Config) {
			n.MCPServers["m2"] = config.MCPServerConfig{Command: "echo"}
		},
		"runners.plain": func(n *config.Config) {
			n.Runners["plain"] = config.RunnerConfig{Type: "peer-http", BaseURL: "http://peer.example:1"}
		},
		"runners.newpeer": func(n *config.Config) {
			n.Runners["newpeer"] = config.RunnerConfig{Type: "peer-http", BaseURL: "http://peer.example:1"}
		},
	}
	for path, mut := range cases {
		err := cr.Update(func(next *config.Config) error { mut(next); return nil })
		r, ok := isRefusal(err)
		if assert.True(t, ok, path) {
			assert.Eq(t, path, r.Path)
			assert.Contains(t, r.Reason, "config.exec.write")
		}
	}
	assert.Eq(t, dbBefore, storedEntries(t, st))
}

// A plain write that leaves the high-risk values as they are goes through.
func TestPlainWriteAllowsUnchangedHighRisk(t *testing.T) {
	d := newMarkedDeployment(t, map[string]string{
		"projects.sp": "host_path: /srv/sp\nverify: [make, check]\n",
		"http_proxy":  "proxy_url: http://proxy.example:3128\n",
	}, fileProject)
	cr, st := buildStoreMode(t, d)
	assert.NoErr(t, cr.Update(func(next *config.Config) error {
		p := next.Projects["sp"]
		p.MaxConcurrentJobs = 3
		next.Projects["sp"] = p
		return nil
	}))
	rows := storedEntries(t, st)
	assert.Contains(t, rows["projects.sp"], "max_concurrent_jobs: 3")
	assert.Contains(t, rows["projects.sp"], "verify")
	// ...and the verify field itself is refused
	err := cr.Update(func(next *config.Config) error {
		p := next.Projects["sp"]
		p.Verify = []string{"rm", "-rf"}
		next.Projects["sp"] = p
		return nil
	})
	r, ok := isRefusal(err)
	assert.True(t, ok)
	assert.Eq(t, "projects.sp.verify", r.Path)
}

// The exec write stores the value, audits it masked, and the plain write sees it afterwards.
func TestExecWriteStoresAndAuditsMasked(t *testing.T) {
	d := newMarkedDeployment(t, map[string]string{"projects.sp": "host_path: /srv/sp\n"}, fileProject)
	cr, st := buildStoreMode(t, d)
	assert.NoErr(t, execSet(t, cr, "root", "server.event_hooks",
		`[{"name":"h","command":["echo","hi"],"events":["*"],"env":{"HOOK_TOKEN":"super-secret-value"}}]`))
	assert.NoErr(t, execSet(t, cr, "root", "http_proxy", `{"proxy_url":"http://user:pw-secret@proxy.example:3128"}`))
	assert.NoErr(t, execSet(t, cr, "root", "projects.sp.verify", `["make","check"]`))
	assert.NoErr(t, execSet(t, cr, "root", "mcp_servers.m1", `{"command":"echo","env":{"K":"mcp-secret-value"}}`))
	rows := storedEntries(t, st)
	assert.Contains(t, rows["server.event_hooks"], "super-secret-value")
	assert.Contains(t, rows["projects.sp"], "verify")
	assert.Eq(t, "echo", cr.Config().MCPServers["m1"].Command)

	for _, path := range []string{"server.event_hooks", "http_proxy", "mcp_servers.m1", "projects.sp"} {
		audit, err := st.ListConfigAudit(path, 10)
		assert.NoErr(t, err)
		if !assert.Len(t, audit, 1, path) {
			continue
		}
		line := audit[0]
		assert.Eq(t, "root", line.Actor)
		all := line.BeforeMasked + line.AfterMasked
		for _, secret := range []string{"super-secret-value", "pw-secret", "mcp-secret-value"} {
			assert.NotContains(t, all, secret, path)
		}
	}
	// the view masks too
	raw, _ := json.Marshal(config.ExecView(cr.Config()))
	for _, secret := range []string{"super-secret-value", "pw-secret", "mcp-secret-value"} {
		assert.NotContains(t, string(raw), secret)
	}
	assert.Contains(t, string(raw), config.MaskedValue)
	// clearing removes it
	assert.NoErr(t, cr.UpdateExecBy("root", func(n *config.Config) error { return config.ClearExecValue(n, "mcp_servers.m1") }))
	_, has := storedEntries(t, st)["mcp_servers.m1"]
	assert.False(t, has)
}

// A client that read the masked view and sends it back keeps the stored secret.
func TestExecWriteMaskedPlaceholderKeepsSecret(t *testing.T) {
	d := newMarkedDeployment(t, nil, fileProject)
	cr, st := buildStoreMode(t, d)
	assert.NoErr(t, execSet(t, cr, "root", "mcp_servers.m1", `{"command":"echo","env":{"K":"keep-me-secret"}}`))
	assert.NoErr(t, execSet(t, cr, "root", "mcp_servers.m1", `{"command":"echo2","env":{"K":"***"}}`))
	assert.Contains(t, storedEntries(t, st)["mcp_servers.m1"], "keep-me-secret")
	assert.Contains(t, storedEntries(t, st)["mcp_servers.m1"], "echo2")
	err := execSet(t, cr, "root", "mcp_servers.m1", `{"command":"echo2","env":{"NEW":"***"}}`)
	assert.Err(t, err)
}

// The exec path refuses what the file declares, what is not high risk, a non-peer runner and
// a file-mode deployment.
func TestExecWriteRefusals(t *testing.T) {
	d := newMarkedDeployment(t, map[string]string{"projects.sp": "host_path: /srv/sp\n"},
		fileProject+"http_proxy:\n  proxy_url: http://file-proxy.example:1\n")
	cr, st := buildStoreMode(t, d)
	err := execSet(t, cr, "root", "http_proxy", `{"proxy_url":"http://x.example:1"}`)
	r, ok := isRefusal(err)
	assert.True(t, ok)
	assert.Eq(t, "http_proxy", r.Path)
	// a project that the file declares: its field is edited in the file
	err = execSet(t, cr, "root", "projects.fp.verify", `["make"]`)
	_, ok = isRefusal(err)
	assert.True(t, ok)
	assert.Err(t, execSet(t, cr, "root", "projects.sp.host_path", `"/x"`))     // not an exec field
	assert.Err(t, execSet(t, cr, "root", "agents", `{}`))                      // not an exec path
	assert.Err(t, execSet(t, cr, "root", "projects.nope.verify", `["make"]`))  // no such project
	assert.Err(t, execSet(t, cr, "root", "runners.w", `{"type":"worker"}`))    // plain runner
	assert.Err(t, execSet(t, cr, "root", "http_proxy", `{"unknown_key":"x"}`)) // strict decode
	assert.NoErr(t, execSet(t, cr, "root", "runners.peer", `{"type":"peer-http","base_url":"http://peer.example:1","token_env":"PEER_TOKEN"}`))
	assert.Contains(t, storedEntries(t, st)["runners.peer"], "peer-http")
}

// A deployment whose configuration lives in the file has no exec write path.
func TestExecWriteNeedsStore(t *testing.T) {
	cr, _ := newFileDeployment(t, migrateBody).build(t)
	err := execSet(t, cr, "root", "http_proxy", `{"proxy_url":"http://x.example:1"}`)
	assert.True(t, errors.Is(err, config.ErrExecNeedsStore))
}

// A restart-class high-risk value is staged: stored at once, running config unchanged.
func TestExecWriteStagesRestartClass(t *testing.T) {
	d := newMarkedDeployment(t, map[string]string{"server.session_messaging": "enabled: true\n"}, "")
	cr, st := buildStoreMode(t, d)
	assert.NoErr(t, execSet(t, cr, "root", "server.session_messaging.messenger_command", `"run-messenger"`))
	assert.Contains(t, storedEntries(t, st)["server.session_messaging"], "run-messenger")
	assert.Eq(t, "", cr.Config().Server.SessionMessaging.MessengerCommand)
	assert.Eq(t, []string{"server.session_messaging"}, cr.Config().PendingRestart())
	// a peer-http runner is restart-class by value
	assert.NoErr(t, execSet(t, cr, "root", "runners.peer", `{"type":"peer-http","base_url":"http://peer.example:1"}`))
	assert.Contains(t, storedEntries(t, st)["runners.peer"], "peer-http")
	assert.True(t, strings.Contains(strings.Join(cr.Config().PendingRestart(), ","), "runners.peer"))
	// restart applies it
	assert.NoErr(t, cr.Close())
	_ = st.Close()
	cr2, _ := buildStoreMode(t, d)
	assert.Eq(t, "run-messenger", cr2.Config().Server.SessionMessaging.MessengerCommand)
}
