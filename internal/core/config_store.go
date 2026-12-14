// Configuration entries in the database: the assembly side (配置入库 P2 T3, design
// docs/design/2026-11-03-config-into-db-design.md §启动 / §架构 `internal/serve`、
// `internal/core`).
//
// A configuration FILE carrying the `config_store` marker says "the entries of this
// deployment live in the database". Starting from such a file means
//
//	stat the database file     → absent: refuse (never open it: Open would create an empty one)
//	read its store id          → differs from the marker: refuse (wrong or replaced database)
//	read every config entry    → a failed read is fatal, never "no entries"
//	config.LoadMerged          → an invalid entry fails with its path
//	merge the stored callers   → as in the file mode
//
// A file WITHOUT the marker is the file mode and is left exactly as it was: the entries
// table is not read at all (the callers still are).
package core

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/jobstore"
)

// storeModeHint is appended to a refusal an operator can resolve offline.
const storeRebuildHint = "if the database was lost or replaced, rebuild the binding with `gofer config store rebuild --offline`"

// checkStoreMarker validates the marker of a marked configuration: the id must be a
// canonical uuid, the same form the database stores.
func checkStoreMarker(cfg *config.Config) (string, error) {
	id, ok := cfg.StoreMarkerID()
	if !ok {
		return "", fmt.Errorf("config: no config_store marker")
	}
	if err := jobstore.ValidateStoreID(id); err != nil {
		return "", fmt.Errorf("config_store.id in the configuration file is not valid: %w", err)
	}
	return id, nil
}

// verifyStoreIdentity compares the id the database reports with the marker's.
func verifyStoreIdentity(dbPath, markerID, dbID string) error {
	if dbID == "" {
		return fmt.Errorf("the database %s has no config store id (the configuration file says it holds this deployment's entries): %s", dbPath, storeRebuildHint)
	}
	if dbID != markerID {
		return fmt.Errorf("the database %s belongs to another configuration store (id %s, the file says %s): %s", dbPath, dbID, markerID, storeRebuildHint)
	}
	return nil
}

// refuseMissingDB is the answer to a marked configuration whose database file is absent.
func refuseMissingDB(dbPath string) error {
	return fmt.Errorf("the configuration is bound to a database store but %s does not exist (lost, or an empty volume was mounted): %s", dbPath, storeRebuildHint)
}

// loadStoreMerged merges the stored entries into the marked configuration read from path.
func loadStoreMerged(path string, entries []config.Entry) (*config.Config, error) {
	if entries == nil {
		entries = []config.Entry{}
	}
	merged, _, err := config.LoadMerged(path, entries)
	if err != nil {
		return nil, fmt.Errorf("%w (repair offline: `gofer config doctor --offline`, `gofer config entry rm <path> --offline`)", err)
	}
	return merged, nil
}

// PrepareServerStore is the serve startup seam (read-write, called with the database lock
// held): it opens the metadata store, merges the configuration entries (store mode) and the
// stored callers, and hands the store to Build (core.WithStore). It returns the configuration
// to run with — cfg itself in file mode, the merged configuration in store mode.
//
// An error means the process must not start: a failed read of config_entries or auth_callers
// is never read as "nothing stored" (that would silently drop every stored identity and
// setting).
func PrepareServerStore(cfg *config.Config, cfgPath string) (*config.Config, *jobstore.Store, error) {
	if cfg == nil {
		return nil, nil, fmt.Errorf("callers: nil config")
	}
	dbPath, err := cfg.ResolveDBPathChecked()
	if err != nil {
		return nil, nil, err
	}
	if !cfg.HasStoreMarker() {
		store, err := jobstore.Open(dbPath)
		if err != nil {
			return nil, nil, fmt.Errorf("open metadata store: %w", err)
		}
		if err := MergeStoredCallers(cfg, store, CallerMergeServer); err != nil {
			_ = store.Close()
			return nil, nil, err
		}
		return cfg, store, nil
	}
	markerID, err := checkStoreMarker(cfg)
	if err != nil {
		return nil, nil, err
	}
	// Probe before Open: the database is checked read-only, so a wrong database is not
	// migrated and an absent one is not created.
	probe, err := jobstore.Probe(dbPath)
	if err != nil {
		return nil, nil, err
	}
	if !probe.Exists {
		return nil, nil, refuseMissingDB(dbPath)
	}
	if err := verifyStoreIdentity(dbPath, markerID, probe.StoreID); err != nil {
		return nil, nil, err
	}
	store, err := jobstore.Open(dbPath)
	if err != nil {
		return nil, nil, fmt.Errorf("open metadata store: %w", err)
	}
	// Stored plaintext worker tokens are NOT rewritten here: the loader already keeps only
	// their hash in memory, and the rewrite is deferred (StartDeferredWorkerTokenHash) so a
	// release whose upgrade is rolled back finds a store the previous binary can still read.
	merged, err := mergeStoreInto(cfgPath, store, markerID, dbPath, nil)
	if err != nil {
		_ = store.Close()
		return nil, nil, err
	}
	if err := MergeStoredCallers(merged, store, CallerMergeServer); err != nil {
		_ = store.Close()
		return nil, nil, err
	}
	return merged, store, nil
}

// mergeStoreInto re-checks the store id through the open store, reads every entry and
// merges them into the configuration file at path. startup is nil when the process is
// starting (the stored values are what it runs with); on a reload it holds the values the
// process started with, and the restart-class entries are pinned to them (see
// config.PinRestartEntries): a stored value of those is applied by the next restart only.
func mergeStoreInto(path string, store *jobstore.Store, markerID, dbPath string, startup map[string]config.StartupEntry) (*config.Config, error) {
	dbID, _, err := store.ConfigStoreID()
	if err != nil {
		return nil, err
	}
	if err := verifyStoreIdentity(dbPath, markerID, dbID); err != nil {
		return nil, err
	}
	rows, err := store.ListConfigEntries()
	if err != nil {
		return nil, fmt.Errorf("read configuration entries: %w", err)
	}
	inputs := entryInputs(rows)
	if startup == nil {
		return loadStoreMerged(path, inputs)
	}
	pinned, pending, err := config.PinRestartEntries(inputs, startup)
	if err != nil {
		return nil, fmt.Errorf("stored configuration: %w", err)
	}
	merged, err := loadStoreMerged(path, pinned)
	if err != nil {
		return nil, err
	}
	merged.SetPendingRestart(pending)
	return merged, nil
}

// entryInputs projects the store rows onto the config layer's input type.
func entryInputs(rows []jobstore.ConfigEntry) []config.Entry {
	out := make([]config.Entry, 0, len(rows))
	for _, r := range rows {
		out = append(out, config.Entry{Path: r.Path, ValueYAML: r.ValueYAML})
	}
	return out
}

// PrepareStandaloneStore is the standalone `gofer mcp` seam: it never writes to the
// database, never migrates it and takes no lock (a server may be running on it).
//
//   - file mode: as before — the metadata store is opened and handed to Build, and the
//     stored callers are merged WITHOUT the takeover write (a superseded row is only hidden
//     in memory; the next server start does the takeover).
//   - store mode: the entries, the store id and the callers are READ through a read-only
//     connection (jobstore.ReadStoredConfig) and merged. The returned store is nil: the
//     read side needs none, and Build opens the job storage itself, as it does for a
//     process that was handed no store.
func PrepareStandaloneStore(cfg *config.Config, cfgPath string) (*config.Config, *jobstore.Store, error) {
	if cfg == nil {
		return nil, nil, fmt.Errorf("callers: nil config")
	}
	dbPath, err := cfg.ResolveDBPathChecked()
	if err != nil {
		return nil, nil, err
	}
	if !cfg.HasStoreMarker() {
		store, err := jobstore.Open(dbPath)
		if err != nil {
			return nil, nil, fmt.Errorf("open metadata store: %w", err)
		}
		if err := MergeStoredCallers(cfg, store, CallerMergeReadOnly); err != nil {
			_ = store.Close()
			return nil, nil, err
		}
		return cfg, store, nil
	}
	merged, err := ReadOnlyMerge(cfg, cfgPath)
	if err != nil {
		return nil, nil, err
	}
	return merged, nil, nil
}

// ReadOnlyMerge answers "what would the server run with" for a process that is not the
// server (standalone mcp store mode, the managed-upgrade pre-flight): it merges the stored
// entries and callers of cfg (the configuration file loaded from cfgPath) through a
// read-only database connection — no write, no migration, no lock.
//
//   - a MARKED configuration is strict: the database must exist, carry the marker's store
//     id and have the config tables; the entries are merged and an invalid one fails with
//     its path.
//   - an unmarked configuration is the file mode: the entries are not read; the stored
//     callers are merged when the database and its table exist, and a missing database or
//     table reads as "no stored callers".
//
// The merged result is validated completely (refs on).
func ReadOnlyMerge(cfg *config.Config, cfgPath string) (*config.Config, error) {
	dbPath, err := cfg.ResolveDBPathChecked()
	if err != nil {
		return nil, err
	}
	marked := cfg.HasStoreMarker()
	var markerID string
	if marked {
		if markerID, err = checkStoreMarker(cfg); err != nil {
			return nil, err
		}
	}
	if _, statErr := os.Stat(dbPath); statErr != nil {
		if !errors.Is(statErr, os.ErrNotExist) {
			return nil, statErr
		}
		if marked {
			return nil, refuseMissingDB(dbPath)
		}
	}
	snap, err := jobstore.ReadStoredConfig(dbPath)
	if err != nil {
		return nil, err
	}
	merged := cfg
	if marked {
		if !snap.Exists {
			return nil, refuseMissingDB(dbPath)
		}
		if !snap.HasMetaTable || !snap.HasEntriesTable || !snap.HasCallersTable {
			return nil, fmt.Errorf("the database %s lacks the configuration tables (config_store_meta / config_entries / auth_callers) the configuration file says it holds: %s", dbPath, storeRebuildHint)
		}
		if err := verifyStoreIdentity(dbPath, markerID, snap.StoreID); err != nil {
			return nil, err
		}
		if merged, err = loadStoreMerged(cfgPath, snap.ConfigEntryInputs()); err != nil {
			return nil, err
		}
	}
	if _, err := config.ApplyStoredCallers(merged, snap.CallerInputs()); err != nil {
		return nil, err
	}
	if err := config.Validate(merged); err != nil {
		return nil, fmt.Errorf("merged configuration: %w", err)
	}
	return merged, nil
}

// mergeStoredEntries is the reload side of a marked configuration: it re-checks the store
// id and re-reads every entry through the Core's own store, then merges them into the file
// at path. Without a store there is nothing to merge from, and publishing the partial file
// would silently drop every stored entry, so it fails.
func (c *Core) mergeStoredEntries(path string, fileCfg *config.Config) (*config.Config, error) {
	if c.Store == nil {
		return nil, fmt.Errorf("the configuration is in store mode but this process has no metadata store")
	}
	markerID, err := checkStoreMarker(fileCfg)
	if err != nil {
		return nil, err
	}
	return mergeStoreInto(path, c.Store, markerID, c.Store.DBPath(), c.startupRestart)
}

// storedWorkerEntryPrefix is the path prefix of the stored worker entries.
const storedWorkerEntryPrefix = "server.workers."

// WorkerTokenHashDelay is how long a store-mode server runs before it rewrites stored
// plaintext worker tokens to their hash. It is longer than an upgrade's health window, so
// an upgrade that is rolled back to the previous binary (which cannot read token_hash)
// never meets a rewritten entry.
const WorkerTokenHashDelay = time.Hour

// StartDeferredWorkerTokenHash runs HashStoredWorkerTokens once, delay after the call,
// unless ctx ends first. The returned channel closes when the goroutine has finished, so
// the caller waits on it before closing the store (G051). A failure is logged: the
// running configuration already holds only the hashes, and the next start tries again.
func StartDeferredWorkerTokenHash(ctx context.Context, store *jobstore.Store, delay time.Duration) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		t := time.NewTimer(delay)
		defer t.Stop()
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if err := HashStoredWorkerTokens(store); err != nil {
			slog.Warn("config.worker_token_hash_failed", "event", "config.worker_token_hash_failed",
				"component", "config", "error", err.Error())
		}
	}()
	return done
}

// HashStoredWorkerTokens converts the stored worker entries written before token hashing
// (a plaintext `token:` in the entry text) to the hash-only form, in one transaction.
// It is idempotent: an entry that already holds only its hash is left untouched. Each
// entry is re-read inside the transaction, so a write that landed meanwhile is what gets
// converted. The audit lines record the masked values only.
func HashStoredWorkerTokens(store *jobstore.Store) error {
	rows, err := store.ListConfigEntries()
	if err != nil {
		return fmt.Errorf("read configuration entries: %w", err)
	}
	var paths []string
	for _, r := range rows {
		if !strings.HasPrefix(r.Path, storedWorkerEntryPrefix) {
			continue
		}
		if _, changed, err := config.HashWorkerEntryText(r.ValueYAML); err != nil {
			return fmt.Errorf("stored worker entry %q: %w", r.Path, err)
		} else if changed {
			paths = append(paths, r.Path)
		}
	}
	if len(paths) == 0 {
		return nil
	}
	return store.WithConfigTx(func(tx jobstore.ConfigTx) error {
		for _, path := range paths {
			prev, ok, err := tx.GetConfigEntry(path)
			if err != nil {
				return err
			}
			if !ok {
				continue // removed meanwhile
			}
			text, changed, err := config.HashWorkerEntryText(prev.ValueYAML)
			if err != nil {
				return fmt.Errorf("stored worker entry %q: %w", path, err)
			}
			if !changed {
				continue
			}
			if _, err := tx.UpsertConfigEntry(path, text, "system"); err != nil {
				return err
			}
			if err := tx.InsertConfigAudit(jobstore.ConfigAuditEntry{
				Actor: "system", Path: path,
				BeforeMasked: config.MaskEntryValue(path, prev.ValueYAML),
				AfterMasked:  config.MaskEntryValue(path, text),
			}); err != nil {
				return err
			}
		}
		return nil
	})
}
