package commands

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inhere/gofer/internal/buildinfo"
	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/jobstore"
)

// offlineFixture is a marked configuration with a bound database holding one entry.
func offlineFixture(t *testing.T) (cfgPath, db, id string) {
	t.Helper()
	isolateConfigEnv(t)
	dir := t.TempDir()
	t.Setenv(config.EnvConfigDir, dir)
	id = jobstore.NewStoreID()
	cfgPath = filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(cfgPath, []byte("config_store:\n  id: "+id+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	db = filepath.Join(dir, config.DBFileName)
	st, err := jobstore.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.SetConfigStoreID(id); err != nil {
		t.Fatal(err)
	}
	if err := st.WithConfigTx(func(tx jobstore.ConfigTx) error {
		_, err := tx.UpsertConfigEntry("server.notification", "token: very-secret\nwebhook_url: https://example.test\n", "test")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return cfgPath, db, id
}

func runCfg(t *testing.T, args ...string) (string, int) {
	t.Helper()
	configOpts.offline, configOpts.yes, configOpts.db = false, false, ""
	var code int
	out := captureOutput(t, func() { code = NewApp("test").Run(args) })
	return out, code
}

func TestConfigOfflineCommandsNeedTheFlag(t *testing.T) {
	cfgPath, _, _ := offlineFixture(t)
	for _, args := range [][]string{
		{"config", "store", "show"}, {"config", "store", "rebuild"}, {"config", "doctor"}, {"config", "entry", "rm", "server.notification"},
	} {
		out, code := runCfg(t, append(args, "-c", cfgPath)...)
		if code == 0 || !strings.Contains(out, "--offline") {
			t.Fatalf("%v: code=%d out=%s", args, code, out)
		}
	}
}

func TestConfigStoreShowOffline(t *testing.T) {
	cfgPath, db, id := offlineFixture(t)
	for _, args := range [][]string{
		{"config", "store", "show", "--offline", "-c", cfgPath},
		{"config", "store", "show", "--offline", "--db", db},
	} {
		out, code := runCfg(t, args...)
		if code != 0 || !strings.Contains(out, id) || !strings.Contains(out, "entries:     1") || !strings.Contains(out, "has_data:    true") {
			t.Fatalf("%v: code=%d out=%s", args, code, out)
		}
	}
}

func TestConfigEntryRmOfflineMasksAndDeletes(t *testing.T) {
	cfgPath, db, _ := offlineFixture(t)
	configOfflineStdin = strings.NewReader("n\n")
	t.Cleanup(func() { configOfflineStdin = os.Stdin })
	out, code := runCfg(t, "config", "entry", "rm", "server.notification", "--offline", "-c", cfgPath)
	if code != 0 || strings.Contains(out, "very-secret") || !strings.Contains(out, "https://example.test") || !strings.Contains(out, "not deleted") {
		t.Fatalf("declined: code=%d out=%s", code, out)
	}
	if sum, _ := jobstore.ProbeCounts(db); sum.Entries != 1 {
		t.Fatal("a declined delete must keep the entry")
	}
	out, code = runCfg(t, "config", "entry", "rm", "server.notification", "--offline", "--yes", "-c", cfgPath)
	if code != 0 || strings.Contains(out, "very-secret") || !strings.Contains(out, "deleted entry") {
		t.Fatalf("code=%d out=%s", code, out)
	}
	if sum, _ := jobstore.ProbeCounts(db); sum.Entries != 0 {
		t.Fatal("the entry must be gone")
	}
}

func TestConfigDoctorOfflineExitsNonZeroOnBadEntry(t *testing.T) {
	cfgPath, db, _ := offlineFixture(t)
	runCfg(t, "config", "entry", "rm", "server.notification", "--offline", "--yes", "-c", cfgPath)
	if out, code := runCfg(t, "config", "doctor", "--offline", "-c", cfgPath); code != 0 || !strings.Contains(out, "all stored entries are valid") {
		t.Fatalf("clean: code=%d out=%s", code, out)
	}
	st, err := jobstore.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.WithConfigTx(func(tx jobstore.ConfigTx) error {
		_, err := tx.UpsertConfigEntry("server.hold", "no_such_field: 1\n", "test")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	_ = st.Close()
	out, code := runCfg(t, "config", "doctor", "--offline", "-c", cfgPath)
	if code == 0 || !strings.Contains(out, "BAD  server.hold") || strings.Contains(out, "no_such_field: 1") {
		t.Fatalf("code=%d out=%s", code, out)
	}
}

func TestInitServerAdoptStoreFlags(t *testing.T) {
	cfgPath, db, id := offlineFixture(t)
	if err := os.Remove(cfgPath); err != nil {
		t.Fatal(err)
	}
	c := bindCmd(NewInitCmd(buildinfo.Info{}))
	initOpts.config, initOpts.force, initOpts.adoptStore, initOpts.db = cfgPath, false, "", ""
	t.Cleanup(func() { initOpts.config, initOpts.adoptStore, initOpts.db = "", "", "" })

	// A plain init refuses: the database has an id and data.
	if err := runInit(c, buildinfo.Info{}); err == nil || !strings.Contains(err.Error(), "--adopt-store "+id) {
		t.Fatalf("plain init err = %v", err)
	}
	initOpts.adoptStore, initOpts.db = id, db
	out := captureOutput(t, func() {
		if err := runInit(c, buildinfo.Info{}); err != nil {
			t.Fatalf("adopt: %v", err)
		}
	})
	if !strings.Contains(out, "root token:  gst_") {
		t.Fatalf("the new root token must be shown once:\n%s", out)
	}
	if cfg, _, err := config.Load(cfgPath); err != nil {
		t.Fatal(err)
	} else if got, _ := cfg.StoreMarkerID(); got != id {
		t.Fatalf("marker = %q", got)
	}
}
