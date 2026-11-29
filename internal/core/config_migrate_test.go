package core

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/gookit/goutil/x/assert"

	configtmpl "github.com/inhere/gofer/config"
	"github.com/inhere/gofer/internal/agent"
	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/jobstore"
)

const (
	strongTokenA = "Xk3-9fQz7LmB2vTnR8wYpD4sHj6uCe1A"
	strongTokenB = "Qw5-2eRt8YuI1oPaS6dFgH3jKlZx9CvB"
)

type fileDeployment struct {
	dir     string
	cfgPath string
	dbPath  string
}

func migrateBody(db string) string {
	return fmt.Sprintf(`# operator note kept
storage:
  db_path: %s
server:
  token: %s
  language: en
  callers:
    - id: ops
      token: %s
      can_admin: true
    - id: ci
      name: CI
      token: %s
      max_concurrent_jobs: 2
      ceiling:
        projects: [fp]
        runners: [local]
        agents: [exec]
  governance:
    default_rate_limit: 5
  event_hooks:
    - name: audit-log
      command: [echo, hello]
      events: [job.terminal]
projects:
  fp:
    # the fp project note
    host_path: /srv/fp
    allowed_agents: [exec]
  risky:
    host_path: /srv/risky
    verify: [make, check]
`, filepath.ToSlash(db), strongTokenA, strongTokenB, "Zx8-4cVb6NmA1sDfG7hJkL2qWe5RtYu3")
}

func newFileDeployment(t *testing.T, body func(db string) string) fileDeployment {
	t.Helper()
	dir := t.TempDir()
	d := fileDeployment{dir: dir, cfgPath: filepath.Join(dir, "config.yaml"), dbPath: filepath.Join(dir, "gofer.db")}
	assertNoOpenHandles(t, d.dbPath)
	assert.NoErr(t, os.WriteFile(d.cfgPath, []byte(body(d.dbPath)), 0o600))
	return d
}

func (d fileDeployment) build(t *testing.T) (*Core, *jobstore.Store) {
	t.Helper()
	cfg, _, err := config.Load(d.cfgPath)
	assert.NoErr(t, err)
	merged, st, err := PrepareServerStore(cfg, d.cfgPath)
	assert.NoErr(t, err)
	config.ApplyProjectOverlays(merged) // serve does this before Build
	cr, err := Build(merged, WithConfigPath(d.cfgPath), WithAgentDetector(agent.NoopDetector{}), WithStore(st))
	assert.NoErr(t, err)
	t.Cleanup(func() { _ = cr.Close() })
	return cr, st
}

// assertNoOpenHandles fails the test when this process still holds the database file open
// after every cleanup ran (registered first, so it runs last). Windows cannot delete an open
// file, Linux can, so without this a leaked connection only shows up on the Windows host.
func assertNoOpenHandles(t *testing.T, dbPath string) {
	t.Helper()
	t.Cleanup(func() {
		fds, err := os.ReadDir("/proc/self/fd")
		if err != nil {
			return // no /proc: the Windows run covers it
		}
		for _, fd := range fds {
			target, err := os.Readlink(filepath.Join("/proc/self/fd", fd.Name()))
			if err == nil && strings.HasPrefix(target, dbPath) {
				t.Errorf("the database file is still open after the test: %s", target)
			}
		}
	})
}

// dbState is what a migration may change in the database.
type dbState struct {
	entries int
	callers int
	audit   int
	id      string
}

func readDBState(t *testing.T, st *jobstore.Store) dbState {
	t.Helper()
	rows, err := st.ListConfigEntries()
	assert.NoErr(t, err)
	callers, err := st.ListStoredCallers()
	assert.NoErr(t, err)
	audit, err := st.ListConfigAudit("", 1000)
	assert.NoErr(t, err)
	id, _, err := st.ConfigStoreID()
	assert.NoErr(t, err)
	return dbState{len(rows), len(callers), len(audit), id}
}

func withMigrateFaults(t *testing.T, set func()) {
	t.Helper()
	saved := migrateFaults
	t.Cleanup(func() { migrateFaults = saved })
	set()
}

func entryDest(res config.MigrateResult, path string) (config.MigrateEntry, bool) {
	for _, e := range res.Entries {
		if e.Path == path {
			return e, true
		}
	}
	return config.MigrateEntry{}, false
}

func userDest(res config.MigrateResult, id string) (config.MigrateUser, bool) {
	for _, u := range res.Users {
		if u.ID == id {
			return u, true
		}
	}
	return config.MigrateUser{}, false
}

func backupsOf(t *testing.T, dir string) []string {
	t.Helper()
	m, err := filepath.Glob(filepath.Join(dir, "*.pre-migrate-*.bak"))
	assert.NoErr(t, err)
	return m
}

// The dry run lists everything and changes nothing: not a file byte, not a database row.
func TestMigrateDryRunChangesNothing(t *testing.T) {
	d := newFileDeployment(t, migrateBody)
	cr, st := d.build(t)
	fileBefore := readBytes(t, d.cfgPath)
	dbBefore := readDBState(t, st)
	revBefore := cr.Snapshot().Rev

	res, err := cr.MigrateConfig(config.MigrateOptions{DryRun: true})
	assert.NoErr(t, err)
	assert.True(t, res.DryRun)
	assert.True(t, res.Verified)
	assert.Empty(t, res.Blockers)

	assert.Eq(t, fileBefore, readBytes(t, d.cfgPath))
	assert.Eq(t, dbBefore, readDBState(t, st))
	assert.Empty(t, backupsOf(t, d.dir))
	assert.Eq(t, revBefore, cr.Snapshot().Rev)

	e, ok := entryDest(res, "projects.fp")
	assert.True(t, ok)
	assert.Eq(t, "db", e.Dest)
	e, _ = entryDest(res, "projects.risky")
	assert.Eq(t, "file", e.Dest)
	assert.True(t, e.HighRisk)
	assert.Contains(t, e.Reason, "a later release moves it")
	e, _ = entryDest(res, "server.event_hooks")
	assert.Eq(t, "file", e.Dest)
	assert.True(t, e.HighRisk)
	e, _ = entryDest(res, "server.governance")
	assert.Eq(t, "file", e.Dest) // db-restart
	assert.Contains(t, res.HighRisk, "server.event_hooks")
	assert.Contains(t, res.HighRisk, "projects.risky")

	u, _ := userDest(res, "ci")
	assert.Eq(t, "db", u.Dest)
	u, _ = userDest(res, "ops")
	assert.Eq(t, "file", u.Dest)

	assert.Len(t, res.Files, 1)
	var lost string
	for _, f := range res.Files {
		lost += strings.Join(f.LostComments, "|")
	}
	assert.Contains(t, lost, "# the fp project note")
	assert.NotContains(t, lost, "operator note kept")
}

// Stores that are already store mode, and the three preconditions, refuse.
func TestMigrateRefusals(t *testing.T) {
	t.Run("already store mode", func(t *testing.T) {
		m := newMarkedDeployment(t, map[string]string{"projects.p1": "host_path: /srv/p1\n"}, "")
		cr, _ := buildStoreMode(t, m)
		for _, dry := range []bool{true, false} {
			_, err := cr.MigrateConfig(config.MigrateOptions{DryRun: dry})
			assert.True(t, errors.Is(err, config.ErrMigrateRefused))
			assert.Contains(t, err.Error(), "already")
		}
	})

	noRoot := func(db string) string {
		return fmt.Sprintf("storage:\n  db_path: %s\nserver:\n  callers:\n    - id: alice\n      token: %s\n    - id: bob\n      token: %s\n",
			filepath.ToSlash(db), strongTokenA, strongTokenB)
	}
	t.Run("no root administrator", func(t *testing.T) {
		d := newFileDeployment(t, noRoot)
		cr, st := d.build(t)
		before := readBytes(t, d.cfgPath)
		res, err := cr.MigrateConfig(config.MigrateOptions{DryRun: true})
		assert.NoErr(t, err)
		assert.Len(t, res.Blockers, 1)
		assert.Contains(t, res.Blockers[0], "root administrator")
		_, err = cr.MigrateConfig(config.MigrateOptions{})
		assert.True(t, errors.Is(err, config.ErrMigrateRefused))
		assert.Eq(t, before, readBytes(t, d.cfgPath))
		assert.Eq(t, 0, readDBState(t, st).entries)
		assert.Empty(t, backupsOf(t, d.dir))
		// an unknown id is refused too
		_, err = cr.MigrateConfig(config.MigrateOptions{RootAdmin: "nobody"})
		assert.True(t, errors.Is(err, config.ErrMigrateRefused))
		// naming one makes it the root: it stays in the file with can_admin
		res, err = cr.MigrateConfig(config.MigrateOptions{RootAdmin: "alice"})
		assert.NoErr(t, err)
		assert.True(t, res.Verified)
		assert.Contains(t, readBytes(t, d.cfgPath), "can_admin: true")
		got := cr.Config()
		assert.True(t, slices.Contains(got.Server.RootAdminCallers(), "alice"))
		u, _ := userDest(res, "bob")
		assert.Eq(t, "db", u.Dest)
	})

	capBits := func(db string) string {
		return fmt.Sprintf("storage:\n  db_path: %s\nserver:\n  token: %s\n  governance:\n    require_answer_capability: true\n  callers:\n    - id: ops\n      token: %s\n      can_admin: true\n    - id: bob\n      token: %s\n      can_answer: true\n",
			filepath.ToSlash(db), strongTokenA, strongTokenB, "Zx8-4cVb6NmA1sDfG7hJkL2qWe5RtYu3")
	}
	t.Run("capability bit not converted to a grant", func(t *testing.T) {
		d := newFileDeployment(t, capBits)
		cr, st := d.build(t)
		before := readBytes(t, d.cfgPath)
		res, err := cr.MigrateConfig(config.MigrateOptions{DryRun: true})
		assert.NoErr(t, err)
		assert.Len(t, res.Blockers, 1)
		assert.Contains(t, res.Blockers[0], "bob")
		_, err = cr.MigrateConfig(config.MigrateOptions{})
		assert.True(t, errors.Is(err, config.ErrMigrateRefused))
		assert.Eq(t, before, readBytes(t, d.cfgPath))
		assert.Eq(t, 0, readDBState(t, st).callers)

		// grant them to caller:bob and the migration goes through
		_, err = st.CreateAuthGrant(jobstore.AuthGrant{Subject: "caller:bob", Pattern: "job.review", Scope: "*", GrantedBy: "ops"})
		assert.NoErr(t, err)
		_, err = st.CreateAuthGrant(jobstore.AuthGrant{Subject: "caller:bob", Pattern: "job.wake.others", Scope: "*", GrantedBy: "ops"})
		assert.NoErr(t, err)
		_, err = st.CreateAuthGrant(jobstore.AuthGrant{Subject: "caller:bob", Pattern: "interaction.answer", Scope: "*", GrantedBy: "ops"})
		assert.NoErr(t, err)
		_, err = st.CreateAuthGrant(jobstore.AuthGrant{Subject: "caller:bob", Pattern: "session.reply.others", Scope: "*", GrantedBy: "ops"})
		assert.NoErr(t, err)
		res, err = cr.MigrateConfig(config.MigrateOptions{DryRun: true})
		assert.NoErr(t, err)
		assert.Empty(t, res.Blockers)
	})
}

// A token_env the server process can read moves the caller; one it cannot leaves it in the
// file and says so.
func TestMigrateTokenEnv(t *testing.T) {
	body := func(db string) string {
		return fmt.Sprintf("storage:\n  db_path: %s\nserver:\n  token: %s\n  callers:\n    - id: ops\n      token: %s\n      can_admin: true\n    - id: ci\n      token_env: GOFER_MIGRATE_TEST_CI\n    - id: cd\n      token_env: GOFER_MIGRATE_TEST_CD\n",
			filepath.ToSlash(db), strongTokenA, strongTokenB)
	}
	t.Setenv("GOFER_MIGRATE_TEST_CI", "Zx8-4cVb6NmA1sDfG7hJkL2qWe5RtYu3")
	t.Setenv("GOFER_MIGRATE_TEST_CD", "")
	d := newFileDeployment(t, body)
	cr, st := d.build(t)
	res, err := cr.MigrateConfig(config.MigrateOptions{})
	assert.NoErr(t, err)
	u, _ := userDest(res, "ci")
	assert.Eq(t, "db", u.Dest)
	u, _ = userDest(res, "cd")
	assert.Eq(t, "file", u.Dest)
	assert.Contains(t, u.Reason, "GOFER_MIGRATE_TEST_CD")
	rows, err := st.ListStoredCallers()
	assert.NoErr(t, err)
	assert.Len(t, rows, 1)
	assert.Eq(t, "ci", rows[0].ID)
	assert.Eq(t, tokenHash("Zx8-4cVb6NmA1sDfG7hJkL2qWe5RtYu3"), rows[0].TokenHash)
	text := readBytes(t, d.cfgPath)
	assert.Contains(t, text, "id: cd")
	assert.NotContains(t, text, "id: ci")
	// the note about env rotation is part of the result
	assert.Contains(t, strings.Join(res.Notes, "\n"), "token_env")
}

// Duplicate and weak tokens are reported; a duplicate of a moving caller blocks.
func TestMigrateDuplicateAndWeakTokens(t *testing.T) {
	body := func(db string) string {
		return fmt.Sprintf("storage:\n  db_path: %s\nserver:\n  token: %s\n  callers:\n    - id: ops\n      token: %s\n      can_admin: true\n    - id: ci\n      token: %s\n    - id: weak\n      token: short\n",
			filepath.ToSlash(db), strongTokenA, strongTokenB, strongTokenB)
	}
	d := newFileDeployment(t, body)
	cr, _ := d.build(t)
	res, err := cr.MigrateConfig(config.MigrateOptions{DryRun: true})
	assert.NoErr(t, err)
	assert.Eq(t, [][]string{{"ops", "ci"}}, res.DuplicateTokens)
	assert.Len(t, res.WeakTokens, 1)
	assert.Eq(t, "weak", res.WeakTokens[0].ID)
	assert.Len(t, res.Blockers, 1)
	assert.Contains(t, res.Blockers[0], "ci")
	_, err = cr.MigrateConfig(config.MigrateOptions{})
	assert.True(t, errors.Is(err, config.ErrMigrateRefused))
}

func TestWeakTokenRule(t *testing.T) {
	assert.NotEmpty(t, config.WeakTokenReason("short"))
	assert.NotEmpty(t, config.WeakTokenReason(strings.Repeat("a", 40)))
	assert.NotEmpty(t, config.WeakTokenReason("abababababababababababababab"))
	assert.Empty(t, config.WeakTokenReason(strongTokenA))
}

// A successful migration: the file has the marker and only what stays, the entries and the
// users are in the database, the backup is private, and the deployment runs unchanged.
func TestMigrateMovesEntriesAndUsers(t *testing.T) {
	d := newFileDeployment(t, migrateBody)
	cr, st := d.build(t)
	before := cr.Config()
	original := readBytes(t, d.cfgPath)

	res, err := cr.MigrateConfig(config.MigrateOptions{Actor: "ops"})
	assert.NoErr(t, err)
	assert.True(t, res.Verified)
	assert.Len(t, res.Backups, 1)

	text := readBytes(t, d.cfgPath)
	assert.Contains(t, text, "config_store:")
	assert.Contains(t, text, "id: "+res.StoreID+"\n")
	assert.Contains(t, text, "# operator note kept")
	assert.Contains(t, text, "event_hooks")        // db-exec stays
	assert.Contains(t, text, "default_rate_limit") // db-restart stays
	assert.Contains(t, text, "risky")              // entry-exec field: stays
	assert.NotContains(t, text, "allowed_agents")  // fp moved
	assert.NotContains(t, text, "language: en")
	assert.NotContains(t, text, "id: ci")
	assert.Contains(t, text, "id: ops")

	bak := res.Backups[0]
	assert.Eq(t, original, readBytes(t, bak))
	assert.Contains(t, bak, ".pre-migrate-")
	fi, err := os.Stat(bak)
	assert.NoErr(t, err)
	if runtime.GOOS != "windows" {
		assert.Eq(t, os.FileMode(0o600), fi.Mode().Perm())
	}

	id, ok, err := st.ConfigStoreID()
	assert.NoErr(t, err)
	assert.True(t, ok)
	assert.Eq(t, res.StoreID, id)
	rows := storedEntries(t, st)
	assert.Contains(t, rows["projects.fp"], "host_path: /srv/fp")
	assert.Contains(t, rows["server.language"], "en")
	_, riskyStored := rows["projects.risky"]
	assert.False(t, riskyStored)
	callers, err := st.ListStoredCallers()
	assert.NoErr(t, err)
	assert.Len(t, callers, 1)
	assert.Eq(t, "ci", callers[0].ID)
	assert.NotContains(t, callers[0].TokenHash, "Zx8")
	assert.Eq(t, tokenHash("Zx8-4cVb6NmA1sDfG7hJkL2qWe5RtYu3"), callers[0].TokenHash)
	audit, err := st.ListConfigAudit("config.migrate", 5)
	assert.NoErr(t, err)
	assert.Len(t, audit, 1)
	assert.Eq(t, "ops", audit[0].Actor)

	after := cr.Config()
	assert.True(t, after.HasStoreMarker())
	assert.Eq(t, config.EntrySourceDB, after.EntrySource("projects.fp"))
	assert.Eq(t, config.EntrySourceFile, after.EntrySource("projects.risky"))
	assert.Eq(t, before.Projects["fp"].HostPath, after.Projects["fp"].HostPath)
	assert.Eq(t, before.Server.Language, after.Server.Language)
	assertSameEffective(t, before, after)

	// a second run is refused: it is store mode now
	_, err = cr.MigrateConfig(config.MigrateOptions{})
	assert.True(t, errors.Is(err, config.ErrMigrateRefused))

	// and a restart from the rewritten file merges back to the same deployment
	fileCfg, _, err := config.Load(d.cfgPath)
	assert.NoErr(t, err)
	merged, st2, err := PrepareServerStore(fileCfg, d.cfgPath)
	assert.NoErr(t, err)
	t.Cleanup(func() { _ = st2.Close() })
	assertSameEffective(t, before, merged)
}

// assertSameEffective compares two configurations the way the migration does: the tree
// without callers, the identities, their capabilities and ceilings.
func assertSameEffective(t *testing.T, a, b *config.Config) {
	t.Helper()
	at, err := effectiveTree(a)
	assert.NoErr(t, err)
	bt, err := effectiveTree(b)
	assert.NoErr(t, err)
	assert.Empty(t, treeDiff("", at, bt))
	ac, bc := callersByID(a), callersByID(b)
	assert.Eq(t, len(ac), len(bc))
	for id, x := range ac {
		y, ok := bc[id]
		assert.True(t, ok)
		assert.Empty(t, callerDiff(x, y, x.TokenHash == "" && y.TokenHash != "", y.TokenHash))
	}
}

// Every golden input of the effective-configuration safety net migrates with the effective
// configuration unchanged: the strongest equivalence evidence there is.
func TestMigrateKeepsEffectiveConfigGolden(t *testing.T) {
	cases, err := os.ReadDir(filepath.Join("testdata", "effective"))
	assert.NoErr(t, err)
	names := []string{"example"}
	for _, c := range cases {
		if c.IsDir() {
			names = append(names, c.Name())
		}
	}
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			setup := func() string {
				tmp := filepath.ToSlash(t.TempDir())
				t.Setenv("GOFER_WORKSPACE", filepath.Join(tmp, "default-ws"))
				t.Setenv("GOFER_CONFIG_DIR", filepath.Join(tmp, "cfg-dir"))
				t.Setenv(config.EnvConfigPath, "")
				t.Setenv("GOFER_RUN_MODE", "")
				t.Setenv("GOFER_TEST_CI_TOKEN", "Zx8-4cVb6NmA1sDfG7hJkL2qWe5RtYu3")
				if name == "example" {
					assert.NoErr(t, os.WriteFile(filepath.Join(tmp, "config.yaml"), []byte(configtmpl.ExampleYAML), 0o600))
				} else {
					copyEffectiveCase(t, filepath.Join("testdata", "effective", name), tmp)
				}
				return filepath.Join(tmp, "config.yaml")
			}
			cfgPath := setup()
			assertNoOpenHandles(t, filepath.Join(filepath.Dir(cfgPath), "cfg-dir", config.DBFileName))
			d := fileDeployment{dir: filepath.Dir(cfgPath), cfgPath: cfgPath}
			cr0, _ := d.build(t)
			want := cr0.Config()
			cr0.Store.Close()

			cr, st := d.build(t)
			res, err := cr.MigrateConfig(config.MigrateOptions{})
			if err != nil {
				t.Fatalf("migrate: %v", err)
			}
			assert.True(t, res.Verified)
			assert.True(t, cr.Config().HasStoreMarker())
			t.Logf("entries moved: %d, users moved: %d", len(storedEntries(t, st)), readDBState(t, st).callers)
			assertSameEffective(t, want, cr.Config())
		})
	}
}

// A migration whose read-back differs from where it started rolls back: no row, no file
// byte, no backup-less half state.
func TestMigrateVerificationFailureRollsBack(t *testing.T) {
	d := newFileDeployment(t, migrateBody)
	cr, st := d.build(t)
	fileBefore := readBytes(t, d.cfgPath)
	dbBefore := readDBState(t, st)
	revBefore := cr.Snapshot().Rev
	withMigrateFaults(t, func() {
		migrateFaults.alterAfter = func(c *config.Config) {
			p := c.Projects["fp"]
			p.HostPath = "/somewhere/else"
			c.Projects["fp"] = p
		}
	})
	_, err := cr.MigrateConfig(config.MigrateOptions{})
	assert.True(t, errors.Is(err, config.ErrMigrateMismatch))
	assert.Contains(t, err.Error(), "projects.fp")
	assert.Eq(t, fileBefore, readBytes(t, d.cfgPath))
	assert.Eq(t, dbBefore, readDBState(t, st))
	assert.Eq(t, revBefore, cr.Snapshot().Rev)
	assert.False(t, cr.Config().HasStoreMarker())
	left, _ := filepath.Glob(filepath.Join(d.dir, ".config.yaml.tmp-*"))
	assert.Empty(t, left)
}

// A crash between the commit and the file replacement leaves the file without a marker (file
// mode); running the migration again overwrites the entries and finishes.
func TestMigrateRerunAfterCrashBetweenCommitAndRewrite(t *testing.T) {
	d := newFileDeployment(t, migrateBody)
	cr, st := d.build(t)
	fileBefore := readBytes(t, d.cfgPath)
	withMigrateFaults(t, func() {
		migrateFaults.afterCommit = func() error { return errors.New("simulated crash") }
	})
	_, err := cr.MigrateConfig(config.MigrateOptions{})
	assert.Err(t, err)
	assert.Eq(t, fileBefore, readBytes(t, d.cfgPath)) // still file mode
	first := readDBState(t, st)
	assert.True(t, first.entries > 0)
	assert.Eq(t, 1, first.callers)
	assert.NotEmpty(t, first.id)
	assert.False(t, cr.Config().HasStoreMarker())

	// a stale row of an earlier attempt must not survive as a live entry
	d.upsert2(t, st, "projects.stale", "host_path: /srv/stale\n")

	migrateFaults.afterCommit = nil
	res, err := cr.MigrateConfig(config.MigrateOptions{})
	assert.NoErr(t, err)
	assert.Eq(t, first.id, res.StoreID) // the id of the first attempt is reused
	assert.Contains(t, readBytes(t, d.cfgPath), "id: "+first.id)
	rows := storedEntries(t, st)
	_, stale := rows["projects.stale"]
	assert.False(t, stale)
	assert.Contains(t, rows["projects.fp"], "/srv/fp")
	callers, err := st.ListStoredCallers()
	assert.NoErr(t, err)
	assert.Len(t, callers, 1)
	assert.Eq(t, int64(0), callers[0].SupersededAt)
	assert.Eq(t, int64(0), callers[0].DisabledAt)
	assert.True(t, cr.Config().HasStoreMarker())
}

func (fileDeployment) upsert2(t *testing.T, st *jobstore.Store, path, value string) {
	t.Helper()
	assert.NoErr(t, st.WithConfigTx(func(tx jobstore.ConfigTx) error {
		_, err := tx.UpsertConfigEntry(path, value, "test")
		return err
	}))
}

// A rename that fails after the commit puts the files back and says to run it again.
func TestMigrateRenameFailureRestoresFiles(t *testing.T) {
	d := newFileDeployment(t, migrateBody)
	cr, _ := d.build(t)
	fileBefore := readBytes(t, d.cfgPath)
	withMigrateFaults(t, func() {
		migrateFaults.beforeRename = func(i int, target string) error { return errors.New("disk full") }
	})
	_, err := cr.MigrateConfig(config.MigrateOptions{})
	assert.Err(t, err)
	assert.Contains(t, err.Error(), "run the migration again")
	assert.Eq(t, fileBefore, readBytes(t, d.cfgPath))
}

// An include split migrates too: every file is handled and the marker lands in the main one.
func TestMigrateSplitIncludeFiles(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "gofer.db")
	main := filepath.Join(dir, "config.yaml")
	assert.NoErr(t, os.MkdirAll(filepath.Join(dir, "config.d"), 0o755))
	assert.NoErr(t, os.WriteFile(main, []byte(fmt.Sprintf("include: [config.d/projects.yaml]\nstorage:\n  db_path: %s\nserver:\n  token: %s\n  language: en\n", filepath.ToSlash(db), strongTokenA)), 0o600))
	proj := filepath.Join(dir, "config.d", "projects.yaml")
	assert.NoErr(t, os.WriteFile(proj, []byte("# projects here\nprojects:\n  fp:\n    host_path: /srv/fp\n"), 0o600))
	d := fileDeployment{dir: dir, cfgPath: main, dbPath: db}
	cr, st := d.build(t)
	before := cr.Config()
	res, err := cr.MigrateConfig(config.MigrateOptions{})
	assert.NoErr(t, err)
	assert.Len(t, res.Backups, 2)
	assert.Contains(t, readBytes(t, main), "config_store:")
	assert.NotContains(t, readBytes(t, proj), "host_path")
	assert.Contains(t, storedEntries(t, st)["projects.fp"], "/srv/fp")
	assertSameEffective(t, before, cr.Config())
}

// Export masks the secret fields of the placement table; the include_secrets form shows
// them; no token hash is ever part of it.
func TestExportMasksSecrets(t *testing.T) {
	d := newFileDeployment(t, migrateBody)
	cr, _ := d.build(t)
	_, err := cr.MigrateConfig(config.MigrateOptions{})
	assert.NoErr(t, err)

	masked, err := cr.ExportConfig(false)
	assert.NoErr(t, err)
	text := string(masked)
	assert.NotContains(t, text, strongTokenA)
	assert.NotContains(t, text, strongTokenB)
	assert.Contains(t, text, config.MaskedValue)
	assert.Contains(t, text, "host_path: /srv/fp") // a stored entry is part of the export
	assert.Contains(t, text, "id: ci")             // so is a stored user
	assert.NotContains(t, text, tokenHash("Zx8-4cVb6NmA1sDfG7hJkL2qWe5RtYu3"))

	plain, err := cr.ExportConfig(true)
	assert.NoErr(t, err)
	assert.Contains(t, string(plain), strongTokenA)
	assert.NotContains(t, string(plain), tokenHash("Zx8-4cVb6NmA1sDfG7hJkL2qWe5RtYu3"))
}

// export --offline merges file and database read-only with the same masking, and refuses while
// a server holds the database lock.
func TestExportOffline(t *testing.T) {
	d := newFileDeployment(t, migrateBody)
	cr, _ := d.build(t)
	_, err := cr.MigrateConfig(config.MigrateOptions{})
	assert.NoErr(t, err)

	// the server (this Core) is running: its database lock is not ours to take
	lock, err := LockOffline(d.dbPath)
	assert.NoErr(t, err)
	_, err = ExportOffline(d.cfgPath, false)
	assert.True(t, errors.Is(err, ErrDBInUse))
	assert.NoErr(t, lock.Release())
	assert.NoErr(t, cr.Close())

	masked, err := ExportOffline(d.cfgPath, false)
	assert.NoErr(t, err)
	assert.NotContains(t, string(masked), strongTokenA)
	assert.Contains(t, string(masked), "host_path: /srv/fp")
	assert.Contains(t, string(masked), "id: ci")
	plain, err := ExportOffline(d.cfgPath, true)
	assert.NoErr(t, err)
	assert.Contains(t, string(plain), strongTokenA)
}
