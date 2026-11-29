package jobstore

import (
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
)

// ProbeResult is what Probe learned about a database file.
type ProbeResult struct {
	// Exists is false when the file is absent.
	Exists bool
	// StoreID is the config_store_id ("" when the database has none, including a database
	// that predates config_store_meta).
	StoreID string
	// HasData is true when any user data table holds rows (see the table classification).
	HasData bool
}

// Probe inspects the database at path read-only: it opens with mode=ro, never creates the
// file, never applies the schema or migrations, and never writes. A table the database
// lacks (a database from a release before config_store_meta) reads as "no id / no data".
// An absent file is Exists=false with no error; a corrupt or unreadable file is an error.
//
// SQLite may create the -shm file next to a WAL database even for a read-only open; that
// side effect is accepted (design). OpenExistingForRepair is read-write and requires
// auth_callers, so it cannot serve as a probe.
func Probe(path string) (ProbeResult, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return ProbeResult{}, errors.New("jobstore: empty db path")
	}
	fi, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return ProbeResult{}, nil
	}
	if err != nil {
		return ProbeResult{}, fmt.Errorf("jobstore: probe %q: %w", path, err)
	}
	if fi.IsDir() {
		return ProbeResult{}, fmt.Errorf("jobstore: probe %q: is a directory", path)
	}
	dsn := fmt.Sprintf("file:%s?mode=ro&_pragma=busy_timeout(%d)", path, busyTimeoutMS)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return ProbeResult{}, fmt.Errorf("jobstore: probe %q: %w", path, err)
	}
	defer db.Close()
	// One connection: a probe is a handful of reads, and a single connection keeps the
	// read-only open from racing a second one.
	db.SetMaxOpenConns(1)
	res := ProbeResult{Exists: true}
	tables, _, err := schemaTables(db)
	if err != nil {
		return ProbeResult{}, fmt.Errorf("jobstore: probe %q: %w", path, err)
	}
	for _, t := range tables {
		if t != "config_store_meta" {
			continue
		}
		if err := db.QueryRow(`SELECT id FROM config_store_meta LIMIT 1`).Scan(&res.StoreID); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return ProbeResult{}, fmt.Errorf("jobstore: probe %q: read store id: %w", path, err)
		}
	}
	res.HasData, err = hasUserData(db)
	if err != nil {
		return ProbeResult{}, fmt.Errorf("jobstore: probe %q: %w", path, err)
	}
	return res, nil
}
