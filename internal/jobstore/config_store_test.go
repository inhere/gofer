package jobstore

import (
	"bytes"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func openTestDB(t *testing.T) (*Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "gofer.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s, path
}

func TestConfigEntriesUpsertDeleteGeneration(t *testing.T) {
	s, _ := openTestDB(t)
	if got, err := s.ListConfigEntries(); err != nil || len(got) != 0 {
		t.Fatalf("fresh list = %v %v", got, err)
	}
	var g1, g2 int64
	if err := s.WithConfigTx(func(tx ConfigTx) (err error) {
		g1, err = tx.UpsertConfigEntry("agents.a", "command: x\n", "u1")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.WithConfigTx(func(tx ConfigTx) (err error) {
		g2, err = tx.UpsertConfigEntry("agents.a", "command: y\n", "u2")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if g1 != 1 || g2 != 2 {
		t.Fatalf("generations = %d, %d, want 1, 2", g1, g2)
	}
	e, ok, err := s.GetConfigEntry("agents.a")
	if err != nil || !ok || e.ValueYAML != "command: y\n" || e.Generation != 2 || e.UpdatedBy != "u2" || e.UpdatedAt == 0 {
		t.Fatalf("get = %+v %v %v", e, ok, err)
	}
	if _, ok, _ := s.GetConfigEntry("nope"); ok {
		t.Fatal("missing path reported present")
	}
	// A failing callback rolls everything back.
	boom := errors.New("boom")
	err = s.WithConfigTx(func(tx ConfigTx) error {
		if _, err := tx.UpsertConfigEntry("agents.b", "v", "u"); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	if _, ok, _ := s.GetConfigEntry("agents.b"); ok {
		t.Fatal("rolled-back upsert is visible")
	}
	var deleted bool
	if err := s.WithConfigTx(func(tx ConfigTx) (err error) {
		deleted, err = tx.DeleteConfigEntry("agents.a")
		return err
	}); err != nil || !deleted {
		t.Fatalf("delete = %v %v", deleted, err)
	}
	// A re-created path starts over at generation 1.
	_ = s.WithConfigTx(func(tx ConfigTx) (err error) {
		g1, err = tx.UpsertConfigEntry("agents.a", "v", "u")
		return err
	})
	if g1 != 1 {
		t.Fatalf("generation after delete+upsert = %d, want 1", g1)
	}
}

func TestConfigStoreIDRoundTripAndValidation(t *testing.T) {
	s, _ := openTestDB(t)
	if _, ok, err := s.ConfigStoreID(); err != nil || ok {
		t.Fatalf("fresh id = %v %v", ok, err)
	}
	for _, bad := range []string{"", "1", "not-a-uuid", "6F9619FF-8B86-D011-B42D-00C04FC964FF", "00000000-0000-1000-8000-000000000000", "{" + NewStoreID() + "}"} {
		if _, err := s.SetConfigStoreID(bad); !errors.Is(err, ErrInvalidStoreID) {
			t.Errorf("SetConfigStoreID(%q) err = %v, want ErrInvalidStoreID", bad, err)
		}
	}
	id := NewStoreID()
	if w, err := s.SetConfigStoreID(id); err != nil || !w {
		t.Fatalf("first set = %v %v", w, err)
	}
	if w, err := s.SetConfigStoreID(NewStoreID()); err != nil || w {
		t.Fatalf("second set = %v %v, want not written", w, err)
	}
	if got, ok, err := s.ConfigStoreID(); err != nil || !ok || got != id {
		t.Fatalf("id = %q %v %v, want %q", got, ok, err, id)
	}
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM config_store_meta`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("meta rows = %d %v", n, err)
	}
}

// TestEveryTableIsClassified is the guard of the table classification: a table that
// exists in a fresh database but is on neither list fails here.
func TestEveryTableIsClassified(t *testing.T) {
	s, _ := openTestDB(t)
	tables, virtual, err := schemaTables(s.db)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range tables {
		if isInternalTable(name, virtual) {
			continue
		}
		if !classifiedTable(name) {
			t.Errorf("table %q is in neither bookkeepingTables nor userDataTables: register it in internal/jobstore/table_class.go "+
				"(bookkeeping when a fresh Open leaves rows in it, user data otherwise)", name)
		}
	}
	both := map[string]bool{}
	for _, n := range bookkeepingTables {
		both[n] = true
	}
	for _, n := range userDataTables {
		if both[n] {
			t.Errorf("table %q is on both lists", n)
		}
	}
}

func TestEveryListedTableExists(t *testing.T) {
	s, _ := openTestDB(t)
	tables, _, _ := schemaTables(s.db)
	have := map[string]bool{}
	for _, n := range tables {
		have[n] = true
	}
	for _, n := range append(append([]string{}, bookkeepingTables...), userDataTables...) {
		if !have[n] {
			t.Errorf("table %q is classified but a fresh database does not have it: remove it from table_class.go", n)
		}
	}
}

func TestInternalTableRule(t *testing.T) {
	virt := []string{"notes_fts"}
	for _, n := range []string{"sqlite_sequence", "sqlite_stat1", "notes_fts", "notes_fts_data", "notes_fts_idx", "notes_fts_content", "notes_fts_docsize", "notes_fts_config"} {
		if !isInternalTable(n, virt) {
			t.Errorf("%s should be internal", n)
		}
	}
	for _, n := range []string{"notes", "jobs"} {
		if isInternalTable(n, virt) {
			t.Errorf("%s should not be internal", n)
		}
	}
}

// A brand-new database must not look like it holds data: every table Open seeds is
// bookkeeping (or seed-filtered).
func TestFreshDatabaseHasNoData(t *testing.T) {
	s, path := openTestDB(t)
	if ok, err := s.HasData(); err != nil || ok {
		t.Fatalf("HasData on a fresh database = %v %v, want false", ok, err)
	}
	_ = s.Close()
	res, err := Probe(path)
	if err != nil || !res.Exists || res.HasData || res.StoreID != "" {
		t.Fatalf("Probe(fresh) = %+v %v", res, err)
	}
}

func TestHasDataTurnsTrueOnUserRows(t *testing.T) {
	s, _ := openTestDB(t)
	if err := s.WithConfigTx(func(tx ConfigTx) error {
		_, err := tx.UpsertConfigEntry("a", "v", "u")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.HasData(); err != nil || !ok {
		t.Fatalf("HasData with a config entry = %v %v", ok, err)
	}
	// The store id alone is bookkeeping.
	s2, _ := openTestDB(t)
	if _, err := s2.SetConfigStoreID(NewStoreID()); err != nil {
		t.Fatal(err)
	}
	if ok, _ := s2.HasData(); ok {
		t.Fatal("a store id alone must not count as data")
	}
}

func TestProbeAbsentFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nope.db")
	res, err := Probe(path)
	if err != nil || res.Exists {
		t.Fatalf("Probe(absent) = %+v %v", res, err)
	}
	if _, err := os.Stat(path); err == nil {
		t.Fatal("Probe created the file")
	}
}

func TestProbeReportsIDAndData(t *testing.T) {
	s, path := openTestDB(t)
	id := NewStoreID()
	if _, err := s.SetConfigStoreID(id); err != nil {
		t.Fatal(err)
	}
	if err := s.WithConfigTx(func(tx ConfigTx) error {
		_, err := tx.UpsertConfigEntry("a", "v", "u")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	res, err := Probe(path)
	if err != nil || !res.Exists || res.StoreID != id || !res.HasData {
		t.Fatalf("Probe = %+v %v", res, err)
	}
}

func TestProbeCorruptFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bad.db")
	if err := os.WriteFile(path, bytes.Repeat([]byte("this is not a sqlite database "), 200), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Probe(path); err == nil {
		t.Fatal("Probe(corrupt) returned no error")
	}
	if _, err := Probe(t.TempDir()); err == nil {
		t.Fatal("Probe(directory) returned no error")
	}
}

func dbFileSnapshot(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// Probe of an older release's database: no migration, no table creation, file bytes and
// the migration-visible state untouched.
func TestProbeOldSchemaDoesNotMigrate(t *testing.T) {
	matches, _ := filepath.Glob(filepath.Join("testdata", "schema-v*.sql"))
	if len(matches) == 0 {
		t.Fatal("no schema fixtures")
	}
	for _, fx := range matches {
		t.Run(filepath.Base(fx), func(t *testing.T) {
			ddl, err := os.ReadFile(fx)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), "old.db")
			raw, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := raw.Exec(string(ddl)); err != nil {
				t.Fatal(err)
			}
			if err := raw.Close(); err != nil {
				t.Fatal(err)
			}
			before := dbFileSnapshot(t, path)
			tablesBefore := tableSet(t, path)
			uvBefore := userVersion(t, path)

			res, err := Probe(path)
			if err != nil {
				t.Fatalf("Probe(old) = %v", err)
			}
			if !res.Exists || res.StoreID != "" || res.HasData {
				t.Fatalf("Probe(old) = %+v, want exists, no id, no data", res)
			}
			if after := dbFileSnapshot(t, path); !bytes.Equal(before, after) {
				t.Fatal("Probe changed the database file")
			}
			if got := tableSet(t, path); got != tablesBefore {
				t.Fatalf("Probe changed the table set:\n%s\nvs\n%s", tablesBefore, got)
			}
			// v0.222.0 is the first release whose schema has the config tables (still no
			// store id and no data, so the probe result above holds for it too).
			if preConfigStore(filepath.Base(fx)) && strings.Contains(tablesBefore, "config_entries") {
				t.Fatal("old fixture unexpectedly has config_entries")
			}
			if got := userVersion(t, path); got != uvBefore {
				t.Fatalf("user_version %d -> %d", uvBefore, got)
			}
		})
	}
}

func tableSet(t *testing.T, path string) string {
	t.Helper()
	raw, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	rows, err := raw.Query(`SELECT name || ':' || COALESCE(sql,'') FROM sqlite_master ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var sb strings.Builder
	for rows.Next() {
		var s string
		_ = rows.Scan(&s)
		sb.WriteString(s + "\n")
	}
	return sb.String()
}

func userVersion(t *testing.T, path string) int {
	t.Helper()
	raw, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	var v int
	if err := raw.QueryRow(`PRAGMA user_version`).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

// The probe must also leave a current-schema database alone (no schema statements run).
func TestProbeDoesNotMigrateCurrentDatabase(t *testing.T) {
	s, path := openTestDB(t)
	_ = s.Close()
	// Drop a table the current schema would re-create; a migrating probe would bring it back.
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`DROP TABLE config_entries`); err != nil {
		t.Fatal(err)
	}
	_ = raw.Close()
	if _, err := Probe(path); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(tableSet(t, path), "config_entries:") {
		t.Fatal("Probe re-created config_entries (it ran the schema)")
	}
}

// An upgraded database gains the two config tables and takes writes on them.
func TestOpenUpgradeAddsConfigTables(t *testing.T) {
	ddl, err := os.ReadFile(filepath.Join("testdata", "schema-v0.220.0.sql"))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "gofer.db")
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(string(ddl)); err != nil {
		t.Fatal(err)
	}
	_ = raw.Close()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if ok, err := s.HasData(); err != nil || ok {
		t.Fatalf("upgraded empty database HasData = %v %v", ok, err)
	}
	if _, err := s.SetConfigStoreID(NewStoreID()); err != nil {
		t.Fatal(err)
	}
	if err := s.WithConfigTx(func(tx ConfigTx) error {
		_, err := tx.UpsertConfigEntry("x", "v", "u")
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// preConfigStore reports whether a schema fixture (schema-vX.Y.Z.sql) is from a release
// before the config tables existed (v0.222.0).
func preConfigStore(name string) bool {
	var major, minor, patch int
	if _, err := fmt.Sscanf(name, "schema-v%d.%d.%d.sql", &major, &minor, &patch); err != nil {
		return true
	}
	return major == 0 && minor < 222
}
