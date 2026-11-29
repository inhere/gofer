package core

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"

	yaml "github.com/goccy/go-yaml"

	"github.com/inhere/gofer/internal/authz"
	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/privfile"
)

// `gofer config migrate` (配置入库 P2 T6, design docs/design/2026-11-03-config-into-db-design.md
// §关键流程 迁移). The server runs it under updateMu, so no console write can put an entry
// back into the file in the middle of it.
//
//	checks      not in store mode, a root administrator, capability bits converted to grants
//	plan        where every entry and caller goes; the rewritten files are rendered in memory
//	verify      the configuration the new files + database would give equals the old one
//	backup      <name>.pre-migrate-<time>.bak beside each file that is replaced (0600)
//	stage       the new files are written to temporary files next to their targets
//	commit      ONE transaction: entries, users, store id, audit lines
//	rename      the temporary files replace the files; a failure puts the old bytes back
//	reload      the new generation is published
//
// The order of the last three is what keeps a crash harmless: before the rename the file has
// no marker, so the deployment is still in file mode and a rerun overwrites the entries
// (upsert) and re-activates the users; after it, both stores agree.

// migrateActorSystem is the audit actor of a migration that carries no caller id.
const migrateActorSystem = "system:migrate"

// migrateFaults are the fault injection points of the crash-window tests; nil in production.
var migrateFaults struct {
	// alterAfter edits the configuration read back inside the transaction, simulating a
	// migration that changed the effective configuration.
	alterAfter func(*config.Config)
	// afterCommit runs once the transaction committed, before the files are replaced.
	afterCommit func() error
	// beforeRename runs ahead of the rename of file i.
	beforeRename func(i int, target string) error
}

type migrateRefusal struct{ msg string }

func (e *migrateRefusal) Error() string { return "config migrate refused: " + e.msg }
func (e *migrateRefusal) Unwrap() error { return config.ErrMigrateRefused }

func migrateRefuse(format string, args ...any) error {
	return &migrateRefusal{msg: fmt.Sprintf(format, args...)}
}

// movedCaller is a file caller the migration moves into auth_callers.
type movedCaller struct {
	row  jobstore.StoredCaller
	hash string
}

// migrationPlan is everything MigrateConfig decided before it writes anything.
type migrationPlan struct {
	res     config.MigrateResult
	path    string
	storeID string
	// dbEntries are the entries stored in the database.
	dbEntries []config.Entry
	moved     []movedCaller
	writes    []config.FileWrite
	// before is the configuration the deployment runs with now (the comparison target).
	before *config.Config
	// existingRows are the stored callers the database already holds.
	existingRows []jobstore.StoredCaller
}

// MigrateConfig runs `gofer config migrate` (or its dry run) on the server.
func (c *Core) MigrateConfig(opts config.MigrateOptions) (config.MigrateResult, error) {
	c.updateMu.Lock()
	res, err := c.migrateLocked(opts)
	c.updateMu.Unlock()
	if err == nil && !opts.DryRun {
		c.flushPush()
	}
	return res, err
}

func (c *Core) migrateLocked(opts config.MigrateOptions) (config.MigrateResult, error) {
	if c.Store == nil {
		return config.MigrateResult{}, errNoConfigStore
	}
	if c.snap.Load().Cfg.HasStoreMarker() {
		return config.MigrateResult{}, migrateRefuse("this deployment already keeps its configuration in the database (the file carries a config_store marker)")
	}
	path, err := c.resolveCfgPath()
	if err != nil {
		return config.MigrateResult{}, err
	}
	plan, err := c.planMigration(path, opts)
	if err != nil {
		return config.MigrateResult{}, err
	}
	res := plan.res
	res.DryRun = opts.DryRun
	if opts.DryRun {
		return res, nil
	}
	if len(res.Blockers) > 0 {
		return res, migrateRefuse("%s", strings.Join(res.Blockers, "; "))
	}
	return c.applyMigration(plan, opts)
}

// planMigration reads the configuration FILE as it is on disk, decides the destination of
// every entry and caller, renders the rewritten files in memory and verifies the result.
func (c *Core) planMigration(path string, opts config.MigrateOptions) (*migrationPlan, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(abs); err != nil {
		return nil, migrateRefuse("no configuration file at %s to migrate", abs)
	}
	fileCfg, _, err := config.Load(abs)
	if err != nil {
		return nil, migrateRefuse("the configuration file does not load: %v", err)
	}
	if fileCfg.HasStoreMarker() {
		return nil, migrateRefuse("%s already carries a config_store marker (in the file or one of its includes)", abs)
	}
	rows, err := c.Store.ListStoredCallers()
	if err != nil {
		return nil, fmt.Errorf("read stored callers: %w", err)
	}
	storeID, hasID, err := c.Store.ConfigStoreID()
	if err != nil {
		return nil, err
	}
	p := &migrationPlan{path: abs, existingRows: rows, storeID: storeID}
	p.res.Entries, p.res.Users = []config.MigrateEntry{}, []config.MigrateUser{}
	if hasID {
		p.res.StoreID = storeID
	} else {
		p.storeID = jobstore.NewStoreID()
	}

	root, err := planRootAdmin(fileCfg, opts, p)
	if err != nil {
		return nil, err
	}
	if root != "" {
		promoteRoot(fileCfg, root)
	}
	planCallers(fileCfg, p)
	planEntries(fileCfg, p)
	if err := c.checkCapabilityGrants(fileCfg, p); err != nil {
		return nil, err
	}

	// The before side: the configuration the file gives now, with the stored users, the
	// chain the reload runs (overlays, stored callers).
	if p.before, err = loadEffective(abs, os.ReadFile, nil, rows); err != nil {
		return nil, migrateRefuse("the current configuration does not load: %v", err)
	}
	if root != "" {
		promoteRoot(p.before, root)
	}

	if err := p.render(fileCfg, root); err != nil {
		return nil, err
	}
	if len(p.res.Blockers) == 0 {
		after, err := loadEffective(abs, p.readThrough(), p.entryInputs(), p.rowsAfter(nil))
		if err != nil {
			return nil, fmt.Errorf("%w: the migrated configuration does not load: %v", config.ErrMigrateMismatch, err)
		}
		if diffs := p.compare(after, false); len(diffs) > 0 {
			return nil, fmt.Errorf("%w: %s", config.ErrMigrateMismatch, strings.Join(diffs, "; "))
		}
		p.res.Verified = true
	}
	p.res.Notes = append(p.res.Notes,
		"the .bak files hold plaintext tokens: keep them safe, or destroy them once the migration is confirmed",
		"a user whose token came from token_env now has its token stored as a hash: changing the environment variable no longer rotates it (use `gofer auth caller rotate`)",
		"to roll back to an earlier version, restore the pre-migration backup of the file(s) first; users created after the migration need new tokens after a rollback")
	return p, nil
}

// planRootAdmin applies the root-administrator precondition and returns the caller id that
// is promoted ("" when the deployment already has a root).
func planRootAdmin(fileCfg *config.Config, opts config.MigrateOptions, p *migrationPlan) (string, error) {
	sc := &fileCfg.Server
	want := strings.TrimSpace(opts.RootAdmin)
	if sc.HasRootAdmin() {
		if want == "" {
			return "", nil
		}
		roots := sc.RootAdminCallers()
		if slices.Contains(roots, want) || (len(roots) == 0 && want == authz.DefaultCallerID) {
			return "", nil
		}
		return "", migrateRefuse("root_admin %q is not a root administrator of this deployment (it has: %s)", want, rootsText(roots))
	}
	if want == "" {
		p.res.Blockers = append(p.res.Blockers, "the deployment has no root administrator: name the file caller that becomes it (root_admin / --root-admin <id>)")
		return "", nil
	}
	for _, cc := range sc.Callers {
		if cc.ID == want {
			p.res.Notes = append(p.res.Notes, fmt.Sprintf("caller %q becomes the root administrator (can_admin: true in the file)", want))
			return want, nil
		}
	}
	return "", migrateRefuse("root_admin %q is not a caller declared in the configuration file", want)
}

func rootsText(roots []string) string {
	if len(roots) == 0 {
		return "none"
	}
	return strings.Join(roots, ", ")
}

func promoteRoot(cfg *config.Config, id string) {
	for i := range cfg.Server.Callers {
		if cfg.Server.Callers[i].ID == id {
			cfg.Server.Callers[i].CanAdmin = true
		}
	}
}

// callerToken resolves a file caller's token the way the server authenticates with it.
func callerToken(cc config.CallerConfig) string {
	tok := cc.Token
	if tok == "" && cc.TokenEnv != "" {
		tok = os.Getenv(cc.TokenEnv)
	}
	return tok
}

func tokenHash(tok string) string {
	sum := sha256.Sum256([]byte(tok))
	return hex.EncodeToString(sum[:])
}

// planCallers decides where each file caller goes and reports duplicate and weak tokens.
func planCallers(fileCfg *config.Config, p *migrationPlan) {
	byHash := map[string][]string{}
	note := func(id, tok string) {
		if tok == "" {
			return
		}
		h := tokenHash(tok)
		byHash[h] = append(byHash[h], id)
		if why := config.WeakTokenReason(tok); why != "" {
			p.res.WeakTokens = append(p.res.WeakTokens, config.MigrateWeakToken{ID: id, Reason: why})
		}
	}
	sc := fileCfg.Server
	serverTok := sc.Token
	if serverTok == "" && sc.TokenEnv != "" {
		serverTok = os.Getenv(sc.TokenEnv)
	}
	note("server.token", serverTok)
	for _, cc := range sc.Callers {
		note(cc.ID, callerToken(cc))
	}
	for _, ids := range byHash {
		if len(ids) > 1 {
			p.res.DuplicateTokens = append(p.res.DuplicateTokens, ids)
		}
	}
	slices.SortFunc(p.res.DuplicateTokens, func(a, b []string) int { return strings.Compare(a[0], b[0]) })

	dup := map[string]bool{}
	for _, ids := range p.res.DuplicateTokens {
		for _, id := range ids {
			dup[id] = true
		}
	}
	for _, cc := range sc.Callers {
		mc, reason := stayOrMove(cc, p)
		if mc == nil {
			p.res.Users = append(p.res.Users, config.MigrateUser{ID: cc.ID, Dest: "file", Reason: reason})
			continue
		}
		if dup[cc.ID] {
			p.res.Blockers = append(p.res.Blockers, fmt.Sprintf("caller %q shares its token with another identity: moving it would change which one a request authenticates as; give each a distinct token first", cc.ID))
		}
		p.res.Users = append(p.res.Users, config.MigrateUser{ID: cc.ID, Dest: "db", Reason: "moves to auth_callers (token stored as a hash)"})
		p.moved = append(p.moved, *mc)
	}
}

// stayOrMove returns the stored form of cc, or the reason it stays in the file.
func stayOrMove(cc config.CallerConfig, p *migrationPlan) (*movedCaller, string) {
	if cc.CanAdmin {
		return nil, "root administrator: stays in the file"
	}
	if strings.TrimSpace(cc.ID) == "" {
		return nil, "no id: stays in the file"
	}
	if err := config.ValidCallerID(cc.ID); err != nil {
		return nil, "stays in the file: " + err.Error()
	}
	if err := config.ValidCallerName(strings.TrimSpace(cc.Name)); err != nil {
		return nil, "stays in the file: " + err.Error()
	}
	tok := callerToken(cc)
	if tok == "" {
		if cc.TokenEnv != "" {
			return nil, fmt.Sprintf("stays in the file: the server process has no value for the environment variable %s", cc.TokenEnv)
		}
		return nil, "stays in the file: no token"
	}
	lim := config.CallerLimitsOf(cc.MaxConcurrentJobs, cc.RateLimit, cc.RateBurst)
	if err := config.ValidateCallerLimits(lim); err != nil {
		return nil, "stays in the file: " + err.Error()
	}
	ceilYAML := ""
	if cc.Ceiling != nil {
		var err error
		if ceilYAML, _, err = config.CanonicalCallerCeiling(cc.Ceiling); err != nil {
			return nil, "stays in the file: " + err.Error()
		}
	}
	limJSON, err := json.Marshal(lim)
	if err != nil {
		return nil, "stays in the file: " + err.Error()
	}
	hint := "…"
	if len(tok) >= 4 {
		hint += tok[len(tok)-4:]
	}
	h := tokenHash(tok)
	return &movedCaller{hash: h, row: jobstore.StoredCaller{
		ID: strings.TrimSpace(cc.ID), Name: strings.TrimSpace(cc.Name), TokenHash: h, TokenHint: hint,
		LimitsJSON: string(limJSON), CeilingYAML: ceilYAML,
	}}, ""
}

// planEntries decides where each database-owned entry goes: db-hot entries move; the
// restart-time and high-risk ones stay in the file in this stage.
func planEntries(fileCfg *config.Config, p *migrationPlan) {
	for _, e := range config.SplitForStore(fileCfg) {
		me := config.MigrateEntry{Path: e.Path, Dest: "file"}
		switch owner := config.EntryOwnerOf(e.Path); owner {
		case config.OwnerDBHot:
			if keys := config.EntryExecKeys(e.Path, e.ValueYAML); len(keys) > 0 {
				me.Reason = "stays in the file (a later release moves it to the database): sets high-risk field(s) " + strings.Join(keys, ", ")
				me.HighRisk = true
			} else {
				me.Dest, me.Reason = "db", "applies on reload"
			}
		case config.OwnerDBRestart:
			me.Reason = "stays in the file (a later release moves it to the database): read at process start"
		case config.OwnerDBExec:
			me.Reason = "stays in the file (a later release moves it to the database): high-risk entry"
			me.HighRisk = true
		default:
			me.Reason = "owner " + string(owner) + ": stays in the file"
		}
		if me.HighRisk {
			p.res.HighRisk = append(p.res.HighRisk, e.Path)
		}
		if me.Dest == "db" {
			p.dbEntries = append(p.dbEntries, e)
		}
		p.res.Entries = append(p.res.Entries, me)
	}
}

// checkCapabilityGrants refuses (as a blocker) a moving caller whose old capability bits are
// still what gives it a permission: a stored user has no bits, so the permission must
// already be a `caller:<id>` grant.
func (c *Core) checkCapabilityGrants(fileCfg *config.Config, p *migrationPlan) error {
	if len(p.moved) == 0 {
		return nil
	}
	d := authz.Derive(&fileCfg.Server, true)
	now := time.Now().Unix()
	for _, m := range p.moved {
		need := d.For(m.row.ID)
		if len(need) == 0 {
			continue
		}
		grants, err := c.Store.ListActiveAuthGrants(authz.SubjectOf(authz.SubjectCaller, m.row.ID))
		if err != nil {
			return err
		}
		var missing []string
		for _, perm := range need {
			ok := false
			for _, g := range grants {
				if (g.ExpiresAt == 0 || g.ExpiresAt > now) && authz.Match(g.Pattern, perm) {
					ok = true
					break
				}
			}
			if !ok {
				missing = append(missing, perm)
			}
		}
		if len(missing) > 0 {
			p.res.Blockers = append(p.res.Blockers, fmt.Sprintf(
				"caller %q relies on a capability bit (with its require_*_capability switch on) for %s: grant them to caller:%s first (a stored user has no capability bits)",
				m.row.ID, strings.Join(missing, ", "), m.row.ID))
		}
	}
	return nil
}

// render builds the rewritten files of the plan and fills the per-file summaries.
func (p *migrationPlan) render(fileCfg *config.Config, root string) error {
	next := fileCfg.Clone()
	var dbPaths, filePaths []string
	for k, src := range fileCfg.EntrySources() {
		if src == config.EntrySourceFile {
			filePaths = append(filePaths, k)
		}
	}
	for _, e := range p.dbEntries {
		dbPaths = append(dbPaths, e.Path)
	}
	for _, e := range p.res.Entries {
		if e.Dest == "file" {
			filePaths = append(filePaths, e.Path)
		}
	}
	filePaths = slices.DeleteFunc(filePaths, func(s string) bool { return slices.Contains(dbPaths, s) })
	moved := map[string]bool{}
	for _, m := range p.moved {
		moved[m.row.ID] = true
	}
	kept := make([]config.CallerConfig, 0, len(next.Server.Callers))
	for _, cc := range next.Server.Callers {
		if cc.ID != "" && moved[cc.ID] {
			continue
		}
		if root != "" && cc.ID == root {
			cc.CanAdmin = true
		}
		kept = append(kept, cc)
	}
	if len(kept) == 0 {
		kept = nil
	}
	next.Server.Callers = kept
	next.MarkMigration(dbPaths, filePaths, p.storeID)

	writes, err := config.PrepareSave(p.path, next)
	if err != nil {
		return fmt.Errorf("render the migrated configuration: %w", err)
	}
	mainIdx := slices.IndexFunc(writes, func(w config.FileWrite) bool { return filepath.Clean(w.Path) == filepath.Clean(p.path) })
	if mainIdx < 0 {
		orig, err := os.ReadFile(p.path)
		if err != nil {
			return err
		}
		writes = append(writes, config.FileWrite{Path: p.path, Data: orig})
		mainIdx = len(writes) - 1
	}
	writes[mainIdx].Data = appendStoreMarker(writes[mainIdx].Data, p.storeID)
	p.writes = writes
	for _, w := range writes {
		p.res.Files = append(p.res.Files, summarizeRewrite(w))
	}
	return nil
}

// appendStoreMarker adds the `config_store` marker as the last block of a document, in the
// document's own line ending.
func appendStoreMarker(data []byte, id string) []byte {
	eol := "\n"
	if bytes.Contains(data, []byte("\r\n")) {
		eol = "\r\n"
	}
	out := bytes.Clone(data)
	if len(out) > 0 && !bytes.HasSuffix(out, []byte("\n")) {
		out = append(out, eol...)
	}
	return append(out, []byte("config_store:"+eol+"  id: "+id+eol)...)
}

var topKeyRe = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_\-]*)\s*:`)

// topBlocks splits a document into its top-level blocks by key (the text between two
// top-level keys).
func topBlocks(data []byte) map[string]string {
	out := map[string]string{}
	cur := ""
	for _, ln := range strings.Split(string(data), "\n") {
		if m := topKeyRe.FindStringSubmatch(strings.TrimRight(ln, "\r")); m != nil {
			cur = m[1]
		}
		out[cur] += ln + "\n"
	}
	return out
}

// summarizeRewrite says what the rewrite of one file does and which comment lines it drops.
func summarizeRewrite(w config.FileWrite) config.MigrateFile {
	f := config.MigrateFile{Path: w.Path}
	orig, _ := os.ReadFile(w.Path)
	ob, nb := topBlocks(orig), topBlocks(w.Data)
	var changed []string
	for k, v := range ob {
		if k == "" {
			continue
		}
		if nv, ok := nb[k]; !ok {
			changed = append(changed, k+" (removed)")
		} else if nv != v {
			changed = append(changed, k+" (rewritten)")
		}
	}
	for k := range nb {
		if _, ok := ob[k]; !ok && k != "" {
			changed = append(changed, k+" (added)")
		}
	}
	slices.Sort(changed)
	f.Summary = fmt.Sprintf("%d → %d bytes; top-level keys: %s", len(orig), len(w.Data), strings.Join(changed, ", "))
	newLines := map[string]bool{}
	for _, ln := range strings.Split(string(w.Data), "\n") {
		newLines[strings.TrimSpace(ln)] = true
	}
	for _, ln := range strings.Split(string(orig), "\n") {
		t := strings.TrimSpace(ln)
		if strings.HasPrefix(t, "#") && !newLines[t] {
			f.LostComments = append(f.LostComments, t)
		}
	}
	return f
}

// readThrough reads the documents of the migrated configuration: the files the plan
// rewrites come from memory, every other file (an untouched include) from disk.
func (p *migrationPlan) readThrough() func(string) ([]byte, error) {
	mem := map[string][]byte{}
	for _, w := range p.writes {
		mem[filepath.Clean(w.Path)] = w.Data
	}
	return func(name string) ([]byte, error) {
		if b, ok := mem[filepath.Clean(name)]; ok {
			return b, nil
		}
		return os.ReadFile(name)
	}
}

func (p *migrationPlan) entryInputs() []config.Entry {
	out := make([]config.Entry, 0, len(p.dbEntries))
	return append(out, p.dbEntries...)
}

// rowsAfter is the stored caller list once the moved users are written (existing rows with
// the same id are replaced).
func (p *migrationPlan) rowsAfter(rows []jobstore.StoredCaller) []jobstore.StoredCaller {
	if rows == nil {
		rows = p.existingRows
	}
	out := slices.Clone(rows)
	for _, m := range p.moved {
		i := slices.IndexFunc(out, func(r jobstore.StoredCaller) bool { return r.ID == m.row.ID })
		if i >= 0 {
			r := m.row
			r.CreatedAt, r.CreatedBy = out[i].CreatedAt, out[i].CreatedBy
			out[i] = r
		} else {
			out = append(out, m.row)
		}
	}
	return out
}

// loadEffective runs the reload chain on a document set: load (merged when entries is not
// nil), project overlays, stored callers, validation.
func loadEffective(path string, read func(string) ([]byte, error), entries []config.Entry, rows []jobstore.StoredCaller) (*config.Config, error) {
	var cfg *config.Config
	var err error
	if entries == nil {
		cfg, _, err = config.Load(path)
	} else {
		cfg, err = config.LoadMergedWith(path, read, entries)
	}
	if err != nil {
		return nil, err
	}
	config.ApplyProjectOverlays(cfg)
	if _, err := config.ApplyStoredCallers(cfg, storedCallerInputs(rows)); err != nil {
		return nil, err
	}
	if err := config.Validate(cfg); err != nil {
		return nil, err
	}
	return cfg, nil
}

// compare lists what differs between the configuration the migration started from and the
// one read back. Values are never printed: only paths and identities.
func (p *migrationPlan) compare(after *config.Config, inTx bool) []string {
	if inTx && migrateFaults.alterAfter != nil {
		migrateFaults.alterAfter(after)
	}
	var diffs []string
	bt, err1 := effectiveTree(p.before)
	at, err2 := effectiveTree(after)
	if err1 != nil || err2 != nil {
		return []string{fmt.Sprintf("cannot render the configurations for comparison: %v %v", err1, err2)}
	}
	diffs = append(diffs, treeDiff("", bt, at)...)

	moved := map[string]movedCaller{}
	for _, m := range p.moved {
		moved[m.row.ID] = m
	}
	bc, ac := callersByID(p.before), callersByID(after)
	var ids []string
	for id := range bc {
		ids = append(ids, id)
	}
	for id := range ac {
		if _, ok := bc[id]; !ok {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	for _, id := range ids {
		b, bok := bc[id]
		a, aok := ac[id]
		switch {
		case !bok:
			diffs = append(diffs, "identity appeared: "+id)
		case !aok:
			diffs = append(diffs, "identity lost: "+id)
		default:
			diffs = append(diffs, callerDiff(b, a, moved[id].row.ID != "", moved[id].hash)...)
		}
	}
	bd, ad := authz.Derive(&p.before.Server, true), authz.Derive(&after.Server, true)
	if !slices.Equal(bd.Roots(), ad.Roots()) {
		diffs = append(diffs, "root administrators differ")
	}
	if !slices.Equal(bd.Users(), ad.Users()) {
		diffs = append(diffs, "permissions derived for users differ")
	}
	for _, id := range ids {
		if _, isMoved := moved[id]; isMoved {
			continue
		}
		if !slices.Equal(bd.For(id), ad.For(id)) {
			diffs = append(diffs, "permissions derived for caller "+id+" differ")
		}
	}
	return diffs
}

func callersByID(cfg *config.Config) map[string]config.CallerConfig {
	out := map[string]config.CallerConfig{}
	for _, cc := range cfg.Server.Callers {
		if cc.ID != "" {
			out[cc.ID] = cc
		}
	}
	return out
}

func callerDiff(b, a config.CallerConfig, moved bool, wantHash string) []string {
	var d []string
	field := func(name string, x, y any) {
		if !reflect.DeepEqual(x, y) {
			d = append(d, fmt.Sprintf("caller %s: %s differs", b.ID, name))
		}
	}
	field("name", b.Name, a.Name)
	field("disabled", b.Disabled, a.Disabled)
	field("can_admin", b.CanAdmin, a.CanAdmin)
	field("ceiling", b.Ceiling, a.Ceiling)
	field("max_concurrent_jobs", b.MaxConcurrentJobs, a.MaxConcurrentJobs)
	field("rate_limit", b.RateLimit, a.RateLimit)
	field("rate_burst", b.RateBurst, a.RateBurst)
	if moved {
		if a.TokenHash != wantHash {
			d = append(d, fmt.Sprintf("caller %s: the stored token hash is not the hash of the file token", b.ID))
		}
		return d
	}
	field("can_answer", b.CanAnswer, a.CanAnswer)
	field("can_attach", b.CanAttach, a.CanAttach)
	field("can_tunnel", b.CanTunnel, a.CanTunnel)
	return d
}

// effectiveTree renders a configuration as a plain tree without its callers (compared by
// identity, see compare).
func effectiveTree(cfg *config.Config) (map[string]any, error) {
	raw, err := yaml.Marshal(cfg)
	if err != nil {
		return nil, err
	}
	var tree map[string]any
	if err := yaml.Unmarshal(raw, &tree); err != nil {
		return nil, err
	}
	if srv, ok := tree["server"].(map[string]any); ok {
		delete(srv, "callers")
	}
	return tree, nil
}

// treeDiff lists the dotted paths whose values differ (never the values).
func treeDiff(prefix string, a, b any) []string {
	am, aok := a.(map[string]any)
	bm, bok := b.(map[string]any)
	if !aok || !bok {
		if reflect.DeepEqual(a, b) {
			return nil
		}
		return []string{"config differs at " + prefix}
	}
	keys := map[string]bool{}
	for k := range am {
		keys[k] = true
	}
	for k := range bm {
		keys[k] = true
	}
	var out []string
	for _, k := range sortedBoolKeys(keys) {
		p := k
		if prefix != "" {
			p = prefix + "." + k
		}
		av, aHas := am[k]
		bv, bHas := bm[k]
		if aHas != bHas {
			out = append(out, "config differs at "+p)
			continue
		}
		out = append(out, treeDiff(p, av, bv)...)
	}
	return out
}

func sortedBoolKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// applyMigration is the real run: backup, stage, one transaction, rename, reload.
func (c *Core) applyMigration(p *migrationPlan, opts config.MigrateOptions) (config.MigrateResult, error) {
	res := p.res
	res.StoreID = p.storeID
	actor := strings.TrimSpace(opts.Actor)
	if actor == "" {
		actor = migrateActorSystem
	}
	backups, err := backupFiles(p.writes)
	if err != nil {
		return res, err
	}
	res.Backups = backups
	for i := range res.Files {
		if i < len(backups) {
			res.Files[i].Backup = backups[i]
		}
	}
	staged, err := config.StageWrites(p.writes)
	if err != nil {
		return res, err
	}
	var mismatch []string
	err = c.Store.WithMigrationTx(func(tx jobstore.MigrationTx) error {
		if id, ok, err := tx.StoreID(); err != nil {
			return err
		} else if ok && id != p.storeID {
			return fmt.Errorf("the database store id changed during the migration (%s, expected %s)", id, p.storeID)
		}
		if _, err := tx.SetStoreID(p.storeID); err != nil {
			return err
		}
		if err := writeMigratedEntries(tx.Config(), actor, p.dbEntries); err != nil {
			return err
		}
		if err := writeMigratedUsers(tx.Callers(), actor, p.moved); err != nil {
			return err
		}
		if err := tx.Config().InsertConfigAudit(jobstore.ConfigAuditEntry{
			Actor: actor, Path: "config.migrate",
			AfterMasked: fmt.Sprintf("entries=%d users=%d store_id=%s", len(p.dbEntries), len(p.moved), p.storeID),
		}); err != nil {
			return err
		}
		// Read back what the transaction wrote and check it against the starting point.
		entries, err := tx.Config().ListConfigEntries()
		if err != nil {
			return err
		}
		rows, err := tx.Callers().ListStoredCallers()
		if err != nil {
			return err
		}
		after, err := loadEffective(p.path, p.readThrough(), entryInputs(entries), rows)
		if err != nil {
			mismatch = []string{"the migrated configuration does not load: " + err.Error()}
			return fmt.Errorf("%w: %s", config.ErrMigrateMismatch, mismatch[0])
		}
		if mismatch = p.compare(after, true); len(mismatch) > 0 {
			return fmt.Errorf("%w: %s", config.ErrMigrateMismatch, strings.Join(mismatch, "; "))
		}
		return nil
	})
	if err != nil {
		staged.Discard()
		return res, err
	}
	res.Verified = true
	if migrateFaults.afterCommit != nil {
		if err := migrateFaults.afterCommit(); err != nil {
			staged.Discard()
			return res, err
		}
	}
	if err := staged.Commit(migrateFaults.beforeRename); err != nil {
		return res, fmt.Errorf("the database was written but the configuration file was not replaced (the deployment is still in file mode; run the migration again): %w", err)
	}
	if err := c.reloadMigratedLocked(p.path); err != nil {
		return res, fmt.Errorf("migrated, but publishing the new configuration failed (restart the server): %w", err)
	}
	return res, nil
}

// writeMigratedEntries makes config_entries hold exactly the migrated entries: a row left by
// an earlier, interrupted run that the file no longer backs is removed, because from the
// marker on every row is live.
func writeMigratedEntries(tx jobstore.ConfigTx, actor string, entries []config.Entry) error {
	want := map[string]bool{}
	for _, e := range entries {
		want[e.Path] = true
	}
	existing, err := tx.ListConfigEntries()
	if err != nil {
		return err
	}
	for _, row := range existing {
		if want[row.Path] {
			continue
		}
		if err := writeStoredEntry(tx, actor, config.EntryChange{Path: row.Path}); err != nil {
			return err
		}
	}
	for _, e := range entries {
		if err := writeStoredEntry(tx, actor, config.EntryChange{Path: e.Path, After: e.ValueYAML}); err != nil {
			return err
		}
	}
	return nil
}

// writeMigratedUsers inserts the moved users; a row of the same id left by an earlier run
// (or retired when the file took the id over) is rewritten and made active again.
func writeMigratedUsers(tx jobstore.CallerTx, actor string, moved []movedCaller) error {
	for _, m := range moved {
		now := tx.Now()
		row := m.row
		row.CreatedBy, row.CreatedAt, row.UpdatedAt = actor, now, now
		before := ""
		prev, ok, err := tx.GetCaller(row.ID)
		if err != nil {
			return err
		}
		if ok {
			before = callerRowAuditValue(prev)
			row.CreatedBy, row.CreatedAt = prev.CreatedBy, prev.CreatedAt
			row.RotatedAt = prev.RotatedAt
			if err := tx.UpdateCallerTx(row); err != nil {
				return err
			}
		} else if err := tx.InsertCallerTx(row); err != nil {
			return err
		}
		if err := tx.InsertConfigAudit(jobstore.ConfigAuditEntry{
			At: now, Actor: actor, Path: callerAuditPath + row.ID,
			BeforeMasked: before, AfterMasked: callerRowAuditValue(row),
		}); err != nil {
			return err
		}
	}
	return nil
}

// backupFiles copies each file the migration replaces to <name>.pre-migrate-<time>.bak beside
// it (permissions 0600: the copy holds plaintext tokens) and returns the copies in the order
// of writes. A file that does not exist yet has nothing to back up (empty entry).
func backupFiles(writes []config.FileWrite) ([]string, error) {
	stamp := time.Now().Format("20060102-150405")
	out := make([]string, 0, len(writes))
	for _, w := range writes {
		target, err := resolveWriteTarget(w.Path)
		if err != nil {
			return nil, err
		}
		old, err := os.ReadFile(target)
		if errors.Is(err, os.ErrNotExist) {
			out = append(out, "")
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("back up %s: %w", target, err)
		}
		bak, err := writeBackup(target, stamp, old)
		if err != nil {
			return nil, err
		}
		out = append(out, bak)
	}
	return out, nil
}

func writeBackup(target, stamp string, data []byte) (string, error) {
	for n := 0; n < 100; n++ {
		name := target + ".pre-migrate-" + stamp
		if n > 0 {
			name += fmt.Sprintf("-%d", n)
		}
		name += ".bak"
		f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return "", fmt.Errorf("back up %s: %w", target, err)
		}
		// The copy holds plaintext tokens: restrict it before anything is written (the open
		// handle keeps its access). A failure stops the migration.
		if err := privfile.Secure(name, privfile.Read); err != nil {
			_ = f.Close()
			_ = os.Remove(name)
			return "", fmt.Errorf("back up %s: %w", target, err)
		}
		_, werr := f.Write(data)
		if werr == nil {
			werr = f.Sync()
		}
		if cerr := f.Close(); werr == nil {
			werr = cerr
		}
		if werr != nil {
			_ = os.Remove(name)
			return "", fmt.Errorf("back up %s: %w", target, werr)
		}
		return name, nil
	}
	return "", fmt.Errorf("back up %s: no free backup name", target)
}

// reloadMigratedLocked publishes the generation read from the migrated files and database
// (the reload path of a marked configuration), with updateMu already held.
func (c *Core) reloadMigratedLocked(path string) error {
	newCfg, _, err := config.Load(path)
	if err != nil {
		return err
	}
	if newCfg.HasStoreMarker() {
		if newCfg, err = c.mergeStoredEntries(path, newCfg); err != nil {
			return err
		}
	}
	config.ApplyProjectOverlays(newCfg)
	if err := MergeStoredCallers(newCfg, c.Store, CallerMergeServer); err != nil {
		return err
	}
	c.reloadLocked(newCfg)
	return nil
}

// ExportConfig renders the merged configuration the server runs with (file entries, stored
// entries and users; never a token hash). Secrets are masked unless includeSecrets.
func (c *Core) ExportConfig(includeSecrets bool) ([]byte, error) {
	return config.ExportYAML(c.snap.Load().Cfg, includeSecrets)
}

// ExportOffline is `gofer config export --offline`: with the database lock held (so no
// server is running on it) the configuration file is merged with the database read-only and
// rendered like ExportConfig. The caller can read the database file anyway, so
// includeSecrets needs no further permission here.
func ExportOffline(cfgPath string, includeSecrets bool) ([]byte, error) {
	cfg, resolved, err := config.Load(cfgPath)
	if err != nil {
		return nil, err
	}
	dbPath, err := cfg.ResolveDBPathChecked()
	if err != nil {
		return nil, err
	}
	lock, err := LockOffline(dbPath)
	if err != nil {
		return nil, err
	}
	defer func() { _ = lock.Release() }()
	merged, err := ReadOnlyMerge(cfg, resolved)
	if err != nil {
		return nil, err
	}
	return config.ExportYAML(merged, includeSecrets)
}
