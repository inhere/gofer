package jobstore

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
)

// 配置入库 P2 的两张表（设计 docs/design/2026-11-03-config-into-db-design.md §架构、
// 计划 docs/plans/2026-11-29-config-into-db-p2p3-plan.md T2）：
//
//   - config_entries 是配置条目的权威存储：一行一个配置路径，值是该路径下的 YAML 文本
//     （G022：本层只存事实，解析与校验由 config 层负责），generation 在每次改写时自增。
//   - config_store_meta 是「库的身份」：一库至多一行（config_store_id），配置文件里的
//     存储标记与它核对，库丢失或路径写错时拒绝启动。
//
// 两张都是新表（G057：追加到基础 schema，没有旧库要 ALTER）。时间列沿用本仓库的惯例：
// 整数 unix 秒。

var configStoreSchema = []string{
	`CREATE TABLE IF NOT EXISTS config_entries (
  path        TEXT PRIMARY KEY,
  value_yaml  TEXT NOT NULL,
  generation  INTEGER NOT NULL,
  updated_by  TEXT NOT NULL,
  updated_at  INTEGER NOT NULL DEFAULT 0
)`,
	`CREATE TABLE IF NOT EXISTS config_store_meta (
  id         TEXT NOT NULL,
  created_at INTEGER NOT NULL DEFAULT 0
)`,
}

func init() { schemaStmts = append(schemaStmts, configStoreSchema...) }

// ConfigEntry is one config_entries row, verbatim.
type ConfigEntry struct {
	Path      string
	ValueYAML string
	// Generation starts at 1 and grows by one on every rewrite of the path.
	Generation int64
	UpdatedBy  string
	// UpdatedAt is unix seconds.
	UpdatedAt int64
}

// ErrInvalidStoreID reports a config_store_id that is not a canonical uuid v4 string.
var ErrInvalidStoreID = errors.New("config store id must be a lowercase uuid v4 string")

// ValidateStoreID accepts only the canonical 36-character lowercase uuid v4 form, so the
// id written into the database and the marker in the configuration file always compare
// byte for byte.
func ValidateStoreID(id string) error {
	u, err := uuid.Parse(id)
	if err != nil || u.Version() != 4 || u.String() != id {
		return fmt.Errorf("%w: %q", ErrInvalidStoreID, id)
	}
	return nil
}

// NewStoreID returns a fresh uuid v4 string for SetConfigStoreID.
func NewStoreID() string { return uuid.NewString() }

const selectConfigEntryCols = `SELECT path, value_yaml, generation, updated_by, COALESCE(updated_at,0) FROM config_entries`

func scanConfigEntry(sc rowScanner) (ConfigEntry, error) {
	var e ConfigEntry
	err := sc.Scan(&e.Path, &e.ValueYAML, &e.Generation, &e.UpdatedBy, &e.UpdatedAt)
	return e, err
}

// ListConfigEntries returns every entry ordered by path. An empty result is a real answer
// (nothing stored); an error must never be read as "no entries".
func (s *Store) ListConfigEntries() ([]ConfigEntry, error) {
	return listConfigEntries(s.db)
}

func listConfigEntries(q callerQueryer) ([]ConfigEntry, error) {
	rows, err := q.Query(selectConfigEntryCols + ` ORDER BY path`)
	if err != nil {
		return nil, fmt.Errorf("jobstore: list config entries: %w", err)
	}
	defer rows.Close()
	var out []ConfigEntry
	for rows.Next() {
		e, err := scanConfigEntry(rows)
		if err != nil {
			return nil, fmt.Errorf("jobstore: scan config entry: %w", err)
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("jobstore: list config entries: %w", err)
	}
	return out, nil
}

// GetConfigEntry reads one entry; a missing path answers ok=false with no error.
func (s *Store) GetConfigEntry(path string) (ConfigEntry, bool, error) {
	return getConfigEntry(s.db, path)
}

func getConfigEntry(q callerQueryer, path string) (ConfigEntry, bool, error) {
	e, err := scanConfigEntry(q.QueryRow(selectConfigEntryCols+` WHERE path = ?`, path))
	if errors.Is(err, sql.ErrNoRows) {
		return ConfigEntry{}, false, nil
	}
	if err != nil {
		return ConfigEntry{}, false, fmt.Errorf("jobstore: get config entry %q: %w", path, err)
	}
	return e, true, nil
}

// ConfigTx is the handle WithConfigTx hands to its callback. Like CallerTx it does not take
// writeMu itself: WithConfigTx holds it for the whole callback.
type ConfigTx interface {
	// ListConfigEntries re-reads every entry inside the transaction.
	ListConfigEntries() ([]ConfigEntry, error)
	// GetConfigEntry reads one entry inside the transaction.
	GetConfigEntry(path string) (ConfigEntry, bool, error)
	// UpsertConfigEntry writes the entry and returns its new generation (1 for a new
	// path, previous+1 otherwise).
	UpsertConfigEntry(path, valueYAML, updatedBy string) (int64, error)
	// DeleteConfigEntry removes the entry; deleted=false when the path was not stored.
	DeleteConfigEntry(path string) (deleted bool, err error)
	// InsertConfigAudit appends one audit line to THIS transaction.
	InsertConfigAudit(e ConfigAuditEntry) error
	// Now is the store clock the transaction writes (unix seconds).
	Now() int64
}

type configTx struct {
	tx  *sql.Tx
	now int64
}

// WithConfigTx runs fn inside ONE write transaction under writeMu: every write fn performs
// (entries and audit lines) is committed together or not at all.
func (s *Store) WithConfigTx(fn func(tx ConfigTx) error) error {
	if fn == nil {
		return errors.New("jobstore: with config tx: nil callback")
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("jobstore: begin config tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := fn(&configTx{tx: tx, now: s.unixNow()}); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("jobstore: commit config tx: %w", err)
	}
	return nil
}

func (t *configTx) ListConfigEntries() ([]ConfigEntry, error) { return listConfigEntries(t.tx) }

func (t *configTx) GetConfigEntry(path string) (ConfigEntry, bool, error) {
	return getConfigEntry(t.tx, path)
}

func (t *configTx) Now() int64 { return t.now }

func (t *configTx) InsertConfigAudit(e ConfigAuditEntry) error {
	if e.At == 0 {
		e.At = t.now
	}
	return insertConfigAuditRow(t.tx, e)
}

func (t *configTx) UpsertConfigEntry(path, valueYAML, updatedBy string) (int64, error) {
	if strings.TrimSpace(path) == "" {
		return 0, errors.New("jobstore: upsert config entry: empty path")
	}
	if _, err := t.tx.Exec(`INSERT INTO config_entries (path, value_yaml, generation, updated_by, updated_at)
  VALUES (?,?,1,?,?)
  ON CONFLICT(path) DO UPDATE SET value_yaml = excluded.value_yaml,
    generation = config_entries.generation + 1,
    updated_by = excluded.updated_by, updated_at = excluded.updated_at`,
		path, valueYAML, updatedBy, t.now); err != nil {
		return 0, fmt.Errorf("jobstore: upsert config entry %q: %w", path, err)
	}
	var gen int64
	if err := t.tx.QueryRow(`SELECT generation FROM config_entries WHERE path = ?`, path).Scan(&gen); err != nil {
		return 0, fmt.Errorf("jobstore: read config entry generation %q: %w", path, err)
	}
	return gen, nil
}

func (t *configTx) DeleteConfigEntry(path string) (bool, error) {
	res, err := t.tx.Exec(`DELETE FROM config_entries WHERE path = ?`, path)
	if err != nil {
		return false, fmt.Errorf("jobstore: delete config entry %q: %w", path, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("jobstore: delete config entry %q: %w", path, err)
	}
	return n > 0, nil
}

// ConfigStoreID reads the store id; ok=false when none has been written yet.
func (s *Store) ConfigStoreID() (string, bool, error) {
	var id string
	err := s.db.QueryRow(`SELECT id FROM config_store_meta LIMIT 1`).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("jobstore: read config store id: %w", err)
	}
	return id, true, nil
}

// SetConfigStoreID writes the store id when the database has none (INSERT … SELECT …
// WHERE NOT EXISTS, so a database holds at most one row even under a race) and reports
// whether it wrote. An id that is not a canonical uuid v4 string is an error; writing a
// different id over an existing one is not done here (written=false, the caller compares).
func (s *Store) SetConfigStoreID(id string) (written bool, err error) {
	if err := ValidateStoreID(id); err != nil {
		return false, err
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	res, err := s.db.Exec(`INSERT INTO config_store_meta (id, created_at)
  SELECT ?, ? WHERE NOT EXISTS (SELECT 1 FROM config_store_meta)`, id, s.unixNow())
	if err != nil {
		return false, fmt.Errorf("jobstore: write config store id: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("jobstore: write config store id: %w", err)
	}
	return n > 0, nil
}
