package httpapi

import (
	"net/http"
	"testing"

	"github.com/gookit/goutil/x/assert"

	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/job"
)

// Worker tokens stored as hashes (配置入库 P3 T13): a worker entry that holds only its
// token hash authenticates by the sha256 of the presented token, a literal file entry keeps
// working beside it, and the long-connection fingerprint of both forms is the same value.

func hashedWorker(token string) config.WorkerAuthConfig {
	return config.WorkerAuthConfig{TokenHash: tokenSha256Hex(token)}
}

func TestWorkerHashedEntryAuthenticatesAndWrongTokenFails(t *testing.T) {
	t.Parallel()
	s := newTestServerCfg(t, config.ServerConfig{
		Callers: []config.CallerConfig{{ID: "alice", Token: "tok-alice"}},
		Workers: map[string]config.WorkerAuthConfig{
			"wh": hashedWorker("gw-hashed-token"),
			"wp": {Token: "gw-plain-token"},
		},
	})
	submit := func(token string) int {
		resp := do(t, s, http.MethodPost, "/v1/jobs", token, job.JobRequest{ProjectKey: "self", Agent: "exec", Runner: "local", Cmd: []string{"go", "version"}, Cwd: ".", TimeoutSec: 30})
		defer resp.Body.Close()
		return resp.StatusCode
	}
	// A worker token is authenticated and then confined (403); an unknown token is 401.
	assert.Eq(t, http.StatusForbidden, submit("gw-hashed-token"), "a hash-only worker entry must authenticate")
	assert.Eq(t, http.StatusForbidden, submit("gw-plain-token"), "a literal file worker entry must still authenticate")
	assert.Eq(t, http.StatusUnauthorized, submit("gw-wrong-token"), "a wrong token must fail")
	assert.Eq(t, http.StatusUnauthorized, submit(tokenSha256Hex("gw-hashed-token")), "the stored hash is not a credential")
}

func TestWorkerHashedEntryResolvesToWorkerIDWithSameFingerprint(t *testing.T) {
	t.Parallel()
	entries := buildCallers(&config.ServerConfig{Workers: map[string]config.WorkerAuthConfig{
		"wh": hashedWorker("gw-hashed-token"),
		"wp": {Token: "gw-plain-token"},
	}}, "")
	assert.Eq(t, 2, len(entries))
	ce, ok := lookupCallerIn(entries, "gw-hashed-token")
	assert.True(t, ok)
	assert.Eq(t, "wh", ce.id)
	assert.Eq(t, callerKindWorker, ce.kind)
	assert.Eq(t, "", ce.token, "no plaintext is held for a hash-only worker")
	// The identity check compares fingerprints: converting a plaintext entry to its hash must
	// leave it equal, so a connected worker is not judged to have changed credentials.
	assert.Eq(t, tokenFingerprint("gw-hashed-token"), ce.fingerprint)
	plain := buildCallers(&config.ServerConfig{Workers: map[string]config.WorkerAuthConfig{"wh": {Token: "gw-hashed-token"}}}, "")
	assert.Eq(t, plain[0].fingerprint, ce.fingerprint, "plaintext -> hash upgrade keeps the fingerprint")
}

// A config view never carries a worker's token or hash, only that one is set.
func TestWorkerViewHidesTokenAndHash(t *testing.T) {
	t.Parallel()
	views := buildWorkerViews(map[string]config.WorkerAuthConfig{"wh": hashedWorker("gw-hashed-token")})
	assert.Eq(t, 1, len(views))
	assert.True(t, views[0].TokenSet)
}
