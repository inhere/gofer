package core

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/gookit/goutil/x/assert"

	"github.com/inhere/gofer/internal/agent"
	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/jobstore"
)

// storedEntries reads every config_entries row as path → value.
func storedEntries(t *testing.T, st *jobstore.Store) map[string]string {
	t.Helper()
	rows, err := st.ListConfigEntries()
	assert.NoErr(t, err)
	out := map[string]string{}
	for _, r := range rows {
		out[r.Path] = r.ValueYAML
	}
	return out
}

func readBytes(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	assert.NoErr(t, err)
	return string(b)
}

func withHooks(t *testing.T, set func()) {
	t.Helper()
	saved := configWriteHooks
	t.Cleanup(func() { configWriteHooks = saved })
	set()
}

const fileProject = "# the operator's note\nprojects:\n  fp:\n    host_path: /srv/fp\n"

func addDBProject(next *config.Config, key string) {
	p := config.ProjectConfig{HostPath: "/srv/" + key}
	if next.Projects == nil {
		next.Projects = map[string]config.ProjectConfig{}
	}
	next.Projects[key] = p
}

// A new entry goes to the database; the file keeps every byte.
func TestStoreUpdateNewEntryGoesToDatabase(t *testing.T) {
	d := newMarkedDeployment(t, map[string]string{"projects.sp": "host_path: /srv/sp\n"}, fileProject)
	cr, st := buildStoreMode(t, d)
	fileBefore := readBytes(t, d.cfgPath)
	assert.NoErr(t, cr.UpdateBy("alice", func(next *config.Config) error {
		addDBProject(next, "np")
		return nil
	}))
	assert.Eq(t, fileBefore, readBytes(t, d.cfgPath))
	rows := storedEntries(t, st)
	assert.Contains(t, rows["projects.np"], "host_path: /srv/np")
	assert.Contains(t, rows["projects.sp"], "/srv/sp")
	_, hasFile := rows["projects.fp"]
	assert.False(t, hasFile)
	got := cr.Config()
	assert.Eq(t, "/srv/np", got.Projects["np"].HostPath)
	assert.Eq(t, config.EntrySourceDB, got.EntrySource("projects.np"))
	audit, err := st.ListConfigAudit("projects.np", 10)
	assert.NoErr(t, err)
	assert.Len(t, audit, 1)
	assert.Eq(t, "alice", audit[0].Actor)
	assert.Eq(t, "", audit[0].BeforeMasked)
}

// An entry the file declares is rewritten in the file; the database is not touched.
func TestStoreUpdateFileEntryWritesFile(t *testing.T) {
	d := newMarkedDeployment(t, map[string]string{"projects.sp": "host_path: /srv/sp\n"}, fileProject)
	cr, st := buildStoreMode(t, d)
	dbBefore := storedEntries(t, st)
	assert.NoErr(t, cr.Update(func(next *config.Config) error {
		p := next.Projects["fp"]
		p.MaxConcurrentJobs = 3
		next.Projects["fp"] = p
		return nil
	}))
	text := readBytes(t, d.cfgPath)
	assert.Contains(t, text, "max_concurrent_jobs: 3")
	assert.Contains(t, text, "# the operator's note")
	assert.NotContains(t, text, "projects.sp")
	assert.NotContains(t, text, "/srv/sp")
	assert.Eq(t, dbBefore, storedEntries(t, st))
	audit, err := st.ListConfigAudit("projects.", 10)
	assert.NoErr(t, err)
	assert.Len(t, audit, 0)
}

// A shadowed entry (file and database both have it) is written to the file.
func TestStoreUpdateShadowedEntryWritesFile(t *testing.T) {
	d := newMarkedDeployment(t, map[string]string{"projects.fp": "host_path: /srv/dormant\n"}, fileProject)
	cr, st := buildStoreMode(t, d)
	assert.Eq(t, config.EntrySourceShadowed, cr.Config().EntrySource("projects.fp"))
	assert.NoErr(t, cr.Update(func(next *config.Config) error {
		p := next.Projects["fp"]
		p.MaxConcurrentJobs = 2
		next.Projects["fp"] = p
		return nil
	}))
	assert.Contains(t, readBytes(t, d.cfgPath), "max_concurrent_jobs: 2")
	assert.Contains(t, storedEntries(t, st)["projects.fp"], "/srv/dormant")
}

// Mixed changes: the file entry lands in the file, the new entry in the database, and what
// else the file says (an unrelated custom key, comments) keeps its bytes.
func TestStoreUpdateMixedChange(t *testing.T) {
	extra := "custom_top: 123 # keep\n" + fileProject
	d := newMarkedDeployment(t, nil, extra)
	cr, st := buildStoreMode(t, d)
	assert.NoErr(t, cr.Update(func(next *config.Config) error {
		p := next.Projects["fp"]
		p.MaxConcurrentJobs = 4
		next.Projects["fp"] = p
		addDBProject(next, "np")
		return nil
	}))
	text := readBytes(t, d.cfgPath)
	assert.Contains(t, text, "custom_top: 123 # keep")
	assert.Contains(t, text, "max_concurrent_jobs: 4")
	assert.NotContains(t, text, "/srv/np")
	assert.Contains(t, storedEntries(t, st)["projects.np"], "/srv/np")
	// A reload reads the written values back.
	_, err := cr.ReloadConfigReport()
	assert.NoErr(t, err)
	got := cr.Config()
	assert.Eq(t, 4, got.Projects["fp"].MaxConcurrentJobs)
	assert.Eq(t, "/srv/np", got.Projects["np"].HostPath)
}

// With only database changes the file is not rewritten at all, however many stored
// entries and users the deployment has.
func TestStoreUpdateLeavesFileBytesWhenOnlyDatabaseChanges(t *testing.T) {
	extra := "# head comment\nserver_note: x\n" + fileProject + "work:\n  digest_enabled: true\n"
	d := newMarkedDeployment(t, map[string]string{
		"projects.sp":     "host_path: /srv/sp\n",
		"server.language": "zh",
	}, extra)
	cr, st := buildStoreMode(t, d)
	before := readBytes(t, d.cfgPath)
	assert.NoErr(t, cr.Update(func(next *config.Config) error {
		p := next.Projects["sp"]
		p.MaxConcurrentJobs = 5
		next.Projects["sp"] = p
		next.Server.Language = "en"
		return nil
	}))
	assert.Eq(t, before, readBytes(t, d.cfgPath))
	rows := storedEntries(t, st)
	assert.Contains(t, rows["projects.sp"], "max_concurrent_jobs: 5")
	assert.Contains(t, rows["server.language"], "en")
}

// The audit rows carry the masked before / after values: the placement table's secret
// column decides, never the writer.
func TestStoreUpdateAuditMasksSecrets(t *testing.T) {
	d := newMarkedDeployment(t, map[string]string{
		"agents.sec": "type: cli-agent\ncommand: echo\nargs: [\"{{prompt}}\"]\nenv:\n  API_KEY: old-secret-value\n",
	}, "")
	cr, st := buildStoreMode(t, d)
	assert.NoErr(t, cr.UpdateBy("bob", func(next *config.Config) error {
		a := next.Agents["sec"]
		a.Env = map[string]string{"API_KEY": "new-secret-value"}
		next.Agents["sec"] = a
		return nil
	}))
	audit, err := st.ListConfigAudit("agents.sec", 10)
	assert.NoErr(t, err)
	assert.Len(t, audit, 1)
	line := audit[0]
	assert.Eq(t, "bob", line.Actor)
	assert.Contains(t, line.BeforeMasked, config.MaskedValue)
	assert.Contains(t, line.AfterMasked, config.MaskedValue)
	assert.NotContains(t, line.BeforeMasked+line.AfterMasked, "secret-value")
	assert.Contains(t, line.AfterMasked, "command: echo")
	// the stored value itself is the real one
	assert.Contains(t, storedEntries(t, st)["agents.sec"], "new-secret-value")
}

// A plain write that changes a file-only field is refused in store mode, names the field and
// leaves everything as it was.
func TestStoreUpdateRefusesFileOnlyFields(t *testing.T) {
	d := newMarkedDeployment(t, map[string]string{"projects.sp": "host_path: /srv/sp\n"}, fileProject)
	cr, st := buildStoreMode(t, d)
	fileBefore, rev := readBytes(t, d.cfgPath), cr.Snapshot().Rev
	dbBefore := storedEntries(t, st)
	cases := map[string]func(next *config.Config){
		"server.metrics.token": func(next *config.Config) { next.Server.Metrics.Token = "m" },
		"server.runner_probe.interval_seconds": func(next *config.Config) {
			next.Server.RunnerProbe.IntervalSeconds = 99
		},
		"projects.sp.secrets": func(next *config.Config) {
			p := next.Projects["sp"]
			p.Secrets = []string{"S"}
			next.Projects["sp"] = p
		},
	}
	for path, mut := range cases {
		err := cr.Update(func(next *config.Config) error { mut(next); return nil })
		var refusal *config.WriteRefusal
		if !assert.True(t, errors.As(err, &refusal), path) {
			continue
		}
		assert.Eq(t, path, refusal.Path)
		assert.Contains(t, refusal.Reason, "edit the configuration file")
	}
	assert.Eq(t, fileBefore, readBytes(t, d.cfgPath))
	assert.Eq(t, dbBefore, storedEntries(t, st))
	assert.Eq(t, rev, cr.Snapshot().Rev)
}

// In the file mode the same fields stay writable (nothing changed there).
func TestFileModeStillWritesFileOnlyAndExecFields(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	root := t.TempDir()
	assert.NoErr(t, os.WriteFile(path, []byte("storage:\n  root: "+filepath.ToSlash(root)+"\nserver:\n  token: tok\nprojects:\n  fp:\n    host_path: /srv/fp\n"), 0o600))
	cfg, _, err := config.Load(path)
	assert.NoErr(t, err)
	cr, err := Build(cfg, WithConfigPath(path), WithAgentDetector(agent.NoopDetector{}))
	assert.NoErr(t, err)
	defer func() { _ = cr.Close() }()
	assert.NoErr(t, cr.Update(func(next *config.Config) error {
		next.Server.Metrics.Token = "m"
		p := next.Projects["fp"]
		p.Secrets = []string{"S"}
		p.AllowExec = true
		next.Projects["fp"] = p
		return nil
	}))
	text := readBytes(t, path)
	assert.Contains(t, text, "token: m")
	assert.Contains(t, text, "allow_exec: true")
}

// entry-exec fields are refused for a plain write in store mode only.
func TestStoreUpdateRefusesEntryExecFields(t *testing.T) {
	d := newMarkedDeployment(t, map[string]string{"projects.sp": "host_path: /srv/sp\n"}, fileProject)
	cr, st := buildStoreMode(t, d)
	for _, key := range []string{"sp"} {
		err := cr.Update(func(next *config.Config) error {
			p := next.Projects[key]
			p.AllowExec = true
			next.Projects[key] = p
			return nil
		})
		var refusal *config.WriteRefusal
		assert.True(t, errors.As(err, &refusal), key)
		assert.Eq(t, "projects."+key+".allow_exec", refusal.Path)
	}
	err := cr.Update(func(next *config.Config) error {
		p := next.Projects["sp"]
		p.Stage = &config.ProjectStage{VerifyCmd: "make check"}
		next.Projects["sp"] = p
		return nil
	})
	var stageRefusal *config.WriteRefusal
	assert.True(t, errors.As(err, &stageRefusal))
	assert.Eq(t, "projects.sp.stage.verify_cmd", stageRefusal.Path)
	err = cr.Update(func(next *config.Config) error {
		next.Session.InjectCommands = []string{"x"}
		return nil
	})
	var refusal *config.WriteRefusal
	assert.True(t, errors.As(err, &refusal))
	assert.Eq(t, "session.inject_commands", refusal.Path)
	err = cr.Update(func(next *config.Config) error {
		next.Server.WorkerEnrollment.TrustedProxies = []string{"10.0.0.1"}
		return nil
	})
	assert.True(t, errors.As(err, &refusal))
	assert.Eq(t, "server.worker_enrollment.trusted_proxies", refusal.Path)
	assert.NotContains(t, storedEntries(t, st)["projects.sp"], "allow_exec")
}

// A field the file keeps (secrets, tools, boot settings) is written to the file as before.
func TestStoreUpdateFileOwnedFieldsGoToFile(t *testing.T) {
	d := newMarkedDeployment(t, nil, fileProject)
	cr, st := buildStoreMode(t, d)
	assert.NoErr(t, cr.Update(func(next *config.Config) error {
		next.Server.Addr = "127.0.0.1:9999"
		return nil
	}))
	assert.Contains(t, readBytes(t, d.cfgPath), "127.0.0.1:9999")
	assert.Len(t, storedEntries(t, st), 0)
}

// Fault 1: the failure comes after the temporary files are written and before anything is
// renamed.
func TestStoreUpdateFailureBeforeRename(t *testing.T) {
	d := newMarkedDeployment(t, nil, fileProject)
	cr, st := buildStoreMode(t, d)
	fileBefore, rev := readBytes(t, d.cfgPath), cr.Snapshot().Rev
	withHooks(t, func() { configWriteHooks.afterStage = func() error { return errors.New("boom stage") } })
	err := cr.Update(func(next *config.Config) error {
		p := next.Projects["fp"]
		p.MaxConcurrentJobs = 3
		next.Projects["fp"] = p
		addDBProject(next, "np")
		return nil
	})
	assert.Err(t, err)
	assert.Eq(t, fileBefore, readBytes(t, d.cfgPath))
	assert.Len(t, storedEntries(t, st), 0)
	assert.Eq(t, rev, cr.Snapshot().Rev)
	assert.Eq(t, 0, cr.Config().Projects["fp"].MaxConcurrentJobs)
	assertNoTempFiles(t, filepath.Dir(d.cfgPath))
}

func assertNoTempFiles(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	assert.NoErr(t, err)
	for _, e := range entries {
		assert.False(t, strings.Contains(e.Name(), ".tmp-"), "leftover temporary file "+e.Name())
	}
}

// Fault 2: two files are written, the second rename fails: the first is put back, the
// transaction is rolled back, nothing is published.
func TestStoreUpdateRenameFailsHalfWay(t *testing.T) {
	d := newMarkedDeployment(t, nil, "include: [config.d/*.yaml]\nprojects:\n  mp:\n    host_path: /srv/mp\n")
	frag := filepath.Join(filepath.Dir(d.cfgPath), "config.d", "agents.yaml")
	assert.NoErr(t, os.MkdirAll(filepath.Dir(frag), 0o755))
	assert.NoErr(t, os.WriteFile(frag, []byte("agents:\n  fa:\n    type: cli-agent\n    command: echo\n    args: [\"{{prompt}}\"]\n"), 0o600))
	cr, st := buildStoreMode(t, d)
	mainBefore, fragBefore, rev := readBytes(t, d.cfgPath), readBytes(t, frag), cr.Snapshot().Rev
	mut := func(next *config.Config) error {
		p := next.Projects["mp"]
		p.MaxConcurrentJobs = 3
		next.Projects["mp"] = p
		a := next.Agents["fa"]
		a.MaxConcurrent = 2
		next.Agents["fa"] = a
		addDBProject(next, "np")
		return nil
	}
	renamed := 0
	withHooks(t, func() {
		configWriteHooks.beforeRename = func(i int, target string) error {
			if i == 1 {
				return errors.New("boom rename")
			}
			renamed++
			return nil
		}
	})
	assert.Err(t, cr.Update(mut))
	assert.Eq(t, 1, renamed)
	assert.Eq(t, mainBefore, readBytes(t, d.cfgPath))
	assert.Eq(t, fragBefore, readBytes(t, frag))
	assert.Len(t, storedEntries(t, st), 0)
	assert.Eq(t, rev, cr.Snapshot().Rev)
	assertNoTempFiles(t, filepath.Dir(d.cfgPath))
	assertNoTempFiles(t, filepath.Dir(frag))

	// And without the fault the same write lands in both files and the database.
	withHooks(t, func() {
		configWriteHooks = struct {
			afterStage   func() error
			beforeRename func(i int, target string) error
			beforeCommit func() error
		}{}
	})
	assert.NoErr(t, cr.Update(mut))
	assert.Contains(t, readBytes(t, d.cfgPath), "max_concurrent_jobs: 3")
	assert.Contains(t, readBytes(t, frag), "max_concurrent: 2")
	assert.Contains(t, storedEntries(t, st)["projects.np"], "/srv/np")
}

// Fault 3: every file is renamed and the transaction fails to commit: the files go back to
// their old bytes and the entries are not stored.
func TestStoreUpdateCommitFailureRestoresFiles(t *testing.T) {
	d := newMarkedDeployment(t, nil, fileProject)
	cr, st := buildStoreMode(t, d)
	fileBefore, rev := readBytes(t, d.cfgPath), cr.Snapshot().Rev
	withHooks(t, func() { configWriteHooks.beforeCommit = func() error { return errors.New("boom commit") } })
	err := cr.Update(func(next *config.Config) error {
		p := next.Projects["fp"]
		p.MaxConcurrentJobs = 3
		next.Projects["fp"] = p
		addDBProject(next, "np")
		return nil
	})
	assert.Err(t, err)
	assert.Eq(t, fileBefore, readBytes(t, d.cfgPath))
	assert.Len(t, storedEntries(t, st), 0)
	audit, aerr := st.ListConfigAudit("", 10)
	assert.NoErr(t, aerr)
	assert.Len(t, audit, 0)
	assert.Eq(t, rev, cr.Snapshot().Rev)
	assertNoTempFiles(t, filepath.Dir(d.cfgPath))
}

// A symbolic link to the configuration file stays a link; the file it points at is written.
func TestStoreUpdateWritesThroughSymlink(t *testing.T) {
	d := newMarkedDeployment(t, nil, fileProject)
	realDir := t.TempDir()
	real := filepath.Join(realDir, "real.yaml")
	assert.NoErr(t, os.Rename(d.cfgPath, real))
	if err := os.Symlink(real, d.cfgPath); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	cr, _ := buildStoreMode(t, d)
	assert.NoErr(t, cr.Update(func(next *config.Config) error {
		p := next.Projects["fp"]
		p.MaxConcurrentJobs = 7
		next.Projects["fp"] = p
		return nil
	}))
	fi, err := os.Lstat(d.cfgPath)
	assert.NoErr(t, err)
	assert.True(t, fi.Mode()&os.ModeSymlink != 0, "the link was replaced")
	assert.Contains(t, readBytes(t, real), "max_concurrent_jobs: 7")
}

// The permission bits of the existing file survive the rewrite.
func TestStoreUpdateKeepsFilePermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("permission bits are not meaningful on Windows")
	}
	d := newMarkedDeployment(t, nil, fileProject)
	assert.NoErr(t, os.Chmod(d.cfgPath, 0o640))
	cr, _ := buildStoreMode(t, d)
	assert.NoErr(t, cr.Update(func(next *config.Config) error {
		p := next.Projects["fp"]
		p.MaxConcurrentJobs = 7
		next.Projects["fp"] = p
		return nil
	}))
	fi, err := os.Stat(d.cfgPath)
	assert.NoErr(t, err)
	assert.Eq(t, os.FileMode(0o640), fi.Mode().Perm())
}

// Only an entry the file shadows may be cleaned up, and only its stored row goes.
func TestDeleteShadowedEntry(t *testing.T) {
	d := newMarkedDeployment(t, map[string]string{
		"projects.fp": "host_path: /srv/dormant\n",
		"projects.sp": "host_path: /srv/sp\n",
	}, fileProject)
	cr, st := buildStoreMode(t, d)
	assert.ErrIs(t, cr.DeleteShadowedEntry("carol", "projects.sp"), ErrEntryNotShadowed)
	assert.ErrIs(t, cr.DeleteShadowedEntry("carol", "projects.nope"), ErrEntryNotShadowed)
	assert.NoErr(t, cr.DeleteShadowedEntry("carol", "projects.fp"))
	rows := storedEntries(t, st)
	_, still := rows["projects.fp"]
	assert.False(t, still)
	assert.Contains(t, rows["projects.sp"], "/srv/sp")
	assert.Eq(t, config.EntrySourceFile, cr.Config().EntrySource("projects.fp"))
	audit, err := st.ListConfigAudit("projects.fp", 10)
	assert.NoErr(t, err)
	assert.Len(t, audit, 1)
	assert.Eq(t, "carol", audit[0].Actor)
	assert.Eq(t, "", audit[0].AfterMasked)
}

// File mode: Update writes exactly the bytes config.Save writes (the code path did not move).
func TestFileModeUpdateBytesMatchSave(t *testing.T) {
	body := "# note\nstorage:\n  root: ROOT\nserver:\n  token: tok\nprojects:\n  fp:\n    host_path: /srv/fp\ncustom_top: 1 # keep\n"
	mut := func(next *config.Config) error {
		p := next.Projects["fp"]
		p.MaxConcurrentJobs = 3
		next.Projects["fp"] = p
		next.Projects["zz"] = config.ProjectConfig{HostPath: "/srv/zz"}
		next.Server.Language = "en"
		return nil
	}
	run := func(viaCore bool) string {
		dir := t.TempDir()
		path := filepath.Join(dir, "config.yaml")
		text := strings.ReplaceAll(body, "ROOT", filepath.ToSlash(filepath.Join(dir, "root")))
		assert.NoErr(t, os.WriteFile(path, []byte(text), 0o644))
		cfg, _, err := config.Load(path)
		assert.NoErr(t, err)
		if viaCore {
			cr, err := Build(cfg, WithConfigPath(path), WithAgentDetector(agent.NoopDetector{}))
			assert.NoErr(t, err)
			defer func() { _ = cr.Close() }()
			assert.NoErr(t, cr.Update(mut))
		} else {
			next := cfg.Clone()
			assert.NoErr(t, mut(next))
			assert.NoErr(t, config.Save(path, next))
		}
		return strings.ReplaceAll(readBytes(t, path), filepath.ToSlash(dir), "DIR")
	}
	assert.Eq(t, run(false), run(true))
}

// The refusal is about entries the write would store in the database. An entry of the file
// keeps today's writability: its exec and file-only fields are written to the file.
func TestStoreUpdateFileEntryKeepsExecAndFileOnlyWritable(t *testing.T) {
	d := newMarkedDeployment(t, map[string]string{"projects.sp": "host_path: /srv/sp\n"}, fileProject)
	cr, st := buildStoreMode(t, d)
	assert.NoErr(t, cr.Update(func(next *config.Config) error {
		p := next.Projects["fp"]
		p.Verify = []string{"make", "test"}
		p.AllowExec = true
		p.Secrets = []string{"S"}
		next.Projects["fp"] = p
		return nil
	}))
	text := readBytes(t, d.cfgPath)
	assert.Contains(t, text, "verify:")
	assert.Contains(t, text, "allow_exec: true")
	assert.NotContains(t, storedEntries(t, st)["projects.sp"], "verify")
	assert.Eq(t, []string{"make", "test"}, cr.Config().Projects["fp"].Verify)
	assert.Len(t, storedEntries(t, st), 1)

	// the same field on a database entry is refused
	err := cr.Update(func(next *config.Config) error {
		p := next.Projects["sp"]
		p.Verify = []string{"make", "test"}
		next.Projects["sp"] = p
		return nil
	})
	var refusal *config.WriteRefusal
	assert.True(t, errors.As(err, &refusal))
	assert.Eq(t, "projects.sp.verify", refusal.Path)
}

// A shadowed entry removed through an ordinary write goes from the file AND the database in
// that one write, so a reload does not bring the stored value back.
func TestStoreUpdateRemovingShadowedEntryDropsStoredRow(t *testing.T) {
	d := newMarkedDeployment(t, map[string]string{
		"projects.fp": "host_path: /srv/dormant\n",
		"projects.sp": "host_path: /srv/sp\n",
	}, fileProject)
	cr, st := buildStoreMode(t, d)
	assert.Eq(t, config.EntrySourceShadowed, cr.Config().EntrySource("projects.fp"))
	assert.NoErr(t, cr.UpdateBy("dave", func(next *config.Config) error {
		delete(next.Projects, "fp")
		return nil
	}))
	_, inMemory := cr.Config().Projects["fp"]
	assert.False(t, inMemory)
	assert.NotContains(t, readBytes(t, d.cfgPath), "fp:")
	rows := storedEntries(t, st)
	_, stored := rows["projects.fp"]
	assert.False(t, stored)
	assert.Contains(t, rows["projects.sp"], "/srv/sp")
	audit, err := st.ListConfigAudit("projects.fp", 10)
	assert.NoErr(t, err)
	assert.Len(t, audit, 1)
	assert.Eq(t, "dave", audit[0].Actor)
	assert.Contains(t, audit[0].BeforeMasked, "/srv/dormant")
	assert.Eq(t, "", audit[0].AfterMasked)

	_, err = cr.ReloadConfigReport()
	assert.NoErr(t, err)
	_, back := cr.Config().Projects["fp"]
	assert.False(t, back, "the stored value came back on reload")
	assert.Eq(t, "/srv/sp", cr.Config().Projects["sp"].HostPath)
}

// Removing a file-only entry leaves the database alone.
func TestStoreUpdateRemovingFileEntryLeavesDatabase(t *testing.T) {
	d := newMarkedDeployment(t, map[string]string{"projects.sp": "host_path: /srv/sp\n"}, fileProject)
	cr, st := buildStoreMode(t, d)
	assert.NoErr(t, cr.Update(func(next *config.Config) error {
		delete(next.Projects, "fp")
		return nil
	}))
	assert.Len(t, storedEntries(t, st), 1)
	audit, err := st.ListConfigAudit("", 10)
	assert.NoErr(t, err)
	assert.Len(t, audit, 0)
}
