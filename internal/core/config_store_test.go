package core

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gookit/goutil/x/assert"

	"github.com/inhere/gofer/internal/agent"
	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/jobstore"
)

// markedDeployment builds a store-mode deployment: a database holding the store id and the
// given entries, and a configuration file with the marker pointing at it.
type markedDeployment struct {
	cfgPath string
	dbPath  string
	id      string
}

func newMarkedDeployment(t *testing.T, entries map[string]string, extraFile string) markedDeployment {
	t.Helper()
	dir := t.TempDir()
	d := markedDeployment{dbPath: filepath.Join(dir, "gofer.db"), cfgPath: filepath.Join(dir, "config.yaml"), id: jobstore.NewStoreID()}
	st, err := jobstore.Open(d.dbPath)
	assert.NoErr(t, err)
	_, err = st.SetConfigStoreID(d.id)
	assert.NoErr(t, err)
	assert.NoErr(t, st.WithConfigTx(func(tx jobstore.ConfigTx) error {
		for p, v := range entries {
			if _, err := tx.UpsertConfigEntry(p, v, "test"); err != nil {
				return err
			}
		}
		return nil
	}))
	assert.NoErr(t, st.Close())
	d.writeFile(t, d.id, extraFile)
	return d
}

func (d markedDeployment) writeFile(t *testing.T, id, extra string) {
	t.Helper()
	body := fmt.Sprintf("config_store:\n  id: %s\nstorage:\n  db_path: %s\nserver:\n  token: tok\n%s", id, filepath.ToSlash(d.dbPath), extra)
	assert.NoErr(t, os.WriteFile(d.cfgPath, []byte(body), 0o600))
}

func (d markedDeployment) load(t *testing.T) *config.Config {
	t.Helper()
	cfg, _, err := config.Load(d.cfgPath)
	assert.NoErr(t, err)
	return cfg
}

func (d markedDeployment) upsert(t *testing.T, st *jobstore.Store, path, value string) {
	t.Helper()
	assert.NoErr(t, st.WithConfigTx(func(tx jobstore.ConfigTx) error {
		_, err := tx.UpsertConfigEntry(path, value, "test")
		return err
	}))
}

// schemaDump lists the tables and indexes of a database file, read-only.
func schemaDump(t *testing.T, path string) string {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	assert.NoErr(t, err)
	defer db.Close()
	rows, err := db.Query(`SELECT type || ':' || name FROM sqlite_master ORDER BY 1`)
	assert.NoErr(t, err)
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		assert.NoErr(t, rows.Scan(&s))
		out = append(out, s)
	}
	return strings.Join(out, "\n")
}

// oldSchemaDB builds a database from a previous release's schema (no config tables).
func oldSchemaDB(t *testing.T) string {
	t.Helper()
	ddl, err := os.ReadFile(filepath.Join("..", "jobstore", "testdata", "schema-v0.220.0.sql"))
	assert.NoErr(t, err)
	path := filepath.Join(t.TempDir(), "old.db")
	db, err := sql.Open("sqlite", path)
	assert.NoErr(t, err)
	_, err = db.Exec(string(ddl))
	assert.NoErr(t, err)
	assert.NoErr(t, db.Close())
	return path
}

func TestPrepareServerStoreMergesEntries(t *testing.T) {
	d := newMarkedDeployment(t, map[string]string{
		"projects.p1":     "host_path: /srv/p1\n",
		"server.language": "zh",
	}, "")
	merged, st, err := PrepareServerStore(d.load(t), d.cfgPath)
	assert.NoErr(t, err)
	defer st.Close()
	assert.Eq(t, "/srv/p1", merged.Projects["p1"].HostPath)
	assert.Eq(t, config.EntrySourceDB, merged.EntrySource("projects.p1"))
	assert.True(t, merged.HasStoreMarker())
}

// File mode never reads config_entries: even an unusable row there does not matter.
func TestPrepareServerStoreFileModeDoesNotReadEntries(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "gofer.db")
	st, err := jobstore.Open(dbPath)
	assert.NoErr(t, err)
	assert.NoErr(t, st.WithConfigTx(func(tx jobstore.ConfigTx) error {
		_, err := tx.UpsertConfigEntry("server.addr", "9.9.9.9:1", "test")
		return err
	}))
	assert.NoErr(t, st.Close())
	path := filepath.Join(dir, "config.yaml")
	assert.NoErr(t, os.WriteFile(path, []byte("storage:\n  db_path: "+filepath.ToSlash(dbPath)+"\nserver:\n  token: tok\n"), 0o600))
	cfg, _, err := config.Load(path)
	assert.NoErr(t, err)
	merged, st2, err := PrepareServerStore(cfg, path)
	assert.NoErr(t, err)
	defer st2.Close()
	assert.True(t, merged == cfg, "file mode must hand the loaded config back")
	assert.Eq(t, "", string(merged.EntrySource("server.addr")))
}

func TestPrepareServerStoreRefusesMissingDatabaseWithoutCreatingIt(t *testing.T) {
	d := newMarkedDeployment(t, nil, "")
	assert.NoErr(t, os.Remove(d.dbPath))
	_, st, err := PrepareServerStore(d.load(t), d.cfgPath)
	assert.Err(t, err)
	assert.Nil(t, st)
	assert.Contains(t, err.Error(), "config store rebuild --offline")
	_, statErr := os.Stat(d.dbPath)
	assert.True(t, os.IsNotExist(statErr), "a refused start must not create the database")
}

func TestPrepareServerStoreRefusesIDMismatch(t *testing.T) {
	d := newMarkedDeployment(t, map[string]string{"projects.p1": "host_path: /x\n"}, "")
	d.writeFile(t, jobstore.NewStoreID(), "")
	_, st, err := PrepareServerStore(d.load(t), d.cfgPath)
	assert.Err(t, err)
	assert.Nil(t, st)
	assert.Contains(t, err.Error(), "another configuration store")
}

func TestPrepareServerStoreRefusesNonUUIDMarker(t *testing.T) {
	d := newMarkedDeployment(t, nil, "")
	d.writeFile(t, "42", "")
	_, st, err := PrepareServerStore(d.load(t), d.cfgPath)
	assert.Err(t, err)
	assert.Nil(t, st)
	assert.Contains(t, err.Error(), "config_store.id")
}

func TestPrepareServerStoreBadEntryNamesItsPath(t *testing.T) {
	d := newMarkedDeployment(t, map[string]string{
		"projects.good": "host_path: /ok\n",
		"agents.bad":    "type: [1, 2]\n",
	}, "")
	_, st, err := PrepareServerStore(d.load(t), d.cfgPath)
	assert.Err(t, err)
	assert.Nil(t, st)
	assert.Contains(t, err.Error(), `"agents.bad"`)
	assert.Contains(t, err.Error(), "config entry rm")
}

// A disabled stored user stays in the merged snapshot as disabled (it can never authenticate).
func TestPrepareServerStoreDisabledStoredCallerStaysDisabled(t *testing.T) {
	d := newMarkedDeployment(t, nil, "")
	st, err := jobstore.Open(d.dbPath)
	assert.NoErr(t, err)
	assert.NoErr(t, st.WithCallerTx(func(tx jobstore.CallerTx) error {
		return tx.InsertCallerTx(jobstore.StoredCaller{ID: "ci", Name: "CI", TokenHash: strings.Repeat("ab", 32), TokenHint: "gct_…beef", DisabledAt: 5, CreatedBy: "t"})
	}))
	assert.NoErr(t, st.Close())
	merged, st2, err := PrepareServerStore(d.load(t), d.cfgPath)
	assert.NoErr(t, err)
	defer st2.Close()
	found := false
	for _, cc := range merged.Server.Callers {
		if cc.ID == "ci" {
			found = true
			assert.True(t, cc.Disabled, "a disabled stored caller must stay disabled after the merge")
		}
	}
	assert.True(t, found)
}

func buildStoreMode(t *testing.T, d markedDeployment) (*Core, *jobstore.Store) {
	t.Helper()
	merged, st, err := PrepareServerStore(d.load(t), d.cfgPath)
	assert.NoErr(t, err)
	cr, err := Build(merged, WithConfigPath(d.cfgPath), WithAgentDetector(agent.NoopDetector{}), WithStore(st))
	assert.NoErr(t, err)
	t.Cleanup(func() { _ = cr.Close() })
	return cr, st
}

func TestReloadPicksUpStoredEntries(t *testing.T) {
	d := newMarkedDeployment(t, map[string]string{"projects.p1": "host_path: /srv/p1\n"}, "")
	cr, st := buildStoreMode(t, d)
	assert.Eq(t, "/srv/p1", cr.Config().Projects["p1"].HostPath)
	d.upsert(t, st, "projects.p2", "host_path: /srv/p2\n")
	res, err := cr.ReloadDetailed(d.cfgPath)
	assert.NoErr(t, err)
	assert.Eq(t, "/srv/p2", cr.Config().Projects["p2"].HostPath)
	assert.Eq(t, cr.Snapshot().Rev, res.Rev)
}

// A failed read of config_entries fails the whole reload and keeps the old snapshot: it is
// never read as "no entries" (that would delete every stored project from the live config).
func TestReloadKeepsSnapshotWhenEntriesCannotBeRead(t *testing.T) {
	d := newMarkedDeployment(t, map[string]string{"projects.p1": "host_path: /srv/p1\n"}, "")
	cr, st := buildStoreMode(t, d)
	before := cr.Snapshot()
	assert.NoErr(t, st.Close())
	_, err := cr.ReloadDetailed(d.cfgPath)
	assert.Err(t, err)
	after := cr.Snapshot()
	assert.Eq(t, before.Rev, after.Rev)
	assert.True(t, before.Cfg == after.Cfg)
	assert.Eq(t, "/srv/p1", cr.Config().Projects["p1"].HostPath)
}

func TestReloadRefusesWhenMarkerIDNoLongerMatches(t *testing.T) {
	d := newMarkedDeployment(t, map[string]string{"projects.p1": "host_path: /srv/p1\n"}, "")
	cr, _ := buildStoreMode(t, d)
	before := cr.Snapshot()
	d.writeFile(t, jobstore.NewStoreID(), "")
	_, err := cr.ReloadDetailed(d.cfgPath)
	assert.Err(t, err)
	assert.Contains(t, err.Error(), "another configuration store")
	assert.Eq(t, before.Rev, cr.Snapshot().Rev)
}

func TestReloadRejectsInvalidStoredEntryAndKeepsSnapshot(t *testing.T) {
	d := newMarkedDeployment(t, map[string]string{"projects.p1": "host_path: /srv/p1\n"}, "")
	cr, st := buildStoreMode(t, d)
	before := cr.Snapshot()
	d.upsert(t, st, "agents.broken", "comand: nope\n")
	_, err := cr.ReloadDetailed(d.cfgPath)
	assert.Err(t, err)
	assert.Contains(t, err.Error(), `"agents.broken"`)
	assert.Eq(t, before.Rev, cr.Snapshot().Rev)
}

// Store-mode configuration writes are refused until the write split exists (T4); the file
// mode keeps writing (covered by the existing Update tests).
func TestUpdateRefusedInStoreMode(t *testing.T) {
	d := newMarkedDeployment(t, map[string]string{"projects.p1": "host_path: /srv/p1\n"}, "")
	cr, _ := buildStoreMode(t, d)
	before := cr.Snapshot()
	err := cr.Update(func(next *config.Config) error {
		next.Server.Language = "en"
		return nil
	})
	assert.ErrIs(t, err, ErrStoreWritesDisabled)
	assert.Eq(t, before.Rev, cr.Snapshot().Rev)
}

func TestPrepareStandaloneStoreIsReadOnly(t *testing.T) {
	d := newMarkedDeployment(t, map[string]string{"projects.p1": "host_path: /srv/p1\n"}, "")
	before := schemaDump(t, d.dbPath)
	merged, st, err := PrepareStandaloneStore(d.load(t), d.cfgPath)
	assert.NoErr(t, err)
	assert.Nil(t, st)
	assert.Eq(t, "/srv/p1", merged.Projects["p1"].HostPath)
	assert.Eq(t, before, schemaDump(t, d.dbPath))
}

// On a database from before the config tables a marked configuration is refused, and the
// database is not touched (no migration, no new tables).
func TestPrepareStandaloneStoreDoesNotMigrateOldDatabase(t *testing.T) {
	old := oldSchemaDB(t)
	before := schemaDump(t, old)
	path := filepath.Join(t.TempDir(), "config.yaml")
	assert.NoErr(t, os.WriteFile(path, []byte(fmt.Sprintf("config_store:\n  id: %s\nstorage:\n  db_path: %s\nserver:\n  token: tok\n", jobstore.NewStoreID(), filepath.ToSlash(old))), 0o600))
	cfg, _, err := config.Load(path)
	assert.NoErr(t, err)
	_, st, err := PrepareStandaloneStore(cfg, path)
	assert.Err(t, err)
	assert.Nil(t, st)
	assert.Eq(t, before, schemaDump(t, old))
}

func TestPrepareStandaloneStoreRefusesMissingDatabase(t *testing.T) {
	d := newMarkedDeployment(t, nil, "")
	assert.NoErr(t, os.Remove(d.dbPath))
	_, st, err := PrepareStandaloneStore(d.load(t), d.cfgPath)
	assert.Err(t, err)
	assert.Nil(t, st)
	_, statErr := os.Stat(d.dbPath)
	assert.True(t, os.IsNotExist(statErr))
}

// ReadOnlyMerge (the upgrade pre-flight): file mode on an old-schema database reads no
// stored callers, passes, and leaves the database as it was.
func TestReadOnlyMergeFileModeOldDatabase(t *testing.T) {
	old := oldSchemaDB(t)
	before := schemaDump(t, old)
	path := filepath.Join(t.TempDir(), "config.yaml")
	assert.NoErr(t, os.WriteFile(path, []byte("storage:\n  db_path: "+filepath.ToSlash(old)+"\nserver:\n  token: tok\n"), 0o600))
	cfg, _, err := config.Load(path)
	assert.NoErr(t, err)
	_, err = ReadOnlyMerge(cfg, path)
	assert.NoErr(t, err)
	assert.Eq(t, before, schemaDump(t, old))
}

func TestReadOnlyMergeValidatesStoredEntries(t *testing.T) {
	d := newMarkedDeployment(t, map[string]string{"agents.a": "type: exec\nfallback_agents: [missing]\n"}, "")
	_, err := ReadOnlyMerge(d.load(t), d.cfgPath)
	assert.Err(t, err)
	assert.Contains(t, err.Error(), "missing")
	good := newMarkedDeployment(t, map[string]string{"projects.p1": "host_path: /x\n"}, "")
	merged, err := ReadOnlyMerge(good.load(t), good.cfgPath)
	assert.NoErr(t, err)
	assert.Eq(t, "/x", merged.Projects["p1"].HostPath)
}

// The entries read fails while the store id still reads (config_entries is gone): the
// reload fails and keeps the old snapshot instead of publishing a configuration without
// the stored entries.
func TestReloadKeepsSnapshotWhenOnlyEntriesReadFails(t *testing.T) {
	d := newMarkedDeployment(t, map[string]string{"projects.p1": "host_path: /srv/p1\n"}, "")
	cr, _ := buildStoreMode(t, d)
	before := cr.Snapshot()
	raw, err := sql.Open("sqlite", d.dbPath)
	assert.NoErr(t, err)
	_, err = raw.Exec(`DROP TABLE config_entries`)
	assert.NoErr(t, err)
	assert.NoErr(t, raw.Close())
	_, err = cr.ReloadDetailed(d.cfgPath)
	assert.Err(t, err)
	assert.Contains(t, err.Error(), "read configuration entries")
	after := cr.Snapshot()
	assert.Eq(t, before.Rev, after.Rev)
	assert.Eq(t, "/srv/p1", cr.Config().Projects["p1"].HostPath)
}
