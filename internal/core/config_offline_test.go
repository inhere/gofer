package core

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/dblock"
	"github.com/inhere/gofer/internal/jobstore"
)

// markedFile writes a marked configuration beside a database path in the config dir.
func markedFile(t *testing.T, body string) (cfgPath, db string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv(config.EnvConfigDir, dir)
	cfgPath = filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(cfgPath, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return cfgPath, filepath.Join(dir, config.DBFileName)
}

func TestOfflineStoreShow(t *testing.T) {
	_, db := markedFile(t, "server: {}\n")
	id := jobstore.NewStoreID()
	seedDB(t, db, id, true)
	got, err := StoreShowOffline(db)
	if err != nil {
		t.Fatal(err)
	}
	if got.StoreID != id || got.Entries != 1 || !got.HasData || got.Users != 0 {
		t.Fatalf("show = %+v", got)
	}
	if _, err := StoreShowOffline(filepath.Join(t.TempDir(), "absent.db")); err == nil {
		t.Fatal("an absent database must be an error")
	}
}

func TestOfflineCommandsRefuseWhileLocked(t *testing.T) {
	cfgPath, db := markedFile(t, "config_store:\n  id: "+jobstore.NewStoreID()+"\n")
	seedDB(t, db, "", false)
	lock, err := dblock.TryAcquire(db)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	if _, err := StoreShowOffline(db); !errors.Is(err, ErrDBInUse) {
		t.Fatalf("show: %v", err)
	}
	if _, err := StoreRebuildOffline(cfgPath); !errors.Is(err, ErrDBInUse) {
		t.Fatalf("rebuild: %v", err)
	}
	if _, err := DoctorOffline(cfgPath); !errors.Is(err, ErrDBInUse) {
		t.Fatalf("doctor: %v", err)
	}
	if _, err := EntryRmOffline(cfgPath, "server.language", func(string) (bool, error) { return true, nil }); !errors.Is(err, ErrDBInUse) {
		t.Fatalf("entry rm: %v", err)
	}
}

func TestOfflineRebuild(t *testing.T) {
	t.Run("a file without the marker is refused", func(t *testing.T) {
		cfgPath, _ := markedFile(t, "server: {}\n")
		if _, err := StoreRebuildOffline(cfgPath); err == nil || !strings.Contains(err.Error(), "no config_store marker") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("a database with data is refused", func(t *testing.T) {
		id := jobstore.NewStoreID()
		cfgPath, db := markedFile(t, "config_store:\n  id: "+id+"\n")
		seedDB(t, db, id, true)
		if _, err := StoreRebuildOffline(cfgPath); err == nil || !strings.Contains(err.Error(), "holds data") {
			t.Fatalf("err = %v", err)
		}
		if probe, _ := jobstore.Probe(db); probe.StoreID != id {
			t.Fatal("the store id must be untouched")
		}
	})
	t.Run("only the marker bytes change", func(t *testing.T) {
		old := jobstore.NewStoreID()
		// Comments, CRLF line endings and a trailing section must survive byte for byte.
		before := "# keep me\r\nserver:\r\n  addr: 127.0.0.1:1 # inline\r\nconfig_store:\r\n  id: " + old + " # marker\r\nlog:\r\n  max_size_mb: 5\r\n"
		cfgPath, db := markedFile(t, before)
		res, err := StoreRebuildOffline(cfgPath) // the database is absent: it is created
		if err != nil {
			t.Fatal(err)
		}
		want := strings.Replace(before, old, res.NewID, 1)
		if got := readFile(t, cfgPath); got != want {
			t.Fatalf("file changed beyond the marker:\n got %q\nwant %q", got, want)
		}
		if probe, _ := jobstore.Probe(db); probe.StoreID != res.NewID {
			t.Fatalf("db id = %q, want %q", probe.StoreID, res.NewID)
		}
		st, err := jobstore.Open(db)
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		audit, err := st.ListConfigAudit("config_store", 10)
		if err != nil || len(audit) != 1 || !strings.HasPrefix(audit[0].Actor, "offline:") {
			t.Fatalf("audit = %+v, %v", audit, err)
		}
	})
	t.Run("the marker may live in an include", func(t *testing.T) {
		old := jobstore.NewStoreID()
		cfgPath, _ := markedFile(t, "include: [store.yaml]\nserver: {}\n")
		frag := filepath.Join(filepath.Dir(cfgPath), "store.yaml")
		if err := os.WriteFile(frag, []byte("config_store: {id: "+old+"}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		res, err := StoreRebuildOffline(cfgPath)
		if err != nil {
			t.Fatal(err)
		}
		if got := readFile(t, frag); got != "config_store: {id: "+res.NewID+"}\n" {
			t.Fatalf("fragment = %q", got)
		}
		if readFile(t, cfgPath) != "include: [store.yaml]\nserver: {}\n" {
			t.Fatal("the main file must be untouched")
		}
	})
}

func seedEntries(t *testing.T, db string, entries map[string]string) {
	t.Helper()
	st, err := jobstore.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.WithConfigTx(func(tx jobstore.ConfigTx) error {
		for p, v := range entries {
			if _, err := tx.UpsertConfigEntry(p, v, "test"); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestOfflineDoctorListsBadEntryPaths(t *testing.T) {
	id := jobstore.NewStoreID()
	cfgPath, db := markedFile(t, "config_store:\n  id: "+id+"\n")
	seedDB(t, db, id, false)
	seedEntries(t, db, map[string]string{
		"server.language":  "zh",
		"server.hold":      "no_such_field: 1\n",
		"not.an.entry":     "x: 1\n",
		"server.retry":     "max_attempts: [unclosed\n",
		"memory":           "{}\n",
		"agents.good":      "command: echo\n",
		"agents.bad-agent": "command: [1, 2\n",
	})
	rep, err := DoctorOffline(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	var bad []string
	for _, p := range rep.Bad {
		bad = append(bad, p.Path)
	}
	want := []string{"agents.bad-agent", "not.an.entry", "server.hold", "server.retry"}
	if strings.Join(bad, ",") != strings.Join(want, ",") || rep.OK() {
		t.Fatalf("bad = %v, want %v (report %+v)", bad, want, rep)
	}
}

func TestOfflineDoctorCleanStore(t *testing.T) {
	id := jobstore.NewStoreID()
	cfgPath, db := markedFile(t, "config_store:\n  id: "+id+"\n")
	seedDB(t, db, id, true)
	rep, err := DoctorOffline(cfgPath)
	if err != nil || !rep.OK() || rep.Entries != 1 {
		t.Fatalf("report = %+v, %v", rep, err)
	}
}

func TestOfflineEntryRm(t *testing.T) {
	id := jobstore.NewStoreID()
	cfgPath, db := markedFile(t, "config_store:\n  id: "+id+"\n")
	seedDB(t, db, id, false)
	seedEntries(t, db, map[string]string{
		"server.notification": "webhook_url: https://example.test/hook\ntoken: hunter2-secret\nenv:\n  API_PASSWORD: pw-value\ntoken_env: NOTIFY_TOKEN\n",
	})

	// Declined: nothing is deleted, the old value was offered masked.
	var shown string
	removed, err := EntryRmOffline(cfgPath, "server.notification", func(masked string) (bool, error) { shown = masked; return false, nil })
	if err != nil || removed {
		t.Fatalf("removed=%v err=%v", removed, err)
	}
	for _, leak := range []string{"hunter2-secret", "pw-value"} {
		if strings.Contains(shown, leak) {
			t.Fatalf("the old value must be masked, got:\n%s", shown)
		}
	}
	if !strings.Contains(shown, "NOTIFY_TOKEN") || !strings.Contains(shown, "https://example.test/hook") {
		t.Fatalf("non-secret text must stay readable:\n%s", shown)
	}
	if probe, _ := jobstore.ProbeCounts(db); probe.Entries != 1 {
		t.Fatalf("entries = %d, want 1", probe.Entries)
	}

	// Confirmed: deleted, audited with the offline actor and the masked old value.
	removed, err = EntryRmOffline(cfgPath, "server.notification", func(string) (bool, error) { return true, nil })
	if err != nil || !removed {
		t.Fatalf("removed=%v err=%v", removed, err)
	}
	st, err := jobstore.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, ok, _ := st.GetConfigEntry("server.notification"); ok {
		t.Fatal("the entry must be gone")
	}
	audit, err := st.ListConfigAudit("server.notification", 10)
	if err != nil || len(audit) != 1 || !strings.HasPrefix(audit[0].Actor, "offline:") || strings.Contains(audit[0].BeforeMasked, "hunter2-secret") {
		t.Fatalf("audit = %+v, %v", audit, err)
	}

	if _, err := EntryRmOffline(cfgPath, "server.notification", func(string) (bool, error) { return true, nil }); err == nil {
		t.Fatal("deleting an absent entry must fail")
	}
}
