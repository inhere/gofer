package jobstore

import (
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"

	"github.com/inhere/gofer/internal/config"
)

// StoredConfig is what ReadStoredConfig learned about the configuration a database holds
// (配置入库 P2 T3): the store id, the stored entries and the stored callers. It is the
// input of the READ-ONLY merge (standalone mcp, the managed-upgrade pre-flight); the
// serve process reads the same facts through its own, read-write Store.
type StoredConfig struct {
	// Exists is false when the file is absent (nothing else is filled in).
	Exists bool
	// StoreID is the config_store_id ("" when the table is missing or holds no row).
	StoreID string
	// Entries are the config_entries rows ordered by path (a missing table reads as none).
	Entries []ConfigEntry
	// HasEntriesTable / HasCallersTable / HasMetaTable say which tables the database has
	// (a database from before the P2 / P1 releases lacks them).
	HasEntriesTable, HasCallersTable, HasMetaTable bool
	// Callers are the auth_callers rows in creation order (a missing table reads as none).
	Callers []StoredCaller
}

// ConfigEntryInputs projects the entries onto the config layer's input type.
func (c StoredConfig) ConfigEntryInputs() []config.Entry {
	out := make([]config.Entry, 0, len(c.Entries))
	for _, e := range c.Entries {
		out = append(out, config.Entry{Path: e.Path, ValueYAML: e.ValueYAML})
	}
	return out
}

// CallerInputs projects the callers onto the config layer's input type.
func (c StoredConfig) CallerInputs() []config.StoredCallerInput {
	out := make([]config.StoredCallerInput, 0, len(c.Callers))
	for _, r := range c.Callers {
		out = append(out, config.StoredCallerInput{
			ID: r.ID, Name: r.Name, TokenHash: r.TokenHash, TokenHint: r.TokenHint,
			LimitsJSON: r.LimitsJSON, CeilingYAML: r.CeilingYAML,
			DisabledAt: r.DisabledAt, SupersededAt: r.SupersededAt, ExpiresAt: r.ExpiresAt,
		})
	}
	return out
}

// ReadStoredConfig reads the stored configuration of the database at path WITHOUT writing
// to it: the file is opened with mode=ro, never created, never migrated, and no lock is
// taken (it coexists with a running server, like Probe). A table the database lacks reads
// as empty; a read that fails is an error, never "nothing stored".
//
// The queries use only the columns that exist since each table was introduced:
// config_entries(path, value_yaml), config_store_meta(id) and the auth_callers columns of
// the first release that had the table (id … superseded_at; expires_at, added later, is not
// read), so a database written by an older or newer release answers the same way.
func ReadStoredConfig(path string) (StoredConfig, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return StoredConfig{}, errors.New("jobstore: empty db path")
	}
	fi, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return StoredConfig{}, nil
	}
	if err != nil {
		return StoredConfig{}, fmt.Errorf("jobstore: read stored config %q: %w", path, err)
	}
	if fi.IsDir() {
		return StoredConfig{}, fmt.Errorf("jobstore: read stored config %q: is a directory", path)
	}
	db, err := sql.Open("sqlite", fmt.Sprintf("file:%s?mode=ro&_pragma=busy_timeout(%d)", path, busyTimeoutMS))
	if err != nil {
		return StoredConfig{}, fmt.Errorf("jobstore: read stored config %q: %w", path, err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	res := StoredConfig{Exists: true}
	tables, _, err := schemaTables(db)
	if err != nil {
		return StoredConfig{}, fmt.Errorf("jobstore: read stored config %q: %w", path, err)
	}
	res.HasEntriesTable = slices.Contains(tables, "config_entries")
	res.HasCallersTable = slices.Contains(tables, "auth_callers")
	res.HasMetaTable = slices.Contains(tables, "config_store_meta")
	if slices.Contains(tables, "config_store_meta") {
		if err := db.QueryRow(`SELECT id FROM config_store_meta LIMIT 1`).Scan(&res.StoreID); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return StoredConfig{}, fmt.Errorf("jobstore: read stored config %q: store id: %w", path, err)
		}
	}
	if slices.Contains(tables, "config_entries") {
		rows, err := db.Query(`SELECT path, value_yaml FROM config_entries ORDER BY path`)
		if err != nil {
			return StoredConfig{}, fmt.Errorf("jobstore: read stored config %q: entries: %w", path, err)
		}
		for rows.Next() {
			var e ConfigEntry
			if err := rows.Scan(&e.Path, &e.ValueYAML); err != nil {
				_ = rows.Close()
				return StoredConfig{}, fmt.Errorf("jobstore: read stored config %q: entries: %w", path, err)
			}
			res.Entries = append(res.Entries, e)
		}
		err = rows.Err()
		_ = rows.Close()
		if err != nil {
			return StoredConfig{}, fmt.Errorf("jobstore: read stored config %q: entries: %w", path, err)
		}
	}
	if slices.Contains(tables, "auth_callers") {
		rows, err := db.Query(`SELECT id, COALESCE(name,''), COALESCE(token_hash,''), COALESCE(token_hint,''),
  COALESCE(limits_json,''), COALESCE(ceiling_yaml,''), COALESCE(disabled_at,0), COALESCE(superseded_at,0)
  FROM auth_callers ORDER BY created_at, id`)
		if err != nil {
			return StoredConfig{}, fmt.Errorf("jobstore: read stored config %q: callers: %w", path, err)
		}
		for rows.Next() {
			var c StoredCaller
			if err := rows.Scan(&c.ID, &c.Name, &c.TokenHash, &c.TokenHint, &c.LimitsJSON, &c.CeilingYAML, &c.DisabledAt, &c.SupersededAt); err != nil {
				_ = rows.Close()
				return StoredConfig{}, fmt.Errorf("jobstore: read stored config %q: callers: %w", path, err)
			}
			res.Callers = append(res.Callers, c)
		}
		err = rows.Err()
		_ = rows.Close()
		if err != nil {
			return StoredConfig{}, fmt.Errorf("jobstore: read stored config %q: callers: %w", path, err)
		}
	}
	return res, nil
}
