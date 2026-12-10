package core

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/dblock"
	"github.com/inhere/gofer/internal/jobstore"
)

const testInitTemplate = "# starter\nserver:\n  addr: 127.0.0.1:18765\n  token_env: GOFER_TOKEN\n"

// initEnv isolates the config dir (so the default database lands in a temp dir) and returns
// it with the path of the config file to write.
func initEnv(t *testing.T) (dir, cfgPath string) {
	t.Helper()
	dir = t.TempDir()
	t.Setenv(config.EnvConfigDir, dir)
	return dir, filepath.Join(t.TempDir(), "config.yaml")
}

func runInit(t *testing.T, path string, mut func(*InitServerOptions)) (InitServerResult, error) {
	t.Helper()
	o := InitServerOptions{Path: path, Template: testInitTemplate, Store: true}
	if mut != nil {
		mut(&o)
	}
	return InitServer(o)
}

// seedDB creates the database at path with an optional store id and optional data (one
// stored config entry, a user data table row).
func seedDB(t *testing.T, path, id string, withData bool) {
	t.Helper()
	st, err := jobstore.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if id != "" {
		if _, err := st.SetConfigStoreID(id); err != nil {
			t.Fatal(err)
		}
	}
	if withData {
		if err := st.WithConfigTx(func(tx jobstore.ConfigTx) error {
			_, err := tx.UpsertConfigEntry("server.language", "zh", "test")
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
}

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestInitServerFreshDirectory(t *testing.T) {
	dir, cfgPath := initEnv(t)
	res, err := runInit(t, cfgPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.DBPath != filepath.Join(dir, config.DBFileName) {
		t.Fatalf("db path = %q", res.DBPath)
	}
	if err := jobstore.ValidateStoreID(res.StoreID); err != nil {
		t.Fatal(err)
	}
	got := readFile(t, cfgPath)
	if !strings.Contains(got, "config_store:\n  id: "+res.StoreID+"\n") {
		t.Fatalf("marker missing:\n%s", got)
	}
	if strings.Contains(got, "default:") {
		t.Fatalf("init must not write a default project:\n%s", got)
	}
	probe, err := jobstore.Probe(res.DBPath)
	if err != nil || probe.StoreID != res.StoreID || probe.HasData {
		t.Fatalf("probe = %+v, %v", probe, err)
	}
	if runtime.GOOS != "windows" {
		if fi, _ := os.Stat(cfgPath); fi.Mode().Perm() != 0o600 {
			t.Fatalf("mode = %v, want 0600", fi.Mode().Perm())
		}
	}
	if cfg, _, err := config.Load(cfgPath); err != nil {
		t.Fatalf("the written file must load: %v", err)
	} else if id, _ := cfg.StoreMarkerID(); id != res.StoreID {
		t.Fatalf("marker id = %q", id)
	}
}

func TestInitServerExistingWithoutForce(t *testing.T) {
	_, cfgPath := initEnv(t)
	if err := os.WriteFile(cfgPath, []byte("server: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := runInit(t, cfgPath, nil); !errors.Is(err, ErrInitRefused) || !strings.Contains(err.Error(), "--force") {
		t.Fatalf("err = %v", err)
	}
	if readFile(t, cfgPath) != "server: {}\n" {
		t.Fatal("the file must be untouched")
	}
}

func TestInitServerForceOverReadableFileWithoutMarker(t *testing.T) {
	_, cfgPath := initEnv(t)
	if err := os.WriteFile(cfgPath, []byte("server: {}\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	res, err := runInit(t, cfgPath, func(o *InitServerOptions) { o.Force = true })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(readFile(t, cfgPath), res.StoreID) {
		t.Fatal("marker not written")
	}
}

func TestInitServerForceRefusesCustomStorage(t *testing.T) {
	_, cfgPath := initEnv(t)
	// A storage section that keeps the default database: only --force's loss of the
	// section is the reason to refuse.
	if err := os.WriteFile(cfgPath, []byte("storage:\n  retention:\n    max_count: 10\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := runInit(t, cfgPath, func(o *InitServerOptions) { o.Force = true })
	if !errors.Is(err, ErrInitRefused) || !strings.Contains(err.Error(), "storage section") {
		t.Fatalf("err = %v", err)
	}
}

func TestInitServerRefusesMarkerInInclude(t *testing.T) {
	_, cfgPath := initEnv(t)
	frag := filepath.Join(filepath.Dir(cfgPath), "frag.yaml")
	if err := os.WriteFile(frag, []byte("config_store:\n"), 0o644); err != nil { // empty marker counts
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, []byte("include: [frag.yaml]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, force := range []bool{false, true} {
		_, err := runInit(t, cfgPath, func(o *InitServerOptions) { o.Force = force })
		if force && (!errors.Is(err, ErrInitRefused) || !strings.Contains(err.Error(), "config_store marker")) {
			t.Fatalf("force=%v err = %v", force, err)
		}
	}
	if readFile(t, cfgPath) != "include: [frag.yaml]\n" {
		t.Fatal("the file must be untouched")
	}
}

func TestInitServerRefusesUnreadableOrBrokenInclude(t *testing.T) {
	for name, setup := range map[string]func(dir string){
		"missing": func(string) {},
		"broken yaml": func(dir string) {
			_ = os.WriteFile(filepath.Join(dir, "frag.yaml"), []byte("a: [unclosed\n"), 0o644)
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, cfgPath := initEnv(t)
			setup(filepath.Dir(cfgPath))
			if err := os.WriteFile(cfgPath, []byte("include: [frag.yaml]\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			_, err := runInit(t, cfgPath, func(o *InitServerOptions) { o.Force = true })
			if !errors.Is(err, ErrInitRefused) || !strings.Contains(err.Error(), "store rebuild --offline") {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

func TestInitServerRefusesUnparsableExistingFile(t *testing.T) {
	_, cfgPath := initEnv(t)
	if err := os.WriteFile(cfgPath, []byte("server: [unclosed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := runInit(t, cfgPath, func(o *InitServerOptions) { o.Force = true }); !errors.Is(err, ErrInitRefused) {
		t.Fatalf("err = %v", err)
	}
}

func TestInitServerRefusesWhenExistingFileResolvesToAnotherDatabase(t *testing.T) {
	dir, cfgPath := initEnv(t)
	other := filepath.Join(t.TempDir(), "elsewhere.db")
	if err := os.WriteFile(cfgPath, []byte("storage:\n  db_path: '"+other+"'\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := runInit(t, cfgPath, func(o *InitServerOptions) { o.Force = true })
	if !errors.Is(err, ErrInitRefused) || !strings.Contains(err.Error(), other) || !strings.Contains(err.Error(), filepath.Join(dir, config.DBFileName)) {
		t.Fatalf("both database paths must be named, err = %v", err)
	}
}

func TestInitServerProbeOutcomes(t *testing.T) {
	t.Run("id without data is reused", func(t *testing.T) {
		dir, cfgPath := initEnv(t)
		id := jobstore.NewStoreID()
		seedDB(t, filepath.Join(dir, config.DBFileName), id, false)
		res, err := runInit(t, cfgPath, nil)
		if err != nil || res.StoreID != id {
			t.Fatalf("res = %+v, err = %v", res, err)
		}
		if !strings.Contains(readFile(t, cfgPath), id) {
			t.Fatal("the reused id must be in the marker")
		}
	})
	t.Run("data without id writes a file-mode config", func(t *testing.T) {
		dir, cfgPath := initEnv(t)
		db := filepath.Join(dir, config.DBFileName)
		seedDB(t, db, "", true)
		res, err := runInit(t, cfgPath, nil)
		if err != nil || !res.FileMode || res.StoreID != "" {
			t.Fatalf("res = %+v, err = %v", res, err)
		}
		if strings.Contains(readFile(t, cfgPath), "config_store") {
			t.Fatal("a file-mode config carries no marker")
		}
		if probe, _ := jobstore.Probe(db); probe.StoreID != "" {
			t.Fatalf("the database must not be bound: %+v", probe)
		}
	})
	t.Run("id and data is refused and points to adopt", func(t *testing.T) {
		dir, cfgPath := initEnv(t)
		id := jobstore.NewStoreID()
		seedDB(t, filepath.Join(dir, config.DBFileName), id, true)
		for _, force := range []bool{false, true} {
			_, err := runInit(t, cfgPath, func(o *InitServerOptions) { o.Force = force })
			if !errors.Is(err, ErrInitRefused) || !strings.Contains(err.Error(), "--adopt-store "+id) {
				t.Fatalf("force=%v err = %v", force, err)
			}
		}
		if _, err := os.Stat(cfgPath); err == nil {
			t.Fatal("no file may be written")
		}
	})
	t.Run("an unreadable database is refused", func(t *testing.T) {
		dir, cfgPath := initEnv(t)
		if err := os.WriteFile(filepath.Join(dir, config.DBFileName), []byte("this is not a sqlite database, not at all......"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := runInit(t, cfgPath, nil); !errors.Is(err, ErrInitRefused) {
			t.Fatalf("err = %v", err)
		}
		if _, err := os.Stat(cfgPath); err == nil {
			t.Fatal("no file may be written")
		}
	})
}

func TestInitServerRefusesWhileServerHoldsTheLock(t *testing.T) {
	dir, cfgPath := initEnv(t)
	lock, err := dblock.TryAcquire(filepath.Join(dir, config.DBFileName))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	_, err = runInit(t, cfgPath, nil)
	if !errors.Is(err, ErrInitRefused) || !strings.Contains(err.Error(), "server is using this database") {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(cfgPath); err == nil {
		t.Fatal("no file may be written")
	}
}

func TestInitServerCrashWindows(t *testing.T) {
	boom := errors.New("injected crash")
	t.Run("after the database is created", func(t *testing.T) {
		dir, cfgPath := initEnv(t)
		initFaults.afterCreate = func() error { return boom }
		t.Cleanup(func() { initFaults.afterCreate = nil })
		if _, err := runInit(t, cfgPath, nil); !errors.Is(err, boom) {
			t.Fatalf("err = %v", err)
		}
		initFaults.afterCreate = nil
		probe, _ := jobstore.Probe(filepath.Join(dir, config.DBFileName))
		if probe.StoreID == "" {
			t.Fatal("the database must carry the id after the crash")
		}
		res, err := runInit(t, cfgPath, nil)
		if err != nil || res.StoreID != probe.StoreID {
			t.Fatalf("rerun must reuse the id %s, got %+v, %v", probe.StoreID, res, err)
		}
	})
	t.Run("before the rename", func(t *testing.T) {
		_, cfgPath := initEnv(t)
		initFaults.beforeRename = func() error { return boom }
		t.Cleanup(func() { initFaults.beforeRename = nil })
		if _, err := runInit(t, cfgPath, nil); !errors.Is(err, boom) {
			t.Fatalf("err = %v", err)
		}
		initFaults.beforeRename = nil
		if _, err := os.Stat(cfgPath); err == nil {
			t.Fatal("no file may exist")
		}
		if left, _ := filepath.Glob(filepath.Join(filepath.Dir(cfgPath), ".gofer-write-*")); len(left) != 0 {
			t.Fatalf("temp files left: %v", left)
		}
		if _, err := runInit(t, cfgPath, nil); err != nil {
			t.Fatalf("rerun: %v", err)
		}
	})
}

func TestInitServerWritesThroughSymlink(t *testing.T) {
	_, cfgPath := initEnv(t)
	real := filepath.Join(t.TempDir(), "real.yaml")
	if err := os.WriteFile(real, []byte("server: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, cfgPath); err != nil {
		t.Skipf("symlinks are not supported here: %v", err)
	}
	if _, err := runInit(t, cfgPath, func(o *InitServerOptions) { o.Force = true }); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(cfgPath); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the link must stay a link (%v, %v)", fi, err)
	}
	if !strings.Contains(readFile(t, real), "config_store:") {
		t.Fatal("the link target must carry the new content")
	}
}

func TestInitServerAdoptStore(t *testing.T) {
	t.Run("refuses a database without data", func(t *testing.T) {
		dir, cfgPath := initEnv(t)
		id := jobstore.NewStoreID()
		db := filepath.Join(dir, config.DBFileName)
		seedDB(t, db, id, false)
		_, err := runInit(t, cfgPath, func(o *InitServerOptions) { o.AdoptID, o.AdoptDB = id, db })
		if !errors.Is(err, ErrInitRefused) || !strings.Contains(err.Error(), "holds no data") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("refuses another id", func(t *testing.T) {
		dir, cfgPath := initEnv(t)
		db := filepath.Join(dir, config.DBFileName)
		seedDB(t, db, jobstore.NewStoreID(), true)
		_, err := runInit(t, cfgPath, func(o *InitServerOptions) { o.AdoptID, o.AdoptDB = jobstore.NewStoreID(), db })
		if !errors.Is(err, ErrInitRefused) || !strings.Contains(err.Error(), "not") {
			t.Fatalf("err = %v", err)
		}
		if _, err := os.Stat(cfgPath); err == nil {
			t.Fatal("no file may be written")
		}
	})
	t.Run("default location writes no storage section", func(t *testing.T) {
		dir, cfgPath := initEnv(t)
		id := jobstore.NewStoreID()
		db := filepath.Join(dir, config.DBFileName)
		seedDB(t, db, id, true)
		res, err := runInit(t, cfgPath, func(o *InitServerOptions) { o.AdoptID, o.AdoptDB = id, db })
		if err != nil || !res.Adopted || !strings.HasPrefix(res.RootToken, "gst_") {
			t.Fatalf("res = %+v, err = %v", res, err)
		}
		got := readFile(t, cfgPath)
		if strings.Contains(got, "storage:") || !strings.Contains(got, "id: "+id) || !strings.Contains(got, res.RootToken) {
			t.Fatalf("content:\n%s", got)
		}
		if cfg, _, err := config.Load(cfgPath); err != nil || cfg.Server.Token != res.RootToken {
			t.Fatalf("load: %v", err)
		}
	})
	t.Run("another location writes storage.db_path", func(t *testing.T) {
		_, cfgPath := initEnv(t)
		id := jobstore.NewStoreID()
		db := filepath.Join(t.TempDir(), "kept.db")
		seedDB(t, db, id, true)
		if _, err := runInit(t, cfgPath, func(o *InitServerOptions) { o.AdoptID, o.AdoptDB = id, db }); err != nil {
			t.Fatal(err)
		}
		cfg, _, err := config.Load(cfgPath)
		if err != nil {
			t.Fatal(err)
		}
		if got, _ := cfg.ResolveDBPathChecked(); got != db {
			t.Fatalf("db path = %q, want %q", got, db)
		}
	})
}

// Without --store a fresh install is file mode: no marker, no database is created.
func TestInitServerDefaultIsFileMode(t *testing.T) {
	dir, cfgPath := initEnv(t)
	res, err := runInit(t, cfgPath, func(o *InitServerOptions) { o.Store = false })
	if err != nil || res.StoreID != "" || res.FileMode {
		t.Fatalf("res = %+v, err = %v", res, err)
	}
	if strings.Contains(readFile(t, cfgPath), "config_store") {
		t.Fatal("a file-mode config carries no marker")
	}
	if _, err := os.Stat(filepath.Join(dir, config.DBFileName)); err == nil {
		t.Fatal("no database may be created in file mode")
	}
	if cfg, _, err := config.Load(cfgPath); err != nil {
		t.Fatal(err)
	} else if id, _ := cfg.StoreMarkerID(); id != "" {
		t.Fatalf("marker id = %q", id)
	}
}

// A database that is already bound to a store is never downgraded to a file-mode file.
func TestInitServerWithoutStoreRefusesBoundDatabase(t *testing.T) {
	dir, cfgPath := initEnv(t)
	id := jobstore.NewStoreID()
	seedDB(t, filepath.Join(dir, config.DBFileName), id, false)
	_, err := runInit(t, cfgPath, func(o *InitServerOptions) { o.Store = false })
	if !errors.Is(err, ErrInitRefused) || !strings.Contains(err.Error(), "--store") {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(cfgPath); err == nil {
		t.Fatal("no file may be written")
	}
}
