package config

import (
	"bytes"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"

	yaml "github.com/goccy/go-yaml"
)

// Configuration entries stored in the database (配置入库 P2 T3, design
// docs/design/2026-11-03-config-into-db-design.md §总体方案 / §架构).
//
// An Entry is one config_entries row as the config layer sees it (the jobstore row,
// restated here so config needs no jobstore import — G022). Its Path names WHAT the
// entry is, its ValueYAML holds the YAML text of the value at that path:
//
//	agents.claude         → the body of one agent  (`command: claude` …)
//	server.notification   → the whole server.notification block
//	server.language       → a scalar (`zh`)
//
// ApplyEntries layers the stored entries over the decoded configuration FILE, and the file
// wins: an entry the file also declares keeps the file's value and the stored one is
// recorded as shadowed. SplitForStore is the reverse projection (the authored model → the
// entries worth storing).

// Entry is one stored configuration entry.
type Entry struct {
	// Path is the dotted entry path (see entryWholePaths / entryMapParents).
	Path string
	// ValueYAML is the YAML text of the value at Path.
	ValueYAML string
}

// EntrySource says where an entry's effective value came from.
type EntrySource string

const (
	// EntrySourceFile: the configuration file declares the entry (and nothing stored shadows it).
	EntrySourceFile EntrySource = "file"
	// EntrySourceDB: the effective value was read from the database.
	EntrySourceDB EntrySource = "db"
	// EntrySourceShadowed: both declare the entry; the file value is effective and the stored
	// one is dormant (it comes back if the file entry is removed, which is why the console
	// offers to clean it up).
	EntrySourceShadowed EntrySource = "shadowed"
)

// entryWholePaths is the entry granularity for entries stored as ONE unit: a top-level
// section, or one `server.<field>` (the server block is split field by field, because its
// fields have different owners). The path IS the entry path.
//
// Together with entryMapParents it is the constant table design §「条目仍按整条归属」
// asks for; TestEntryGranularityCoversPlacement keeps it in step with field_placement.go
// (every database-owned row of depth <= 2 is an entry or a map parent).
var entryWholePaths = []string{
	// top-level sections
	"leader", "wakeup", "session", "work", "steward", "memory", "mail", "guest", "schedule", "pty", "http_proxy",
	// server.<field>
	"server.notification", "server.audit_retention_days", "server.inbox", "server.retry",
	"server.skills", "server.mcp", "server.skill_limits", "server.rules", "server.rules_max_bytes",
	"server.runner_probe", "server.comment_trigger", "server.dir_lock", "server.dir_lock_max_wait_sec",
	"server.dir_lock_allow_unbounded_wait", "server.agent_health", "server.job_env_denylist",
	"server.tunnel", "server.language", "server.read_dir_allow", "server.max_job_timeout_sec",
	"server.auto_resume_max", "server.stall_timeout_sec", "server.worker_enrollment",
	"server.hold", "server.attachments", "server.session_messaging", "server.governance",
	"server.metrics", "server.web_base_url", "server.job_recover_window_sec", "server.policy_repush",
	"server.agent_fallback", "server.push", "server.xfer", "server.preview", "server.delivery_check",
	"server.background_agents", "server.worker_queue_max_wait_sec", "server.health",
	"server.event_hooks", "server.decision_hooks", "server.triggers", "server.update",
}

// entryMapParents are the map-valued sections stored one KEY per entry: the entry path is
// `<parent>.<key>` (the key may itself contain dots, e.g. a pricing model name).
var entryMapParents = []string{
	"agents", "projects", "runners", "roles", "mcp_servers", "pricing", "server.workers",
}

// EntryWholePaths returns the whole-entry paths (a copy).
func EntryWholePaths() []string { return slices.Clone(entryWholePaths) }

// EntryMapParents returns the map-valued sections stored one key per entry (a copy).
func EntryMapParents() []string { return slices.Clone(entryMapParents) }

// entryRef is a parsed entry path.
type entryRef struct {
	path string
	// segs navigates from Config to the entry (whole) or to the map (map entry).
	segs []string
	// key is the map key of a map entry ("" for a whole entry).
	key string
	// isMap reports a map entry.
	isMap bool
}

// normalized is the spelling the placement table uses (`projects.*` for a map entry).
func (r entryRef) normalized() string {
	if r.isMap {
		return strings.Join(r.segs, ".") + ".*"
	}
	return r.path
}

// parseEntryPath resolves a path against the granularity table.
func parseEntryPath(path string) (entryRef, error) {
	if slices.Contains(entryWholePaths, path) {
		return entryRef{path: path, segs: strings.Split(path, ".")}, nil
	}
	for _, parent := range entryMapParents {
		if key, ok := strings.CutPrefix(path, parent+"."); ok && key != "" {
			return entryRef{path: path, segs: strings.Split(parent, "."), key: key, isMap: true}, nil
		}
	}
	return entryRef{}, fmt.Errorf("%q is not a configuration entry path", path)
}

// entryOwnedByDB reports whether the placement table puts the entry's value in the database.
func entryOwnedByDB(ref entryRef) bool {
	fp, _, ok := FieldPlacementFor(ref.path)
	if !ok {
		return false
	}
	switch fp.Owner {
	case OwnerDBHot, OwnerDBRestart, OwnerDBExec:
		return true
	}
	return false
}

// fileOnlyChildren lists the direct child keys of an entry that are read only from the
// file (field placement exception file-only): with the entry in the database those keys
// still come from the file.
func fileOnlyChildren(ref entryRef) []string {
	prefix := ref.normalized() + "."
	var out []string
	for p, fp := range fieldPlacements {
		if fp.Exception != ExceptionFileOnly {
			continue
		}
		if rest, ok := strings.CutPrefix(p, prefix); ok && rest != "" && !strings.Contains(rest, ".") {
			out = append(out, rest)
		}
	}
	slices.Sort(out)
	return out
}

// ---- reflection helpers ----------------------------------------------------------------

var (
	entryTypeMu         sync.Mutex
	yamlFieldIndexCache = map[reflect.Type]map[string]int{}
)

func init() { yamlFieldIndexCache[reflect.TypeOf(Config{})] = topFieldIndex }

// yamlFieldIndex maps a struct type's yaml key to its field index. It is only called with
// the (fixed, package-level) config struct types, from goroutines started after init: the
// cache is filled lazily for the nested types on first use under entryTypeMu.
func yamlFieldIndex(t reflect.Type) map[string]int {
	entryTypeMu.Lock()
	defer entryTypeMu.Unlock()
	if m, ok := yamlFieldIndexCache[t]; ok {
		return m
	}
	out := make(map[string]int, t.NumField())
	for i := range t.NumField() {
		f := t.Field(i)
		if f.PkgPath != "" {
			continue
		}
		name, _, _ := strings.Cut(f.Tag.Get("yaml"), ",")
		if name != "" && name != "-" {
			out[name] = i
		}
	}
	yamlFieldIndexCache[t] = out
	return out
}

// entryField returns the struct field of v (a struct value) carrying the yaml key name.
func entryField(v reflect.Value, name string) (reflect.Value, bool) {
	if v.Kind() != reflect.Struct {
		return reflect.Value{}, false
	}
	idx, ok := yamlFieldIndex(v.Type())[name]
	if !ok {
		return reflect.Value{}, false
	}
	return v.Field(idx), true
}

// entryNavigate follows segs from the Config struct value root.
func entryNavigate(root reflect.Value, segs []string) (reflect.Value, bool) {
	v := root
	for _, seg := range segs {
		f, ok := entryField(v, seg)
		if !ok {
			return reflect.Value{}, false
		}
		v = f
	}
	return v, true
}

// ---- decode ----------------------------------------------------------------------------

// entryDocument renders an entry as a one-entry configuration document, so the entry is
// decoded by the very same typed decode (and the same removed-key probe) a file goes
// through. The value text is indented, not re-marshalled, so its spelling is kept.
func entryDocument(ref entryRef, valueYAML string) ([]byte, error) {
	var probe any
	if err := yaml.Unmarshal([]byte(valueYAML), &probe); err != nil {
		return nil, fmt.Errorf("value is not valid YAML: %w", err)
	}
	if probe == nil {
		return nil, errors.New("value is empty")
	}
	levels := slices.Clone(ref.segs)
	if ref.isMap {
		levels = append(levels, ref.key)
	}
	var b strings.Builder
	for i, name := range levels {
		b.WriteString(strings.Repeat("  ", i))
		last := i == len(levels)-1
		b.WriteString(yamlKey(name))
		b.WriteString(":")
		if !last {
			b.WriteString("\n")
			continue
		}
		switch probe.(type) {
		case map[string]any, []any:
			b.WriteString("\n")
			pad := strings.Repeat("  ", i+1)
			for _, line := range strings.Split(strings.TrimRight(valueYAML, "\r\n"), "\n") {
				if strings.TrimSpace(line) == "" {
					b.WriteString("\n")
					continue
				}
				b.WriteString(pad + strings.TrimRight(line, "\r") + "\n")
			}
		default:
			b.WriteString(" " + scalarYAML(probe) + "\n")
		}
	}
	return []byte(b.String()), nil
}

// yamlKey quotes a mapping key when it is not a plain word.
func yamlKey(k string) string {
	for _, r := range k {
		if !(r == '_' || r == '-' || r == '.' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z') {
			return strconv.Quote(k)
		}
	}
	if k == "" || k == "true" || k == "false" || k == "null" || k == "~" || strings.ContainsAny(k[:1], "-.0123456789") {
		return strconv.Quote(k)
	}
	return k
}

// scalarYAML renders a decoded scalar on one line (a double-quoted string is valid YAML
// for any text, so a string never needs the multi-line forms).
func scalarYAML(v any) string {
	if s, ok := v.(string); ok {
		return strconv.Quote(s)
	}
	out, err := yaml.Marshal(v)
	if err != nil {
		return strconv.Quote(fmt.Sprint(v))
	}
	return strings.TrimSpace(string(out))
}

// decodeEntry decodes one entry into a fresh Config holding just that entry.
func decodeEntry(ref entryRef, e Entry) (*Config, error) {
	doc, err := entryDocument(ref, e.ValueYAML)
	if err != nil {
		return nil, err
	}
	if err := RejectRemovedKeys(doc); err != nil {
		return nil, err
	}
	part := &Config{}
	if err := yaml.UnmarshalWithOptions(doc, part, yaml.Strict()); err != nil {
		return nil, fmt.Errorf("decode: %w", err)
	}
	return part, nil
}

// ---- ApplyEntries ----------------------------------------------------------------------

// ApplyEntries layers the stored entries over cfg (the decoded file, before defaults).
//
// File first: an entry the file declares keeps the file's value; the stored value is only
// recorded as shadowed. An entry that is not in the file takes the stored value, except for
// the file-only fields of that entry (field placement exception): those keep what the file
// says (nothing when the file has no such field) and a stored value for them is ignored
// with a load warning. Every entry is decoded with the file's own typed decode, strictly,
// and an invalid one fails the whole call with its path (the server must not start on a
// half-applied configuration): all invalid entries are reported together.
//
// cfg is mutated; the origin of every entry is recorded and read back through EntrySource.
func ApplyEntries(cfg *Config, entries []Entry) error {
	if cfg == nil || len(entries) == 0 {
		return nil
	}
	sorted := slices.Clone(entries)
	slices.SortStableFunc(sorted, func(a, b Entry) int { return strings.Compare(a.Path, b.Path) })
	var errs []error
	seen := make(map[string]bool, len(sorted))
	for _, e := range sorted {
		if seen[e.Path] {
			errs = append(errs, fmt.Errorf("config entry %q: stored twice", e.Path))
			continue
		}
		seen[e.Path] = true
		if err := cfg.applyEntry(e); err != nil {
			errs = append(errs, fmt.Errorf("config entry %q: %w", e.Path, err))
		}
	}
	return errors.Join(errs...)
}

func (c *Config) applyEntry(e Entry) error {
	ref, err := parseEntryPath(e.Path)
	if err != nil {
		return err
	}
	if !entryOwnedByDB(ref) {
		return errors.New("this path is not stored in the database (the configuration file owns it)")
	}
	part, err := decodeEntry(ref, e)
	if err != nil {
		return err
	}
	if c.entrySources == nil {
		c.entrySources = map[string]EntrySource{}
	}
	if c.entrySources[ref.path] == EntrySourceFile {
		c.entrySources[ref.path] = EntrySourceShadowed
		c.loadWarnings = append(c.loadWarnings, fmt.Sprintf(
			"config entry %q is also declared in the configuration file: the file value is used and the stored one is shadowed", ref.path))
		return nil
	}
	if err := c.setEntryFromPart(ref, part); err != nil {
		return err
	}
	// A stored worker entry written before token hashing still holds a plaintext token:
	// keep only its hash in memory (the persistent rewrite is core's startup migration).
	if ref.isMap && ref.normalized() == "server.workers.*" {
		if w, ok := c.Server.Workers[ref.key]; ok {
			c.Server.Workers[ref.key] = w.HashedForStore()
		}
	}
	c.entrySources[ref.path] = EntrySourceDB
	return nil
}

// setEntryFromPart copies the decoded entry from part into c, keeping the file-only fields.
func (c *Config) setEntryFromPart(ref entryRef, part *Config) error {
	dst := reflect.ValueOf(c).Elem()
	src := reflect.ValueOf(part).Elem()
	var curEntry, newEntry reflect.Value
	var dstMap reflect.Value
	var key reflect.Value
	if ref.isMap {
		var ok bool
		if dstMap, ok = entryNavigate(dst, ref.segs); !ok {
			return fmt.Errorf("no such section %q", strings.Join(ref.segs, "."))
		}
		srcMap, _ := entryNavigate(src, ref.segs)
		key = reflect.ValueOf(ref.key)
		decoded := srcMap.MapIndex(key)
		if !decoded.IsValid() {
			return errors.New("the value decoded to nothing")
		}
		newEntry = reflect.New(decoded.Type()).Elem()
		newEntry.Set(decoded)
		if cur := dstMap.MapIndex(key); cur.IsValid() {
			curEntry = reflect.New(cur.Type()).Elem()
			curEntry.Set(cur)
		}
	} else {
		target, ok := entryNavigate(dst, ref.segs)
		if !ok {
			return fmt.Errorf("no such field %q", ref.path)
		}
		srcVal, _ := entryNavigate(src, ref.segs)
		newEntry = reflect.New(srcVal.Type()).Elem()
		newEntry.Set(srcVal)
		curEntry = reflect.New(target.Type()).Elem()
		curEntry.Set(target)
	}
	for _, child := range fileOnlyChildren(ref) {
		f, ok := entryField(newEntry, child)
		if !ok {
			continue
		}
		if !f.IsZero() {
			c.loadWarnings = append(c.loadWarnings, fmt.Sprintf(
				"config entry %q: %s is read from the configuration file only; the stored value is ignored", ref.path, child))
		}
		f.Set(reflect.Zero(f.Type()))
		if curEntry.IsValid() {
			if cf, ok := entryField(curEntry, child); ok {
				f.Set(cf)
			}
		}
	}
	if ref.isMap {
		if dstMap.IsNil() {
			dstMap.Set(reflect.MakeMap(dstMap.Type()))
		}
		dstMap.SetMapIndex(key, newEntry)
		return nil
	}
	target, _ := entryNavigate(dst, ref.segs)
	target.Set(newEntry)
	return nil
}

// ---- sources ---------------------------------------------------------------------------

// EntrySource reports where the entry's effective value came from ("" for a path the
// configuration does not know). Only the entries a file declares or the database supplied
// are known; defaults and runtime injections have no source.
func (c *Config) EntrySource(path string) EntrySource {
	if c == nil {
		return ""
	}
	return c.entrySources[path]
}

// EntrySources returns a copy of the entry → source map.
func (c *Config) EntrySources() map[string]EntrySource {
	if c == nil || len(c.entrySources) == 0 {
		return nil
	}
	out := make(map[string]EntrySource, len(c.entrySources))
	for k, v := range c.entrySources {
		out[k] = v
	}
	return out
}

// StoreMarkerID returns the id written in the `config_store` marker and whether the marker
// is present. The id is whatever the document says (a non-string is rendered as text), so
// the caller can reject a value that is not a uuid.
func (c *Config) StoreMarkerID() (string, bool) {
	if c == nil || !c.HasStoreMarker() {
		return "", false
	}
	return c.storeMarkerID, true
}

// recordFileEntries notes which entries the decoded file(s) declare, and the store marker
// id. raws are the raw documents of the main file and its include fragments.
//
// An entry whose file text holds ONLY file-only fields (e.g. `server.metrics` with just a
// `token`) does not count as declared: such a stub exists to feed the file-only fields of
// an entry that lives in the database.
func (c *Config) recordFileEntries(raws ...[]byte) {
	src := map[string]EntrySource{}
	for _, raw := range raws {
		var doc map[string]any
		if err := yaml.Unmarshal(raw, &doc); err != nil {
			continue
		}
		if m, ok := doc["config_store"].(map[string]any); ok {
			if id, ok := m["id"]; ok {
				c.storeMarkerID = fmt.Sprint(id)
			}
		}
		for _, p := range entryWholePaths {
			if v, ok := docEntryValue(doc, strings.Split(p, ".")); ok && entryDeclared(entryRef{path: p, segs: strings.Split(p, ".")}, v) {
				src[p] = EntrySourceFile
			}
		}
		for _, parent := range entryMapParents {
			m, ok := docEntryValue(doc, strings.Split(parent, "."))
			sub, isMap := m.(map[string]any)
			if !ok || !isMap {
				continue
			}
			ref := entryRef{segs: strings.Split(parent, "."), isMap: true}
			for k, v := range sub {
				ref.path = parent + "." + k
				if entryDeclared(ref, v) {
					src[ref.path] = EntrySourceFile
				}
			}
		}
	}
	if len(src) > 0 {
		c.entrySources = src
	}
}

// docEntryValue reads the value at segs from a decoded plain-map document.
func docEntryValue(doc map[string]any, segs []string) (any, bool) {
	var cur any = doc
	for _, s := range segs {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		cur, ok = m[s]
		if !ok {
			return nil, false
		}
	}
	return cur, true
}

// entryDeclared reports whether a file value counts as the entry being declared (see
// recordFileEntries).
func entryDeclared(ref entryRef, v any) bool {
	m, ok := v.(map[string]any)
	if !ok || len(m) == 0 {
		return true
	}
	only := fileOnlyChildren(ref)
	if len(only) == 0 {
		return true
	}
	for k := range m {
		if !slices.Contains(only, k) {
			return true
		}
	}
	return false
}

// ---- SplitForStore ---------------------------------------------------------------------

// SplitForStore projects cfg onto the entries that belong in the database: it takes the
// AUTHORED model (what the operator wrote — defaults, project overlays, serve flag
// overrides, detected agent templates and the built-in default project are removed, exactly
// as a save to the file does), keeps the database-owned entries and drops the file-only
// fields of each. Entries come back ordered by path.
//
// Everything owned by the file (boot settings, secret sources, tools, the root
// administrator, callers) is not in the result. The result is independent of where an
// entry came from: a caller that only wants the entries it must write filters by
// EntrySource first. ApplyEntries(SplitForStore(x)) over an otherwise empty file rebuilds
// the same database-owned configuration.
func SplitForStore(cfg *Config) []Entry {
	if cfg == nil {
		return nil
	}
	clean := withoutRuntimeValues(callersProjection(cfg))
	return entriesOfRoot(reflect.ValueOf(clean).Elem())
}

// entriesOfRoot lists the database-owned entries of the Config struct value root, ordered
// by path (the common half of SplitForStore and the write-diff's effective view).
func entriesOfRoot(root reflect.Value) []Entry {
	var out []Entry
	add := func(ref entryRef, v reflect.Value) {
		if !entryOwnedByDB(ref) {
			return
		}
		cp := reflect.New(v.Type()).Elem()
		cp.Set(v)
		for _, child := range fileOnlyChildren(ref) {
			if f, ok := entryField(cp, child); ok {
				f.Set(reflect.Zero(f.Type()))
			}
		}
		// A worker entry never reaches the database (or an export) with its plaintext token.
		if w, ok := cp.Interface().(WorkerAuthConfig); ok {
			cp.Set(reflect.ValueOf(w.HashedForStore()))
		}
		if cp.IsZero() {
			return
		}
		text, err := yaml.Marshal(cp.Interface())
		if err != nil {
			return
		}
		out = append(out, Entry{Path: ref.path, ValueYAML: string(bytes.TrimRight(text, "\n"))})
	}
	for _, p := range entryWholePaths {
		ref := entryRef{path: p, segs: strings.Split(p, ".")}
		if v, ok := entryNavigate(root, ref.segs); ok {
			add(ref, v)
		}
	}
	for _, parent := range entryMapParents {
		segs := strings.Split(parent, ".")
		m, ok := entryNavigate(root, segs)
		if !ok || m.Kind() != reflect.Map {
			continue
		}
		for _, k := range m.MapKeys() {
			add(entryRef{path: parent + "." + k.String(), segs: segs, key: k.String(), isMap: true}, m.MapIndex(k))
		}
	}
	slices.SortFunc(out, func(a, b Entry) int { return strings.Compare(a.Path, b.Path) })
	return out
}
