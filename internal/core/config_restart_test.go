package core

import (
	"errors"
	"testing"

	"github.com/gookit/goutil/x/assert"

	"github.com/inhere/gofer/internal/config"
)

const governanceRow = "default_caller_max_concurrent: 2\n"

func setGovernance(n int) func(*config.Config) error {
	return func(next *config.Config) error {
		next.Server.Governance.DefaultCallerMaxConcurrent = n
		return nil
	}
}

// A write of a restart-class entry stores the row and its audit line, and leaves the running
// configuration alone; the entry is reported as pending.
func TestStagePendingWritesStoreOnly(t *testing.T) {
	d := newMarkedDeployment(t, map[string]string{"server.governance": governanceRow}, "")
	cr, st := buildStoreMode(t, d)
	assert.Eq(t, 2, cr.Config().Server.CallerConcurrencyLimit(""))
	revBefore := cr.Snapshot().Rev
	assert.NoErr(t, cr.UpdateBy("alice", setGovernance(5)))
	assert.Contains(t, storedEntries(t, st)["server.governance"], "default_caller_max_concurrent: 5")
	assert.Eq(t, 2, cr.Config().Server.CallerConcurrencyLimit(""))
	assert.Eq(t, []string{"server.governance"}, cr.Config().PendingRestart())
	assert.True(t, cr.Snapshot().Rev > revBefore)
	audit, err := st.ListConfigAudit("server.governance", 10)
	assert.NoErr(t, err)
	assert.Len(t, audit, 1)
	assert.Eq(t, "alice", audit[0].Actor)
}

// A new restart-class entry (no stored row yet) is staged the same way.
func TestStagePendingNewEntry(t *testing.T) {
	d := newMarkedDeployment(t, nil, "")
	cr, st := buildStoreMode(t, d)
	assert.NoErr(t, cr.Update(func(next *config.Config) error {
		next.Server.WebBaseURL = "https://console.example"
		return nil
	}))
	assert.Contains(t, storedEntries(t, st)["server.web_base_url"], "console.example")
	assert.Eq(t, "", cr.Config().Server.WebBaseURL)
	assert.Eq(t, []string{"server.web_base_url"}, cr.Config().PendingRestart())
}

// A later hot write and a reload neither revert the stored value nor apply it early.
func TestStagePendingSurvivesHotWriteAndReload(t *testing.T) {
	d := newMarkedDeployment(t, map[string]string{"server.governance": governanceRow}, "")
	cr, st := buildStoreMode(t, d)
	assert.NoErr(t, cr.Update(setGovernance(5)))

	assert.NoErr(t, cr.Update(func(next *config.Config) error {
		addDBProject(next, "np")
		return nil
	}))
	assert.Contains(t, storedEntries(t, st)["server.governance"], "default_caller_max_concurrent: 5")
	assert.Eq(t, 2, cr.Config().Server.CallerConcurrencyLimit(""))
	assert.Eq(t, []string{"server.governance"}, cr.Config().PendingRestart())

	res, err := cr.ReloadDetailed(d.cfgPath)
	assert.NoErr(t, err)
	assert.Eq(t, 2, cr.Config().Server.CallerConcurrencyLimit(""))
	assert.Eq(t, "/srv/np", cr.Config().Projects["np"].HostPath)
	assert.Eq(t, []string{"server.governance"}, cr.Config().PendingRestart())
	assert.Eq(t, 0, len(res.RestartRequired))
	assert.Contains(t, storedEntries(t, st)["server.governance"], "default_caller_max_concurrent: 5")

	// A row changed behind the server's back (offline edit, another writer) is held back too.
	d.upsert(t, st, "server.governance", "default_caller_max_concurrent: 9\n")
	_, err = cr.ReloadDetailed(d.cfgPath)
	assert.NoErr(t, err)
	assert.Eq(t, 2, cr.Config().Server.CallerConcurrencyLimit(""))
	assert.Eq(t, []string{"server.governance"}, cr.Config().PendingRestart())
}

// Writing the running value back cancels the pending one.
func TestStagePendingCancelledByWritingRunningValue(t *testing.T) {
	d := newMarkedDeployment(t, map[string]string{"server.governance": governanceRow}, "")
	cr, st := buildStoreMode(t, d)
	assert.NoErr(t, cr.Update(setGovernance(5)))
	assert.NoErr(t, cr.Update(setGovernance(2)))
	assert.Contains(t, storedEntries(t, st)["server.governance"], "default_caller_max_concurrent: 2")
	assert.Eq(t, 0, len(cr.Config().PendingRestart()))
}

// A write that does not name the pending entry keeps its stored value even when the same
// transaction changes other fields.
func TestStagePendingOtherWriteDoesNotRevert(t *testing.T) {
	d := newMarkedDeployment(t, map[string]string{"server.governance": governanceRow}, "")
	cr, st := buildStoreMode(t, d)
	assert.NoErr(t, cr.Update(setGovernance(5)))
	assert.NoErr(t, cr.Update(func(next *config.Config) error {
		next.Server.WebBaseURL = "https://console.example"
		return nil
	}))
	rows := storedEntries(t, st)
	assert.Contains(t, rows["server.governance"], "default_caller_max_concurrent: 5")
	assert.Contains(t, rows["server.web_base_url"], "console.example")
	assert.Eq(t, []string{"server.governance", "server.web_base_url"}, cr.Config().PendingRestart())
}

// A restart (a new load from the store) applies the stored value.
func TestStagePendingAppliedAfterRestart(t *testing.T) {
	d := newMarkedDeployment(t, map[string]string{"server.governance": governanceRow}, "")
	cr, st := buildStoreMode(t, d)
	assert.NoErr(t, cr.Update(setGovernance(5)))
	assert.NoErr(t, cr.Close())
	_ = st.Close()

	cr2, _ := buildStoreMode(t, d)
	assert.Eq(t, 5, cr2.Config().Server.CallerConcurrencyLimit(""))
	assert.Eq(t, 0, len(cr2.Config().PendingRestart()))
}

// An entry the file declares still refuses a write (it is edited in the file).
func TestStagePendingFileEntryRefused(t *testing.T) {
	d := newMarkedDeployment(t, nil, "  governance:\n    default_caller_max_concurrent: 3\n")
	cr, st := buildStoreMode(t, d)
	assert.Eq(t, config.EntrySourceFile, cr.Config().EntrySource("server.governance"))
	err := cr.Update(setGovernance(5))
	assert.Err(t, err)
	var refusal *config.WriteRefusal
	assert.True(t, asRefusal(err, &refusal))
	assert.Eq(t, "server.governance", refusal.Path)
	assert.Eq(t, 3, cr.Config().Server.CallerConcurrencyLimit(""))
	_, has := storedEntries(t, st)["server.governance"]
	assert.False(t, has)
}

// The messenger command stays out of reach of a plain write, staged entry or not.
func TestStagePendingMessengerCommandStillRefused(t *testing.T) {
	d := newMarkedDeployment(t, map[string]string{"server.session_messaging": "enabled: true\n"}, "")
	cr, st := buildStoreMode(t, d)
	err := cr.Update(func(next *config.Config) error {
		next.Server.SessionMessaging.MessengerCommand = "run-something"
		return nil
	})
	assert.Err(t, err)
	assert.NotContains(t, storedEntries(t, st)["server.session_messaging"], "run-something")
}

func TestPinRestartEntriesPeerHTTPRunner(t *testing.T) {
	startup := map[string]config.StartupEntry{
		"runners.peer": {Text: "type: peer-http\nbase_url: http://a.example", FromDB: true},
	}
	rows := []config.Entry{
		{Path: "runners.peer", ValueYAML: "type: peer-http\nbase_url: http://b.example\n"},
		{Path: "runners.new", ValueYAML: "type: peer-http\nbase_url: http://c.example\n"},
		{Path: "runners.w", ValueYAML: "type: worker\nworker_id: w1\n"},
	}
	pinned, pending, err := config.PinRestartEntries(rows, startup)
	assert.NoErr(t, err)
	assert.Eq(t, []string{"runners.new", "runners.peer"}, pending)
	got := map[string]string{}
	for _, e := range pinned {
		got[e.Path] = e.ValueYAML
	}
	assert.Eq(t, "type: peer-http\nbase_url: http://a.example", got["runners.peer"])
	_, hasNew := got["runners.new"]
	assert.False(t, hasNew)
	assert.Contains(t, got["runners.w"], "worker_id: w1")
}

func asRefusal(err error, target **config.WriteRefusal) bool { return errors.As(err, target) }
