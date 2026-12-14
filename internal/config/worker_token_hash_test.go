package config

import (
	"strings"
	"testing"
)

const wthTok = "gw_0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// A worker entry in the database keeps only the sha256 of its token; the conversion is
// idempotent and an entry without a token is left alone.
func TestWorkerHashedForStoreIsIdempotent(t *testing.T) {
	w := WorkerAuthConfig{Token: wthTok, Labels: []string{"gpu"}}
	h := w.HashedForStore()
	if h.Token != "" || h.TokenHash != WorkerTokenFingerprint(wthTok) {
		t.Fatalf("not hashed: %+v", h)
	}
	if again := h.HashedForStore(); again.Token != "" || again.TokenHash != h.TokenHash {
		t.Fatalf("second conversion changed the entry: %+v", again)
	}
	if got := (WorkerAuthConfig{TokenEnv: "X"}).HashedForStore(); got.TokenHash != "" || got.TokenEnv != "X" {
		t.Fatalf("a token_env entry must stay as is: %+v", got)
	}
	// The literal and the stored hash are the same credential.
	a, _ := w.CredentialHash(nil)
	b, _ := h.CredentialHash(nil)
	if a != b {
		t.Fatalf("credential hash differs: %s vs %s", a, b)
	}
}

func TestHashWorkerEntryTextMigratesPlaintextOnce(t *testing.T) {
	text := "token: " + wthTok + "\nlabels:\n- gpu"
	out, changed, err := HashWorkerEntryText(text)
	if err != nil || !changed {
		t.Fatalf("changed=%v err=%v", changed, err)
	}
	if strings.Contains(out, wthTok) || !strings.Contains(out, "token_hash: "+WorkerTokenFingerprint(wthTok)) {
		t.Fatalf("plaintext survived or hash missing: %s", out)
	}
	if !strings.Contains(out, "gpu") {
		t.Fatalf("labels lost: %s", out)
	}
	out2, changed2, err := HashWorkerEntryText(out)
	if err != nil || changed2 || out2 != out {
		t.Fatalf("not idempotent: changed=%v err=%v\n%s", changed2, err, out2)
	}
}

// What is written to the database (and exported) never carries the plaintext, whatever form
// the in-memory entry has.
func TestSplitForStoreHashesWorkerTokens(t *testing.T) {
	cfg := &Config{Server: ServerConfig{Workers: map[string]WorkerAuthConfig{"w1": {Token: wthTok}}}}
	var got string
	for _, e := range SplitForStore(cfg) {
		if e.Path == "server.workers.w1" {
			got = e.ValueYAML
		}
	}
	if got == "" || strings.Contains(got, wthTok) || !strings.Contains(got, "token_hash: "+WorkerTokenFingerprint(wthTok)) {
		t.Fatalf("entry text = %q", got)
	}
	if strings.Contains(MaskEntryValue("server.workers.w1", got), WorkerTokenFingerprint(wthTok)) {
		t.Fatalf("the audit mask must hide the hash too")
	}
}

// A stored worker entry written before hashing (plaintext) is held hash-only in memory.
func TestApplyEntriesDropsLegacyPlaintextWorkerToken(t *testing.T) {
	p := writeEntriesFile(t, entriesBootFile)
	cfg := mustLoadMerged(t, p, []Entry{{Path: "server.workers.w1", ValueYAML: "token: " + wthTok}})
	w := cfg.Server.Workers["w1"]
	if w.Token != "" || w.TokenHash != WorkerTokenFingerprint(wthTok) {
		t.Fatalf("legacy plaintext kept in memory: %+v", w)
	}
}

func TestStoredWorkerExportNeverShowsPlaintext(t *testing.T) {
	p := writeEntriesFile(t, entriesBootFile)
	cfg := mustLoadMerged(t, p, []Entry{{Path: "server.workers.w1", ValueYAML: "token: " + wthTok}})
	for _, inc := range []bool{false, true} {
		out, err := ExportYAML(cfg, inc)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(out), wthTok) {
			t.Fatalf("include=%v: export has the plaintext token:\n%s", inc, out)
		}
		has := strings.Contains(string(out), WorkerTokenFingerprint(wthTok))
		if has != inc {
			t.Fatalf("include=%v: hash shown=%v:\n%s", inc, has, out)
		}
	}
}

// File mode is unchanged: a literal token and a token_env entry still load, and the same
// secret spelled as a hash in a second entry is the duplicate it always was.
func TestLoadWorkerTokenForms(t *testing.T) {
	ok := writeEntriesFile(t, entriesBootFile+"  workers:\n    w1:\n      token: "+wthTok+"\n    w2:\n      token_hash: "+WorkerTokenFingerprint("other-token-value")+"\n")
	cfg, _, err := Load(ok)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Server.Workers["w1"].Token != wthTok {
		t.Fatalf("a file entry must keep its literal token: %+v", cfg.Server.Workers["w1"])
	}
	dup := writeEntriesFile(t, entriesBootFile+"  workers:\n    w1:\n      token: "+wthTok+"\n    w2:\n      token_hash: "+WorkerTokenFingerprint(wthTok)+"\n")
	if _, _, err := Load(dup); err == nil || !strings.Contains(err.Error(), "same token") {
		t.Fatalf("hash of the same secret must collide, err=%v", err)
	}
	bad := writeEntriesFile(t, entriesBootFile+"  workers:\n    w1:\n      token_hash: nothex\n")
	if _, _, err := Load(bad); err == nil || !strings.Contains(err.Error(), "token_hash") {
		t.Fatalf("a malformed hash must be refused, err=%v", err)
	}
}
