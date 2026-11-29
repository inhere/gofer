package core

import (
	"errors"
	"fmt"
	"os"
	"os/user"
	"strings"

	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/dblock"
	"github.com/inhere/gofer/internal/jobstore"
)

// The offline repair commands (配置入库 P2 T5): `config store show|rebuild --offline`,
// `config doctor --offline`, `config entry rm --offline`. Each takes the database lock for
// its whole run — a running server holds it, so none of them can work beside one — and the
// writing ones record a config_audit line with the actor `offline:<OS user>`.

// ErrDBInUse is the answer when a server (or another offline command) holds the lock.
var ErrDBInUse = errors.New("the gofer server is using this database")

// LockOffline takes the database lock for an offline command; release the returned lock.
func LockOffline(dbPath string) (*dblock.Lock, error) {
	lock, err := dblock.TryAcquire(dbPath)
	if err != nil {
		if errors.Is(err, dblock.ErrLocked) {
			return nil, fmt.Errorf("%w (%s): stop it first, offline commands only run while no server holds the database lock", ErrDBInUse, dbPath)
		}
		return nil, fmt.Errorf("take the database lock: %w", err)
	}
	return lock, nil
}

// OfflineActor is the audit actor of an offline write: offline:<OS user name>.
func OfflineActor() string {
	name := ""
	if u, err := user.Current(); err == nil {
		name = u.Username
	}
	if name == "" {
		name = os.Getenv("USER")
	}
	if name == "" {
		name = os.Getenv("USERNAME")
	}
	if name == "" {
		name = "unknown"
	}
	return "offline:" + name
}

// StoreShow is what `config store show --offline` prints.
type StoreShow struct {
	DBPath  string
	StoreID string
	Entries int
	Users   int
	HasData bool
}

// StoreShowOffline reads the database's identity and summary without writing to it.
func StoreShowOffline(dbPath string) (StoreShow, error) {
	lock, err := LockOffline(dbPath)
	if err != nil {
		return StoreShow{}, err
	}
	defer func() { _ = lock.Release() }()
	sum, err := jobstore.ProbeCounts(dbPath)
	if err != nil {
		return StoreShow{}, err
	}
	if !sum.Exists {
		return StoreShow{}, fmt.Errorf("the database %s does not exist", dbPath)
	}
	return StoreShow{DBPath: dbPath, StoreID: sum.StoreID, Entries: sum.Entries, Users: sum.Users, HasData: sum.HasData}, nil
}

// DBPathOfConfigFile resolves the database a configuration file (with its includes) points
// at, and returns the inspection.
func DBPathOfConfigFile(path string) (config.FileInspection, error) {
	if strings.TrimSpace(path) == "" {
		return config.FileInspection{}, errors.New("no configuration file found: pass -c/--config")
	}
	return config.InspectConfigFile(path)
}

// StoreRebuildResult says what a rebuild did.
type StoreRebuildResult struct {
	DBPath string
	// File is the file whose marker was rewritten.
	File  string
	OldID string
	NewID string
}

// StoreRebuildOffline renews the binding between a marked configuration and its database:
// the database (created when absent) gets a new store id and the marker in the file is
// rewritten, every other byte of the file untouched. It refuses a file without the marker
// and a database that holds data (that one is re-attached with `init server --adopt-store`).
func StoreRebuildOffline(configPath string) (StoreRebuildResult, error) {
	ins, err := DBPathOfConfigFile(configPath)
	if err != nil {
		return StoreRebuildResult{}, err
	}
	if !ins.HasMarker {
		return StoreRebuildResult{}, fmt.Errorf("%s has no config_store marker: nothing to rebuild (a file-mode configuration needs no binding)", configPath)
	}
	lock, err := LockOffline(ins.DBPath)
	if err != nil {
		return StoreRebuildResult{}, err
	}
	defer func() { _ = lock.Release() }()

	probe, err := jobstore.Probe(ins.DBPath)
	if err != nil {
		return StoreRebuildResult{}, err
	}
	if probe.HasData {
		return StoreRebuildResult{}, fmt.Errorf("the database %s holds data (store id %q): rebuild only binds an empty database. "+
			"If the configuration file was lost, use `gofer init server --adopt-store <id> --db %s`; otherwise fix the marker's path or id by hand", ins.DBPath, probe.StoreID, ins.DBPath)
	}
	markerFile, err := markerFileOf(ins.Files)
	if err != nil {
		return StoreRebuildResult{}, err
	}
	raw, err := os.ReadFile(markerFile)
	if err != nil {
		return StoreRebuildResult{}, fmt.Errorf("read %s: %w", markerFile, err)
	}
	newID := jobstore.NewStoreID()
	rewritten, err := config.RewriteStoreMarker(raw, newID)
	if err != nil {
		return StoreRebuildResult{}, fmt.Errorf("%s: %w", markerFile, err)
	}

	st, err := jobstore.Open(ins.DBPath)
	if err != nil {
		return StoreRebuildResult{}, fmt.Errorf("open the database %s: %w", ins.DBPath, err)
	}
	defer func() { _ = st.Close() }()
	if err := st.ReplaceConfigStoreID(newID); err != nil {
		return StoreRebuildResult{}, err
	}
	// The database carries the new id first: a failed file write leaves a marker that does
	// not match, which a second rebuild repairs (the database still holds no data).
	if err := writeFileReplace(markerFile, rewritten, 0o600, nil); err != nil {
		return StoreRebuildResult{}, err
	}
	if err := st.InsertConfigAudit(jobstore.ConfigAuditEntry{
		Actor: OfflineActor(), Path: "config_store.id",
		BeforeMasked: probe.StoreID, AfterMasked: newID,
	}); err != nil {
		return StoreRebuildResult{}, fmt.Errorf("the binding was renewed but the audit line could not be written: %w", err)
	}
	return StoreRebuildResult{DBPath: ins.DBPath, File: markerFile, OldID: ins.MarkerID, NewID: newID}, nil
}

// markerFileOf finds the file (main or include fragment) that holds the marker.
func markerFileOf(files []string) (string, error) {
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			return "", fmt.Errorf("read %s: %w", f, err)
		}
		if _, err := config.RewriteStoreMarker(raw, jobstore.NewStoreID()); err == nil {
			return f, nil
		}
	}
	return "", errors.New("could not locate the config_store marker in the configuration files")
}

// DoctorReport is the outcome of `config doctor --offline`.
type DoctorReport struct {
	DBPath  string
	Entries int
	// Bad are the entries that do not decode on their own.
	Bad []config.EntryProblem
	// MergeErr is the error of the merged load (nil when the configuration loads).
	MergeErr error
}

// OK reports a clean doctor run.
func (r DoctorReport) OK() bool { return len(r.Bad) == 0 && r.MergeErr == nil }

// DoctorOffline reads every stored entry, decodes each strictly and validates the merged
// configuration. It only reads.
func DoctorOffline(configPath string) (DoctorReport, error) {
	ins, err := DBPathOfConfigFile(configPath)
	if err != nil {
		return DoctorReport{}, err
	}
	lock, err := LockOffline(ins.DBPath)
	if err != nil {
		return DoctorReport{}, err
	}
	defer func() { _ = lock.Release() }()
	rows, err := jobstore.ReadConfigEntriesReadOnly(ins.DBPath)
	if err != nil {
		return DoctorReport{}, err
	}
	entries := entryInputs(rows)
	rep := DoctorReport{DBPath: ins.DBPath, Entries: len(entries)}
	rep.Bad = config.CheckEntries(entries)
	if entries == nil {
		entries = []config.Entry{}
	}
	if _, _, err := config.LoadMerged(configPath, entries); err != nil {
		rep.MergeErr = err
	}
	return rep, nil
}

// EntryRmOffline deletes one stored entry. confirm receives the old value (masked) and
// answers whether to delete; a false answer leaves everything as it was.
func EntryRmOffline(configPath, entryPath string, confirm func(maskedOld string) (bool, error)) (removed bool, err error) {
	ins, err := DBPathOfConfigFile(configPath)
	if err != nil {
		return false, err
	}
	lock, err := LockOffline(ins.DBPath)
	if err != nil {
		return false, err
	}
	defer func() { _ = lock.Release() }()
	probe, err := jobstore.Probe(ins.DBPath)
	if err != nil {
		return false, err
	}
	if !probe.Exists {
		return false, fmt.Errorf("the database %s does not exist", ins.DBPath)
	}
	st, err := jobstore.Open(ins.DBPath)
	if err != nil {
		return false, fmt.Errorf("open the database %s: %w", ins.DBPath, err)
	}
	defer func() { _ = st.Close() }()
	entry, ok, err := st.GetConfigEntry(entryPath)
	if err != nil {
		return false, err
	}
	if !ok {
		return false, fmt.Errorf("no stored entry %q in %s", entryPath, ins.DBPath)
	}
	masked := config.MaskEntryYAML(entry.ValueYAML)
	yes, err := confirm(masked)
	if err != nil || !yes {
		return false, err
	}
	err = st.WithConfigTx(func(tx jobstore.ConfigTx) error {
		deleted, err := tx.DeleteConfigEntry(entryPath)
		if err != nil {
			return err
		}
		if !deleted {
			return fmt.Errorf("entry %q disappeared", entryPath)
		}
		return tx.InsertConfigAudit(jobstore.ConfigAuditEntry{
			Actor: OfflineActor(), Path: entryPath, BeforeMasked: masked,
		})
	})
	if err != nil {
		return false, err
	}
	return true, nil
}
