package core

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/dblock"
	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/privfile"
)

// `gofer init server` (配置入库 P2 T5, design docs/design/2026-11-03-config-into-db-design.md
// §架构 `internal/commands`): the one command besides the offline repairs that touches the
// database without a server, so it runs the whole probe → create → write sequence under the
// database lock.
//
//	1. target database   the content to write is resolved in the CURRENT environment; an
//	                     existing file must resolve to the same database
//	2. marker detection  the existing file and all its includes; any unreadable part or any
//	                     config_store key refuses (--force included)
//	3. Probe             absent / empty → create and bind; id only → reuse; data only →
//	                     file mode; id and data → refuse
//	4. write             temp file + fsync + rename, a symbolic link is followed
//	5. no default project: the runtime injects it

// ErrInitRefused marks a refusal an operator resolves by other means (the message says how).
var ErrInitRefused = errors.New("init refused")

func initRefusef(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInitRefused, fmt.Sprintf(format, args...))
}

// InitServerOptions are the inputs of InitServer.
type InitServerOptions struct {
	// Path is the configuration file to write.
	Path string
	// Template is the starter document (comments included); the store marker is appended.
	Template string
	// Force allows replacing an existing file that has no marker and no storage section.
	Force bool
	// AdoptID, when set, re-attaches a database that kept its data but lost its file: the
	// database must hold data and carry exactly this id.
	AdoptID string
	// AdoptDB is the database to adopt (required with AdoptID).
	AdoptDB string
	// Store opts in to store mode: the database is created and bound, and the file carries
	// the config_store marker. Without it a fresh install is file mode (no marker, no store
	// is created) until the high-risk exec write path exists for store mode.
	Store bool
}

// InitServerResult says what InitServer did.
type InitServerResult struct {
	// Path is the file that was written (a symbolic link's target when Path is a link).
	Path string
	// DBPath is the database the written configuration resolves to.
	DBPath string
	// StoreID is the id in the written marker ("" in the file-mode outcome).
	StoreID string
	// FileMode is true when the database holds data without a store id: a marker-less file
	// was written and `gofer config migrate` is the next step.
	FileMode bool
	// Adopted is true for --adopt-store.
	Adopted bool
	// RootToken is the generated root administrator token of an adopt, shown once.
	RootToken string
}

// initFaults are the fault injection points of the crash-window tests.
var initFaults struct {
	// afterCreate runs once the database is created and bound, before the file is written.
	afterCreate func() error
	// beforeRename runs once the temp file is complete, before it replaces the target.
	beforeRename func() error
}

const placeholderStoreID = "00000000-0000-4000-8000-000000000000"

// InitServer runs the five steps; see the package comment above.
func InitServer(opts InitServerOptions) (InitServerResult, error) {
	path := strings.TrimSpace(opts.Path)
	if path == "" {
		return InitServerResult{}, errors.New("init server: empty config path")
	}
	adopt := strings.TrimSpace(opts.AdoptID) != ""
	if adopt {
		if err := jobstore.ValidateStoreID(opts.AdoptID); err != nil {
			return InitServerResult{}, initRefusef("--adopt-store: %v", err)
		}
		if strings.TrimSpace(opts.AdoptDB) == "" {
			return InitServerResult{}, initRefusef("--adopt-store needs --db <path> (the database to re-attach)")
		}
	}
	if _, err := os.Stat(path); err == nil {
		if !opts.Force {
			return InitServerResult{}, initRefusef("config %s already exists; use --force to overwrite", path)
		}
	} else if !os.IsNotExist(err) {
		return InitServerResult{}, initRefusef("stat %s: %v", path, err)
	}

	// Step 1: the database the written file resolves to, in this environment.
	dbPath, err := initTargetDB(path, opts, adopt)
	if err != nil {
		return InitServerResult{}, err
	}
	lock, err := dblock.TryAcquire(dbPath)
	if err != nil {
		if errors.Is(err, dblock.ErrLocked) {
			return InitServerResult{}, initRefusef("the gofer server is using this database (%s): stop it first", dbPath)
		}
		return InitServerResult{}, fmt.Errorf("init server: %w", err)
	}
	defer func() { _ = lock.Release() }()

	if err := checkExistingForInit(path, dbPath, opts, adopt); err != nil {
		return InitServerResult{}, err
	}

	// Step 3: what the database holds decides the outcome.
	probe, err := jobstore.Probe(dbPath)
	if err != nil {
		return InitServerResult{}, initRefusef("probe the database %s: %v", dbPath, err)
	}
	res := InitServerResult{Path: path, DBPath: dbPath}
	var content string
	switch {
	case adopt:
		if !probe.Exists || !probe.HasData {
			return InitServerResult{}, initRefusef("--adopt-store: the database %s holds no data (nothing to re-attach); run `gofer init server` for a fresh install", dbPath)
		}
		if probe.StoreID != opts.AdoptID {
			return InitServerResult{}, initRefusef("--adopt-store: the database %s has store id %q, not %q (see `gofer config store show --offline --db %s`)", dbPath, probe.StoreID, opts.AdoptID, dbPath)
		}
		token, err := newRootToken()
		if err != nil {
			return InitServerResult{}, err
		}
		res.StoreID, res.Adopted, res.RootToken = opts.AdoptID, true, token
		content, err = adoptContent(opts.AdoptID, token, dbPath)
		if err != nil {
			return InitServerResult{}, err
		}
	case probe.StoreID != "" && probe.HasData:
		return InitServerResult{}, initRefusef("the database %s is already bound to a configuration store (id %s) and holds data; the configuration file is missing or was replaced: "+
			"re-attach it with `gofer init server --adopt-store %s --db %s`", dbPath, probe.StoreID, probe.StoreID, dbPath)
	case probe.StoreID == "" && probe.HasData:
		res.FileMode = true
		content = starterContent(opts.Template, "")
	case probe.StoreID != "" && !opts.Store:
		// A bound database without data: writing a marker-less file would orphan its id.
		return InitServerResult{}, initRefusef("the database %s is already bound to a configuration store (id %s): "+
			"run `gofer init server --store` to keep it in store mode (a file-mode configuration would orphan the store)", dbPath, probe.StoreID)
	case !opts.Store:
		// File mode (the default): no store is created and no marker is written.
		content = starterContent(opts.Template, "")
	default:
		id := probe.StoreID
		if id == "" {
			id = jobstore.NewStoreID()
		}
		if err := createBoundStore(dbPath, id, probe.StoreID == ""); err != nil {
			return InitServerResult{}, err
		}
		if initFaults.afterCreate != nil {
			if err := initFaults.afterCreate(); err != nil {
				return InitServerResult{}, err
			}
		}
		res.StoreID = id
		content = starterContent(opts.Template, id)
	}

	// Step 4: the file.
	target, err := resolveWriteTarget(path)
	if err != nil {
		return InitServerResult{}, err
	}
	if err := writeFileReplace(path, []byte(content), 0o600, initFaults.beforeRename); err != nil {
		return InitServerResult{}, err
	}
	// The file can hold the root token (adopt): on Windows the mode above does not restrict it.
	if err := privfile.Secure(target, privfile.Full); err != nil {
		return InitServerResult{}, fmt.Errorf("init server: %w", err)
	}
	res.Path = target
	return res, nil
}

// initTargetDB resolves the database the file to be written points at.
func initTargetDB(path string, opts InitServerOptions, adopt bool) (string, error) {
	if adopt {
		abs, err := filepath.Abs(opts.AdoptDB)
		if err != nil {
			return "", initRefusef("--db %s: %v", opts.AdoptDB, err)
		}
		return abs, nil
	}
	ins, err := config.InspectConfigContent(path, []byte(starterContent(opts.Template, placeholderStoreID)))
	if err != nil {
		return "", initRefusef("resolve the database of the generated configuration: %v", err)
	}
	return ins.DBPath, nil
}

// checkExistingForInit is steps 1 (A must equal B) and 2 (marker detection) against an
// existing file.
func checkExistingForInit(path, dbPath string, opts InitServerOptions, adopt bool) error {
	if _, err := os.Stat(path); err != nil {
		return nil
	}
	ins, err := config.InspectConfigFile(path)
	if err != nil {
		return initRefusef("cannot read the existing configuration (or one of its include files) to check it for a store marker: %v. "+
			"If it is bound to a database store, `gofer config store rebuild --offline` repairs the binding; --force does not apply", err)
	}
	if ins.HasMarker {
		return initRefusef("%s already carries a config_store marker (in %s): it is bound to a database store and init must not overwrite it; "+
			"use `gofer config store rebuild --offline` to renew the binding (--force does not apply)", path, strings.Join(ins.Files, ", "))
	}
	if !adopt && !samePath(ins.DBPath, dbPath) {
		return initRefusef("the existing configuration resolves to the database %s but a new one would use %s: "+
			"point GOFER_CONFIG_DIR / -c at the same place init and serve use, or remove the file", ins.DBPath, dbPath)
	}
	if ins.CustomStorage && opts.Force {
		return initRefusef("%s has its own storage section; --force would drop it (and the settings around it): edit the file instead", path)
	}
	return nil
}

func samePath(a, b string) bool {
	a, b = filepath.Clean(a), filepath.Clean(b)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// createBoundStore creates the database (migrating it) and writes the store id.
func createBoundStore(dbPath, id string, write bool) error {
	st, err := jobstore.Open(dbPath)
	if err != nil {
		return initRefusef("create the database %s: %v", dbPath, err)
	}
	defer func() { _ = st.Close() }()
	if !write {
		return nil
	}
	if _, err := st.SetConfigStoreID(id); err != nil {
		return fmt.Errorf("write the store id: %w", err)
	}
	return nil
}

// starterContent is the template with the marker appended (id "" = no marker). The default
// project is not written: the runtime injects it.
func starterContent(tmpl, id string) string {
	out := tmpl
	if out != "" && !strings.HasSuffix(out, "\n") {
		out += "\n"
	}
	if id == "" {
		return out
	}
	return out + "\n# Where this deployment's configuration entries live: the database with this id.\n" +
		"# Do not edit it by hand; `gofer config store rebuild --offline` renews it.\n" +
		"config_store:\n  id: " + id + "\n"
}

// adoptContent is the minimal configuration of an adopt: marker, root token and, when the
// database is not where the default environment puts it, storage.db_path.
func adoptContent(id, token, dbPath string) (string, error) {
	def, err := (&config.Config{}).ResolveDBPathChecked()
	if err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString("# Minimal configuration written by `gofer init server --adopt-store`.\n")
	b.WriteString("# The root administrator token below is new; the previous one no longer exists.\n")
	b.WriteString("server:\n  token: " + token + "\n")
	if !samePath(def, dbPath) {
		b.WriteString("storage:\n  db_path: " + yamlScalar(dbPath) + "\n")
	}
	b.WriteString("config_store:\n  id: " + id + "\n")
	return b.String(), nil
}

// yamlScalar quotes a path so backslashes and colons survive.
func yamlScalar(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

// newRootToken mints a root administrator token.
func newRootToken() (string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("mint root token: %w", err)
	}
	return "gst_" + base64.RawURLEncoding.EncodeToString(raw[:]), nil
}
