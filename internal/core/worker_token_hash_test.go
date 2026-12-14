package core

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/gookit/goutil/x/assert"

	"github.com/inhere/gofer/internal/config"
)

const wthToken = "gw_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

// A store-mode deployment that stored a worker with its plaintext token (before hashing)
// starts with the row UNTOUCHED — so an upgrade rolled back to the previous binary still
// finds a store it can read — while the live entry already authenticates by hash. The
// deferred pass converts the row; a second pass changes nothing.
func TestStoredWorkerPlaintextIsHashedLaterIdempotently(t *testing.T) {
	d := newMarkedDeployment(t, map[string]string{
		"server.workers.w1": "token: " + wthToken + "\nlabels:\n- gpu",
	}, "")
	cr, st := buildStoreMode(t, d)
	assert.Contains(t, storedEntries(t, st)["server.workers.w1"], "token: "+wthToken, "startup must leave the row as it was")
	w := cr.Config().Server.Workers["w1"]
	assert.Eq(t, "", w.Token)
	assert.Eq(t, config.WorkerTokenFingerprint(wthToken), w.TokenHash)

	<-StartDeferredWorkerTokenHash(context.Background(), st, time.Millisecond)
	rows := storedEntries(t, st)
	assert.False(t, strings.Contains(rows["server.workers.w1"], wthToken), "plaintext must be gone from the row")
	assert.Contains(t, rows["server.workers.w1"], "token_hash: "+config.WorkerTokenFingerprint(wthToken))

	gen := func() int64 {
		r, ok, err := st.GetConfigEntry("server.workers.w1")
		assert.NoErr(t, err)
		assert.True(t, ok)
		return r.Generation
	}
	before := gen()
	assert.NoErr(t, HashStoredWorkerTokens(st))
	assert.Eq(t, before, gen(), "a second pass must not rewrite the row")
	audit, err := st.ListConfigAudit("server.workers.w1", 10)
	assert.NoErr(t, err)
	assert.Len(t, audit, 1)
	assert.False(t, strings.Contains(audit[0].BeforeMasked+audit[0].AfterMasked, wthToken))
	assert.False(t, strings.Contains(audit[0].AfterMasked, config.WorkerTokenFingerprint(wthToken)), "the audit hides the hash too")
}

// A server stopped before the delay never rewrites the row.
func TestDeferredWorkerTokenHashStopsWithTheServer(t *testing.T) {
	d := newMarkedDeployment(t, map[string]string{
		"server.workers.w1": "token: " + wthToken,
	}, "")
	_, st := buildStoreMode(t, d)
	ctx, cancel := context.WithCancel(context.Background())
	done := StartDeferredWorkerTokenHash(ctx, st, time.Hour)
	cancel()
	<-done
	assert.Contains(t, storedEntries(t, st)["server.workers.w1"], "token: "+wthToken)
}

// Registering a worker (what enrollment does) through Update stores only the hash; the
// published configuration keeps no plaintext, and a reload keeps the entry intact.
func TestStoreUpdateRegisterWorkerStoresOnlyTheHash(t *testing.T) {
	d := newMarkedDeployment(t, nil, "")
	cr, st := buildStoreMode(t, d)
	assert.NoErr(t, cr.Update(func(next *config.Config) error {
		return config.RegisterWorkerInto(next, "w2", []string{"a"}, nil, wthToken)
	}))
	row := storedEntries(t, st)["server.workers.w2"]
	assert.False(t, strings.Contains(row, wthToken), "the row must not hold the plaintext")
	assert.Contains(t, row, "token_hash: "+config.WorkerTokenFingerprint(wthToken))
	live := cr.Config().Server.Workers["w2"]
	assert.Eq(t, "", live.Token)
	assert.Eq(t, config.WorkerTokenFingerprint(wthToken), live.TokenHash)

	_, err := cr.ReloadDetailed(d.cfgPath)
	assert.NoErr(t, err)
	assert.Eq(t, config.WorkerTokenFingerprint(wthToken), cr.Config().Server.Workers["w2"].TokenHash)
}

// A file-mode worker keeps its literal token: nothing hashes it and nothing is stored.
func TestFileWorkerKeepsLiteralToken(t *testing.T) {
	d := newMarkedDeployment(t, nil, "  workers:\n    wf:\n      token: "+wthToken+"\n")
	cr, st := buildStoreMode(t, d)
	assert.Eq(t, wthToken, cr.Config().Server.Workers["wf"].Token)
	_, stored := storedEntries(t, st)["server.workers.wf"]
	assert.False(t, stored)
}

// `config migrate` moves a file worker into the store as a hash-only entry: the row holds
// no plaintext, the file keeps nothing of it (the entry moved), the
// verification (which compares tokens by hash) passes, and the worker still authenticates.
func TestMigrateMovesFileWorkerAsHash(t *testing.T) {
	body := func(db string) string {
		return migrateBody(db) + "\nrunners:\n  wm:\n    type: worker\n    worker_id: wm\n"
	}
	// the worker lives under server.workers: add it to the server block
	withWorker := func(db string) string {
		return strings.Replace(body(db), "server:\n  token:", "server:\n  workers:\n    wm:\n      token: "+wthToken+"\n  token:", 1)
	}
	d := newFileDeployment(t, withWorker)
	cr, st := d.build(t)
	res, err := cr.MigrateConfig(config.MigrateOptions{Actor: "ops"})
	assert.NoErr(t, err)
	assert.True(t, res.Verified)
	row := storedEntries(t, st)["server.workers.wm"]
	assert.NotEmpty(t, row)
	assert.False(t, strings.Contains(row, wthToken), "the stored row must not hold the plaintext")
	assert.Contains(t, row, "token_hash: "+config.WorkerTokenFingerprint(wthToken))
	assert.False(t, strings.Contains(readBytes(t, d.cfgPath), wthToken), "the moved entry left the file")
	assert.Eq(t, config.WorkerTokenFingerprint(wthToken), cr.Config().Server.Workers["wm"].TokenHash)
	assert.Eq(t, "", cr.Config().Server.Workers["wm"].Token)
}
