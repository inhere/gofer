package jobstore

import (
	"database/sql"
	"errors"
	"fmt"
)

// MigrationTx is the handle WithMigrationTx hands to its callback: the configuration entry
// writes, the user (caller) writes and the store id of `gofer config migrate` land in ONE
// transaction (配置入库 P2 T6, design docs/design/2026-11-03-config-into-db-design.md §关键流程
// 迁移 step 4).
type MigrationTx interface {
	// Config is the entry side of the transaction (entries and audit lines).
	Config() ConfigTx
	// Callers is the user side of the transaction (rows, grants and audit lines).
	Callers() CallerTx
	// StoreID reads the store id inside the transaction; ok=false when none was written.
	StoreID() (id string, ok bool, err error)
	// SetStoreID writes the store id when the database has none and reports whether it
	// wrote (an existing id is never replaced).
	SetStoreID(id string) (written bool, err error)
}

type migrationTx struct {
	cfg *configTx
	cal *callerTx
}

func (m *migrationTx) Config() ConfigTx  { return m.cfg }
func (m *migrationTx) Callers() CallerTx { return m.cal }

func (m *migrationTx) StoreID() (string, bool, error) {
	var id string
	err := m.cfg.tx.QueryRow(`SELECT id FROM config_store_meta LIMIT 1`).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, wrapStoreErr("read config store id", err)
	}
	return id, true, nil
}

func (m *migrationTx) SetStoreID(id string) (bool, error) {
	if err := ValidateStoreID(id); err != nil {
		return false, err
	}
	res, err := m.cfg.tx.Exec(`INSERT INTO config_store_meta (id, created_at)
  SELECT ?, ? WHERE NOT EXISTS (SELECT 1 FROM config_store_meta)`, id, m.cfg.now)
	if err != nil {
		return false, wrapStoreErr("write config store id", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, wrapStoreErr("write config store id", err)
	}
	return n > 0, nil
}

// WithMigrationTx runs fn inside ONE write transaction under writeMu: the entries, the
// callers and the store id fn writes are committed together or not at all.
func (s *Store) WithMigrationTx(fn func(tx MigrationTx) error) error {
	if fn == nil {
		return errors.New("jobstore: with migration tx: nil callback")
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return wrapStoreErr("begin migration tx", err)
	}
	defer func() { _ = tx.Rollback() }()
	now := s.unixNow()
	if err := fn(&migrationTx{cfg: &configTx{tx: tx, now: now}, cal: &callerTx{tx: tx, now: now}}); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return wrapStoreErr("commit migration tx", err)
	}
	return nil
}

func wrapStoreErr(what string, err error) error { return fmt.Errorf("jobstore: %s: %w", what, err) }
