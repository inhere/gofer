package core

import (
	"errors"
	"fmt"
	"strings"

	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/jobstore"
)

// The configuration write in store mode (配置入库 P2 T4, design
// docs/design/2026-11-03-config-into-db-design.md §架构 `internal/core`):
//
//	clone → mut → refuse file-only / entry-exec changes → diff per entry
//	  entries of the file (and shadowed ones)  → the file(s), as the file mode writes them
//	  entries of the database and new entries  → config_entries (+ config_audit, same transaction)
//
// The order that keeps the two stores consistent:
//
//	stage      every file to write is written to a temporary file next to its target
//	begin      the database transaction: entries and audit lines
//	rename     every temporary file over its target (old bytes are kept)
//	commit     the transaction
//
// A failure anywhere puts the files back (the old bytes), rolls the transaction back and
// publishes nothing: the memory snapshot stays the old generation.

// errNoConfigStore is the answer to a store-mode write in a process without the store.
var errNoConfigStore = errors.New("the configuration is in store mode but this process has no metadata store")

// auditActorSystem is the audit actor of a write that carries no caller id (the project
// registry, worker enrollment, …).
const auditActorSystem = "system"

// ErrEntryNotShadowed is the answer to a cleanup request for an entry the file does not
// shadow: only a dormant stored entry may be removed that way.
var ErrEntryNotShadowed = errors.New("the entry is not shadowed by the configuration file")

// configWriteHooks are test seams that make a step of the store-mode write fail; nil in
// production.
var configWriteHooks struct {
	// afterStage runs once every temporary file is written, before the transaction starts.
	afterStage func() error
	// beforeRename runs ahead of the rename of file i.
	beforeRename func(i int, target string) error
	// beforeCommit runs after every rename, as the last step of the transaction body (a
	// failed commit is reported the same way).
	beforeCommit func() error
}

// resolveCfgPath returns the file the write transaction saves to, resolving the user-level
// path lazily (saveConfig does the same).
func (c *Core) resolveCfgPath() (string, error) {
	if c.cfgPath == "" {
		p, err := config.UserConfigPath()
		if err != nil {
			return "", fmt.Errorf("resolve user config path: %w", err)
		}
		c.cfgPath = p
	}
	return c.cfgPath, nil
}

// updateStoreLocked is updateLockedBy for a configuration in store mode. Called under updateMu.
func (c *Core) updateStoreLocked(actor string, cur, next *config.Config, mut func(*config.Config) error) error {
	if c.Store == nil {
		return errNoConfigStore
	}
	if err := mut(next); err != nil {
		return err // old generation untouched: nothing staged, nothing published
	}
	if err := config.CheckStoreWrite(cur, next); err != nil {
		return err
	}
	changes := config.DiffEntries(cur, next)
	var stored []config.EntryChange
	for _, ch := range changes {
		if !ch.ToDB() {
			continue
		}
		if ch.After != "" {
			if err := config.CheckEntryText(ch.Path, ch.After); err != nil {
				return fmt.Errorf("config entry %q: %w", ch.Path, err)
			}
		}
		stored = append(stored, ch)
	}
	path, err := c.resolveCfgPath()
	if err != nil {
		return err
	}
	writes, err := config.PrepareSave(path, next)
	if err != nil {
		return err
	}
	staged, err := config.StageWrites(writes)
	if err != nil {
		return err
	}
	if configWriteHooks.afterStage != nil {
		if err := configWriteHooks.afterStage(); err != nil {
			staged.Discard()
			return err
		}
	}
	if actor == "" {
		actor = auditActorSystem
	}
	err = c.Store.WithConfigTx(func(tx jobstore.ConfigTx) error {
		for _, ch := range stored {
			if err := writeStoredEntry(tx, actor, ch); err != nil {
				return err
			}
		}
		if err := staged.Commit(configWriteHooks.beforeRename); err != nil {
			return err
		}
		if configWriteHooks.beforeCommit != nil {
			return configWriteHooks.beforeCommit()
		}
		return nil
	})
	if err != nil {
		// The files were renamed but the transaction did not commit (or a rename failed
		// half way, which Commit already undid): the old bytes go back.
		rerr := staged.Restore()
		staged.Discard()
		if rerr != nil {
			return errors.Join(err, rerr)
		}
		return err
	}
	next.NoteEntryChanges(changes)
	c.reloadLocked(next)
	return nil
}

// writeStoredEntry applies one entry change inside the transaction and appends its audit
// line (values masked by the one masking function of the config layer).
func writeStoredEntry(tx jobstore.ConfigTx, actor string, ch config.EntryChange) error {
	prev, _, err := tx.GetConfigEntry(ch.Path)
	if err != nil {
		return err
	}
	if ch.After == "" {
		deleted, err := tx.DeleteConfigEntry(ch.Path)
		if err != nil {
			return err
		}
		if !deleted {
			return nil
		}
	} else if _, err := tx.UpsertConfigEntry(ch.Path, ch.After, actor); err != nil {
		return err
	}
	return tx.InsertConfigAudit(jobstore.ConfigAuditEntry{
		Actor:        actor,
		Path:         ch.Path,
		BeforeMasked: config.MaskEntryValue(ch.Path, prev.ValueYAML),
		AfterMasked:  config.MaskEntryValue(ch.Path, ch.After),
	})
}

// DeleteShadowedEntry removes the stored entry the configuration file shadows (both declare
// the entry; the file value is effective and the stored one is dormant). It is the cleanup the
// console offers; any other entry answers ErrEntryNotShadowed — removing a live stored entry
// is an ordinary write, not a cleanup.
func (c *Core) DeleteShadowedEntry(actor, path string) error {
	err := c.deleteShadowedLocked(actor, path)
	c.flushPush()
	return err
}

func (c *Core) deleteShadowedLocked(actor, path string) error {
	c.updateMu.Lock()
	defer c.updateMu.Unlock()
	cur := c.snap.Load().Cfg
	if !cur.HasStoreMarker() {
		return fmt.Errorf("%w: this deployment keeps its configuration in the file", ErrEntryNotShadowed)
	}
	if c.Store == nil {
		return errNoConfigStore
	}
	if cur.EntrySource(path) != config.EntrySourceShadowed {
		return fmt.Errorf("%w: %s", ErrEntryNotShadowed, path)
	}
	if strings.TrimSpace(actor) == "" {
		actor = auditActorSystem
	}
	err := c.Store.WithConfigTx(func(tx jobstore.ConfigTx) error {
		return writeStoredEntry(tx, actor, config.EntryChange{Path: path})
	})
	if err != nil {
		return err
	}
	next := cur.Clone()
	next.NoteShadowRemoved(path)
	c.reloadLocked(next)
	return nil
}
