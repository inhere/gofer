package servicemgr

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inhere/gofer/internal/jobstore"
)

func upgradeSchemaDump(t *testing.T, path string) string {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.Query(`SELECT type || ':' || name FROM sqlite_master ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return strings.Join(out, "\n")
}

// previousReleaseDB builds a database from a previous release's schema: it has no config tables.
func previousReleaseDB(t *testing.T) string {
	t.Helper()
	ddl, err := os.ReadFile(filepath.Join("..", "jobstore", "testdata", "schema-v0.220.0.sql"))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "old.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(string(ddl)); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func writeUpgradeConfig(t *testing.T, marker, dbPath string) string {
	t.Helper()
	body := "storage:\n  db_path: " + filepath.ToSlash(dbPath) + "\nserver:\n  token: tok\n"
	if marker != "" {
		body = "config_store:\n  id: " + marker + "\n" + body
	}
	p := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// The pre-flight is read-only: on a database from before the config tables the file mode
// passes and the database keeps its schema (no migration, no new tables).
func TestCheckUpgradeConfigIsReadOnlyOnOldSchema(t *testing.T) {
	db := previousReleaseDB(t)
	before := upgradeSchemaDump(t, db)
	if err := checkUpgradeConfig(writeUpgradeConfig(t, "", db)); err != nil {
		t.Fatalf("file mode on an old database must pass: %v", err)
	}
	if after := upgradeSchemaDump(t, db); after != before {
		t.Fatalf("the pre-flight changed the database schema:\n%s\n---\n%s", before, after)
	}
	// With the marker the missing tables are an error, and still nothing is created.
	if err := checkUpgradeConfig(writeUpgradeConfig(t, jobstore.NewStoreID(), db)); err == nil {
		t.Fatal("a marked configuration on a database without the config tables must be refused")
	}
	if after := upgradeSchemaDump(t, db); after != before {
		t.Fatal("the refused pre-flight changed the database schema")
	}
}

// The merged configuration is validated: a stored entry that no longer passes stops the
// upgrade, naming the entry.
func TestCheckUpgradeConfigValidatesStoredEntries(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "gofer.db")
	st, err := jobstore.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	id := jobstore.NewStoreID()
	if _, err := st.SetConfigStoreID(id); err != nil {
		t.Fatal(err)
	}
	put := func(path, value string) {
		if err := st.WithConfigTx(func(tx jobstore.ConfigTx) error {
			_, err := tx.UpsertConfigEntry(path, value, "test")
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	put("projects.p1", "host_path: /srv/p1\n")
	defer st.Close()
	cfgPath := writeUpgradeConfig(t, id, dbPath)
	if err := checkUpgradeConfig(cfgPath); err != nil {
		t.Fatalf("valid stored entries: %v", err)
	}
	put("agents.broken", "comand: nope\n")
	err = checkUpgradeConfig(cfgPath)
	if err == nil || !strings.Contains(err.Error(), "agents.broken") {
		t.Fatalf("an invalid stored entry must stop the upgrade and be named: %v", err)
	}
	// A wrong store id is refused too.
	if err := checkUpgradeConfig(writeUpgradeConfig(t, jobstore.NewStoreID(), dbPath)); err == nil {
		t.Fatal("a store id mismatch must be refused")
	}
}
