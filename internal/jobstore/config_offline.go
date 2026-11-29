package jobstore

import (
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"
)

// Read-only and repair helpers of the offline commands (配置入库 P2 T5: `config store show
// --offline`, `config doctor --offline`, `config store rebuild --offline`). They are called
// with the database lock held, so no server writes beside them.

// ProbeSummary is Probe plus the row counts `config store show` prints.
type ProbeSummary struct {
	ProbeResult
	// Entries is the number of config_entries rows (0 when the table is absent).
	Entries int
	// Users is the number of auth_callers rows (0 when the table is absent).
	Users int
}

// openReadOnly opens an existing database file with mode=ro on one connection. The file
// must exist; nothing is created, migrated or written.
func openReadOnly(path string) (*sql.DB, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, errors.New("jobstore: empty db path")
	}
	fi, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("jobstore: database %q does not exist: %w", path, err)
		}
		return nil, fmt.Errorf("jobstore: open %q: %w", path, err)
	}
	if fi.IsDir() {
		return nil, fmt.Errorf("jobstore: open %q: is a directory", path)
	}
	db, err := sql.Open("sqlite", fmt.Sprintf("file:%s?mode=ro&_pragma=busy_timeout(%d)", path, busyTimeoutMS))
	if err != nil {
		return nil, fmt.Errorf("jobstore: open %q: %w", path, err)
	}
	db.SetMaxOpenConns(1)
	return db, nil
}

// ProbeCounts is Probe plus the entry and user counts, read-only.
func ProbeCounts(path string) (ProbeSummary, error) {
	res, err := Probe(path)
	if err != nil {
		return ProbeSummary{}, err
	}
	out := ProbeSummary{ProbeResult: res}
	if !res.Exists {
		return out, nil
	}
	db, err := openReadOnly(path)
	if err != nil {
		return ProbeSummary{}, err
	}
	defer db.Close()
	tables, _, err := schemaTables(db)
	if err != nil {
		return ProbeSummary{}, fmt.Errorf("jobstore: probe %q: %w", path, err)
	}
	for _, c := range []struct {
		table string
		dst   *int
	}{{"config_entries", &out.Entries}, {"auth_callers", &out.Users}} {
		if !slices.Contains(tables, c.table) {
			continue
		}
		if err := db.QueryRow(`SELECT COUNT(*) FROM ` + c.table).Scan(c.dst); err != nil {
			return ProbeSummary{}, fmt.Errorf("jobstore: count %s in %q: %w", c.table, path, err)
		}
	}
	return out, nil
}

// ReadConfigEntriesReadOnly lists every config entry of an existing database without
// opening it read-write. A database without the table reads as no entries.
func ReadConfigEntriesReadOnly(path string) ([]ConfigEntry, error) {
	db, err := openReadOnly(path)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	tables, _, err := schemaTables(db)
	if err != nil {
		return nil, fmt.Errorf("jobstore: read config entries of %q: %w", path, err)
	}
	if !slices.Contains(tables, "config_entries") {
		return nil, nil
	}
	return listConfigEntries(db)
}

// ReplaceConfigStoreID makes id the store id, replacing a previous one. It is the rebuild
// path only (a database without data whose binding is being renewed); SetConfigStoreID
// never overwrites.
func (s *Store) ReplaceConfigStoreID(id string) error {
	if err := ValidateStoreID(id); err != nil {
		return err
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("jobstore: replace config store id: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`DELETE FROM config_store_meta`); err != nil {
		return fmt.Errorf("jobstore: replace config store id: %w", err)
	}
	if _, err := tx.Exec(`INSERT INTO config_store_meta (id, created_at) VALUES (?, ?)`, id, s.unixNow()); err != nil {
		return fmt.Errorf("jobstore: replace config store id: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("jobstore: replace config store id: %w", err)
	}
	return nil
}
