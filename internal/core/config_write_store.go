package core

import (
	"errors"
	"fmt"
	"slices"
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
var ErrEntryNotShadowed = config.ErrEntryNotShadowed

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

// refusalRestartFile is the answer to a write that changes a restart-class entry the
// configuration file declares: such an entry is edited in the file.
const refusalRestartFile = "this entry is read when the process starts and is declared in the configuration file; edit the configuration file and restart"

// updateStoreLocked is updateLockedBy for a configuration in store mode. Called under updateMu.
//
// Restart-class entries (config.Config.IsRestartEntry) are STAGED instead of published: the
// database row (and its audit line) is written in the same transaction as every other
// change, but the running configuration keeps the value the process started with. The
// mutation sees the stored values of the entries that are pending, so a write that does not
// name them leaves them alone and a write that names them changes the stored value.
func (c *Core) updateStoreLocked(actor string, cur, next *config.Config, mut func(*config.Config) error) error {
	return c.updateStoreLockedMode(actor, cur, next, false, mut)
}

// PendingConfig returns the configuration as the next restart will bring it: the running
// one, with every restart-class entry that has a staged write replaced by its stored value.
// Without staged writes it is the running configuration. Read views use it so a value that
// was written but waits for a restart is shown (and marked pending) instead of hidden.
func (c *Core) PendingConfig() (*config.Config, error) {
	cur := c.Config()
	pending := cur.PendingRestart()
	if len(pending) == 0 || c.Store == nil {
		return cur, nil
	}
	rows, err := c.Store.ListConfigEntries()
	if err != nil {
		return nil, fmt.Errorf("read configuration entries: %w", err)
	}
	return cur.WithPendingEntries(entryInputs(rows), pending)
}

// ErrExecWriteNeedsStore is the answer to an exec write on a deployment whose configuration
// lives in the file: the high-risk entries are edited in the file there.
var ErrExecWriteNeedsStore = config.ErrExecNeedsStore

// refusalExecFile is the answer to an exec write that targets an entry the file declares.
const refusalExecFile = "this entry is declared in the configuration file; edit the configuration file"

// updateStoreLockedMode is updateStoreLocked with the write path chosen: exec=true is the
// config.exec.write path (high-risk values; entries of the file are refused, never written).
func (c *Core) updateStoreLockedMode(actor string, cur, next *config.Config, exec bool, mut func(*config.Config) error) error {
	if c.Store == nil {
		return errNoConfigStore
	}
	base := cur
	oldPending := cur.PendingRestart()
	if len(oldPending) > 0 {
		rows, err := c.Store.ListConfigEntries()
		if err != nil {
			return fmt.Errorf("read configuration entries: %w", err)
		}
		if base, err = cur.WithPendingEntries(entryInputs(rows), oldPending); err != nil {
			return err
		}
		next = base.Clone()
	}
	if err := mut(next); err != nil {
		return err // old generation untouched: nothing staged, nothing published
	}
	check := config.CheckStoreWrite
	if exec {
		check = config.CheckStoreExecWrite
	}
	if err := check(base, next); err != nil {
		return err
	}
	changes := config.DiffEntries(base, next)
	var stored []config.EntryChange
	var hot []config.EntryChange
	var staged []string
	for _, ch := range changes {
		if exec && (!ch.ToDB() || ch.DropsShadowed()) {
			return &config.WriteRefusal{Path: ch.Path, Reason: refusalExecFile}
		}
		restart := base.IsRestartEntry(ch.Path) || next.IsRestartEntry(ch.Path)
		if restart && !ch.ToDB() {
			return &config.WriteRefusal{Path: ch.Path, Reason: refusalRestartFile}
		}
		if !ch.ToDB() && !ch.DropsShadowed() {
			continue
		}
		if ch.After != "" {
			if err := config.CheckEntryText(ch.Path, ch.After); err != nil {
				return fmt.Errorf("config entry %q: %w", ch.Path, err)
			}
		}
		stored = append(stored, ch)
		if restart {
			staged = append(staged, ch.Path)
		} else {
			hot = append(hot, ch)
		}
	}
	path, err := c.resolveCfgPath()
	if err != nil {
		return err
	}
	writes, err := prepareFileWrites(path, base, next)
	if err != nil {
		return err
	}
	staged2, err := config.StageWrites(writes)
	if err != nil {
		return err
	}
	if configWriteHooks.afterStage != nil {
		if err := configWriteHooks.afterStage(); err != nil {
			staged2.Discard()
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
		if err := staged2.Commit(configWriteHooks.beforeRename); err != nil {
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
		rerr := staged2.Restore()
		staged2.Discard()
		if rerr != nil {
			return errors.Join(err, rerr)
		}
		return err
	}
	// Publish the running values of every restart entry (the staged ones and the ones that
	// were already pending), and remember which of them now wait for a restart.
	restore := append(slices.Clone(oldPending), staged...)
	next.RestoreEntries(cur, restore)
	next.NoteEntryChanges(hot)
	next.HashStoredWorkerTokens()
	next.SetPendingRestart(pendingAfterStage(cur, oldPending, stored, staged))
	c.reloadLocked(next)
	return nil
}

// pendingAfterStage is the pending set once the staged changes are stored: a path that was
// pending and is not written stays pending; a written path is pending when its new stored
// text differs from what the process runs with.
func pendingAfterStage(running *config.Config, old []string, stored []config.EntryChange, staged []string) []string {
	if len(staged) == 0 {
		return old
	}
	var out []string
	for _, p := range old {
		if !slices.Contains(staged, p) {
			out = append(out, p)
		}
	}
	for _, ch := range stored {
		if slices.Contains(staged, ch.Path) && ch.After != running.StagedRestartText(ch.Path) {
			out = append(out, ch.Path)
		}
	}
	return out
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
