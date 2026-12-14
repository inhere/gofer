package config

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	yaml "github.com/goccy/go-yaml"
)

// The write side of the configuration entries (配置入库 P2 T4, design
// docs/design/2026-11-03-config-into-db-design.md §总体方案 文件优先与遮蔽 / §架构 saveConfig).
//
// A write transaction (Core.Update) hands its mutation a clone of the running configuration.
// DiffEntries says WHICH entries the mutation changed, and where each belongs: an entry the
// file declares (or that the file shadows) is rewritten in the file, an entry that lives in
// the database or is new is written to the database. fileProjection (below) is the reverse
// guard: whatever is rendered into the file never contains an entry that lives in the
// database, so a save cannot move a stored entry into the file by accident.

// EntryChange is one entry a mutation changed.
type EntryChange struct {
	// Path is the entry path (agents.claude, server.notification, …).
	Path string
	// Source is where the entry came from BEFORE the change: file, shadowed, db, or "" for an
	// entry the configuration did not have as a declared / stored entry (new, or only a
	// default).
	Source EntrySource
	// Before is the YAML text of the entry before the change ("" = it did not exist).
	Before string
	// After is the YAML text of the entry after the change ("" = the change removed it).
	After string
}

// ToDB reports whether the change is written to the database: stored entries and new
// entries are. A file entry and a shadowed entry (the file wins) are written to the file.
func (ch EntryChange) ToDB() bool {
	return ch.Source != EntrySourceFile && ch.Source != EntrySourceShadowed
}

// DropsShadowed reports whether the change removes an entry the file shadows: the file entry
// goes, and so must the dormant stored one, or it would come back on the next reload.
func (ch EntryChange) DropsShadowed() bool {
	return ch.Source == EntrySourceShadowed && ch.After == ""
}

// effectiveEntryTexts renders every database-owned entry of cfg as it is NOW (defaults and
// project overlays included; the runtime-injected agents / projects are not entries). It is
// the common ground of the two sides of a diff: both are rendered the same way, so an
// untouched entry never looks changed because only one side went through a default.
func effectiveEntryTexts(cfg *Config) map[string]string {
	c := callersProjection(cfg).Clone()
	for key := range c.injectedAgents {
		delete(c.Agents, key)
	}
	for key := range c.injectedProjects {
		delete(c.Projects, key)
	}
	out := map[string]string{}
	for _, e := range entriesOfRoot(reflect.ValueOf(c).Elem()) {
		out[e.Path] = e.ValueYAML
	}
	return out
}

// DiffEntries lists the entries whose value differs between before (the running
// configuration) and after (the configuration the mutation produced), ordered by path.
// The After text is the AUTHORED form (SplitForStore: no runtime defaults, overlays or
// injections), i.e. what a save writes for the entry.
func DiffEntries(before, after *Config) []EntryChange {
	if after == nil {
		return nil
	}
	var b map[string]string
	if before != nil {
		b = effectiveEntryTexts(before)
	}
	a := effectiveEntryTexts(after)
	authored := map[string]string{}
	for _, e := range SplitForStore(after) {
		authored[e.Path] = e.ValueYAML
	}
	paths := make([]string, 0, len(a)+len(b))
	for p := range a {
		paths = append(paths, p)
	}
	for p := range b {
		if _, ok := a[p]; !ok {
			paths = append(paths, p)
		}
	}
	slices.Sort(paths)
	var out []EntryChange
	for _, p := range paths {
		if a[p] == b[p] {
			continue
		}
		ch := EntryChange{Path: p, Before: b[p]}
		if before != nil {
			ch.Source = before.EntrySource(p)
		}
		if text, ok := a[p]; ok {
			ch.After = text
			if at, ok := authored[p]; ok {
				ch.After = at
			}
		}
		out = append(out, ch)
	}
	return out
}

// NoteEntryChanges records, on the configuration a write is about to publish, where the
// changed entries now live: a new entry is a database entry, a removed one is forgotten.
func (c *Config) NoteEntryChanges(changes []EntryChange) {
	if c == nil || len(changes) == 0 {
		return
	}
	if c.entrySources == nil {
		c.entrySources = map[string]EntrySource{}
	}
	for _, ch := range changes {
		switch {
		case ch.After == "":
			delete(c.entrySources, ch.Path)
		case ch.ToDB():
			c.entrySources[ch.Path] = EntrySourceDB
		}
	}
}

// HashStoredWorkerTokens drops the plaintext token of every worker entry that lives in the
// database, keeping its hash: the database holds only the hash, so the configuration a
// write publishes must not keep a plaintext the next reload would not have either.
func (c *Config) HashStoredWorkerTokens() {
	if c == nil {
		return
	}
	for id, w := range c.Server.Workers {
		if w.Token != "" && c.EntrySource("server.workers."+id) == EntrySourceDB {
			c.Server.Workers[id] = w.HashedForStore()
		}
	}
}

// StoreMerged reports whether the configuration was loaded with the database entries merged
// over a marked file (store mode).
func (c *Config) StoreMerged() bool { return c != nil && c.storeMerged }

// ---- refusals --------------------------------------------------------------------------

// WriteRefusal is the answer to a plain configuration write that changes a field the store
// mode keeps out of its reach.
type WriteRefusal struct {
	// Path is the concrete field path (projects.demo.secrets).
	Path string
	// Reason is the operator-facing explanation.
	Reason string
}

func (e *WriteRefusal) Error() string { return "config write refused: " + e.Path + ": " + e.Reason }

const (
	refusalFileOnly  = "this field is read from the configuration file only; edit the configuration file"
	refusalEntryExec = "this field runs or grants commands and may not be changed through a plain config write while the entries live in the database; it is written through the exec write path (config.exec.write)"
	refusalExecEntry = "this entry runs commands, fetches from a configured source or carries credentials: it may not be changed through a plain config write while the entries live in the database; it is written through the exec write path (config.exec.write)"
)

// CheckStoreWrite refuses a store-mode write that changes a file-only field (the file is
// the only source of the value) or an entry-exec field (reserved for the exec write path,
// config.exec.write) of an entry the write would store in the database (source db, or a
// new entry). An entry of the file (or one the file shadows) is written to the file as
// ever: its fields keep today's writability. It compares the configuration before and after the mutation and
// reports the first changed field by path order.
func CheckStoreWrite(before, after *Config) error {
	return checkStoreWrite(before, after, false)
}

// CheckStoreExecWrite is CheckStoreWrite for the exec write path (config.exec.write): the
// entry-exec fields and the high-risk entries are exactly what it writes, so only the
// file-only fields are refused.
func CheckStoreExecWrite(before, after *Config) error {
	return checkStoreWrite(before, after, true)
}

func checkStoreWrite(before, after *Config, exec bool) error {
	if before == nil || after == nil {
		return nil
	}
	type row struct {
		path, reason string
	}
	var rows []row
	for p, fp := range fieldPlacements {
		switch fp.Exception {
		case ExceptionFileOnly:
			rows = append(rows, row{p, refusalFileOnly})
		case ExceptionEntryExec:
			if !exec {
				rows = append(rows, row{p, refusalEntryExec})
			}
		}
	}
	slices.SortFunc(rows, func(a, b row) int { return strings.Compare(a.path, b.path) })
	bv, av := reflect.ValueOf(before).Elem(), reflect.ValueOf(after).Elem()
	var refused []string
	reasons := map[string]string{}
	for _, r := range rows {
		segs := strings.Split(r.path, ".")
		bs, as := fieldValuesAt(bv, segs), fieldValuesAt(av, segs)
		for p, a := range as {
			if b, ok := bs[p]; ok {
				if reflect.DeepEqual(b.Interface(), a.Interface()) {
					continue
				}
			} else if a.IsZero() {
				continue
			}
			if writesToFile(before, r.path, p) {
				continue
			}
			refused = append(refused, p)
			reasons[p] = r.reason
		}
		for p, b := range bs {
			if _, ok := as[p]; !ok && !b.IsZero() {
				if writesToFile(before, r.path, p) {
					continue
				}
				refused = append(refused, p)
				reasons[p] = r.reason
			}
		}
	}
	if !exec {
		// A high-risk entry the write would store (changed, created or removed) is the exec
		// write path's alone.
		for _, ch := range DiffEntries(before, after) {
			if ch.ToDB() && (before.IsExecEntry(ch.Path) || after.IsExecEntry(ch.Path)) {
				refused = append(refused, ch.Path)
				reasons[ch.Path] = refusalExecEntry
			}
		}
	}
	if len(refused) == 0 {
		return nil
	}
	slices.Sort(refused)
	return &WriteRefusal{Path: refused[0], Reason: reasons[refused[0]]}
}

// fieldValuesAt resolves a placement row path against the Config struct value root; a `*`
// segment fans out over the keys of a map. The result is keyed by the concrete path.
func fieldValuesAt(root reflect.Value, segs []string) map[string]reflect.Value {
	out := map[string]reflect.Value{}
	var walk func(v reflect.Value, i int, path []string)
	walk = func(v reflect.Value, i int, path []string) {
		for v.Kind() == reflect.Ptr {
			if v.IsNil() {
				return
			}
			v = v.Elem()
		}
		if i == len(segs) {
			out[strings.Join(path, ".")] = v
			return
		}
		if segs[i] == "*" {
			if v.Kind() != reflect.Map {
				return
			}
			for _, k := range v.MapKeys() {
				walk(v.MapIndex(k), i+1, append(slices.Clone(path), k.String()))
			}
			return
		}
		f, ok := entryField(v, segs[i])
		if !ok {
			return
		}
		walk(f, i+1, append(slices.Clone(path), segs[i]))
	}
	walk(root, 0, nil)
	return out
}

// ---- the file side ----------------------------------------------------------------------

// withoutStoredEntries is the entry half of fileProjection: for a configuration loaded in
// store mode it returns a copy holding only what the FILE owns — every entry whose source
// is the database (or that is new) is left out, except its file-only fields (the file may
// carry those next to an entry that lives in the database). Any other configuration is
// returned as it is.
func withoutStoredEntries(cfg *Config) *Config {
	if cfg == nil || !cfg.storeMerged {
		return cfg
	}
	out := cfg.Clone()
	root := reflect.ValueOf(out).Elem()
	stored := func(path string) bool {
		src := cfg.entrySources[path]
		return src != EntrySourceFile && src != EntrySourceShadowed
	}
	strip := func(ref entryRef, v reflect.Value) {
		keep := map[string]reflect.Value{}
		for _, child := range fileOnlyChildren(ref) {
			if f, ok := entryField(v, child); ok {
				keep[child] = reflect.ValueOf(f.Interface())
			}
		}
		v.Set(reflect.Zero(v.Type()))
		for child, val := range keep {
			if f, ok := entryField(v, child); ok {
				f.Set(val)
			}
		}
	}
	for _, p := range entryWholePaths {
		ref := entryRef{path: p, segs: strings.Split(p, ".")}
		if !entryOwnedByDB(ref) || !stored(p) {
			continue
		}
		if v, ok := entryNavigate(root, ref.segs); ok && v.CanSet() {
			strip(ref, v)
		}
	}
	for _, parent := range entryMapParents {
		segs := strings.Split(parent, ".")
		m, ok := entryNavigate(root, segs)
		if !ok || m.Kind() != reflect.Map || m.IsNil() {
			continue
		}
		for _, k := range m.MapKeys() {
			path := parent + "." + k.String()
			ref := entryRef{path: path, segs: segs, key: k.String(), isMap: true}
			if !entryOwnedByDB(ref) || !stored(path) {
				continue
			}
			cp := reflect.New(m.Type().Elem()).Elem()
			cp.Set(m.MapIndex(k))
			strip(ref, cp)
			if cp.IsZero() {
				m.SetMapIndex(k, reflect.Value{})
			} else {
				m.SetMapIndex(k, cp)
			}
		}
		if m.Len() == 0 {
			m.Set(reflect.Zero(m.Type()))
		}
	}
	return out
}

// ---- masking ----------------------------------------------------------------------------

// MaskedValue is what a secret value reads as in every view that may not show it.
const MaskedValue = "***"

// MaskEntryValue renders the YAML text of the entry at path with every secret field
// (the placement table's secret column) replaced by MaskedValue. It is THE masking
// function: the audit rows, the read view and the export share it, none carries its own
// list of secret keys. A text that cannot be read as YAML is masked whole — better a
// useless audit line than a leaked value.
func MaskEntryValue(path, valueYAML string) string {
	if strings.TrimSpace(valueYAML) == "" {
		return ""
	}
	ref, err := parseEntryPath(path)
	if err != nil {
		return MaskedValue
	}
	var tree any
	if err := yaml.Unmarshal([]byte(valueYAML), &tree); err != nil {
		return MaskedValue
	}
	segs := slices.Clone(ref.segs)
	if ref.isMap {
		segs = append(segs, "*")
	}
	masked := maskTree(tree, segs)
	out, err := yaml.Marshal(masked)
	if err != nil {
		return MaskedValue
	}
	return strings.TrimRight(string(out), "\n")
}

// secretRowMatches reports whether the concrete path (list items and map keys already
// replaced by `*`) is a secret row of the placement table or lies below one.
func secretRowMatches(segs []string) bool {
	for p, fp := range fieldPlacements {
		if !fp.Secret {
			continue
		}
		row := strings.Split(p, ".")
		if len(row) > len(segs) {
			continue
		}
		ok := true
		for i := range row {
			if row[i] != "*" && row[i] != segs[i] {
				ok = false
				break
			}
		}
		if ok {
			return true
		}
	}
	return false
}

// maskTree walks the decoded value; segs is the table spelling of the path so far.
func maskTree(v any, segs []string) any {
	if secretRowMatches(segs) {
		return maskAll(v)
	}
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, child := range t {
			next := append(slices.Clone(segs), k)
			if isMapKeySegment(segs) {
				next = append(slices.Clone(segs), "*")
			}
			out[k] = maskTree(child, next)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, child := range t {
			out[i] = maskTree(child, append(slices.Clone(segs), "*"))
		}
		return out
	}
	return v
}

// isMapKeySegment reports whether the next segment below segs is an operator-chosen key
// (the placement table writes it `*`).
func isMapKeySegment(segs []string) bool {
	joined := strings.Join(segs, ".")
	for _, prefix := range placementWildcardAfter {
		if joined == prefix {
			return true
		}
	}
	return false
}

// maskAll replaces every non-empty scalar below v with MaskedValue, keeping the shape.
func maskAll(v any) any {
	switch t := v.(type) {
	case nil:
		return nil
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, child := range t {
			out[k] = maskAll(child)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, child := range t {
			out[i] = maskAll(child)
		}
		return out
	case string:
		if t == "" {
			return t
		}
		return MaskedValue
	default:
		return MaskedValue
	}
}

// CheckEntryText verifies that text can be stored as the entry at path: a later load decodes
// it with the very decode the file goes through, so a value that fails here would stop the
// server from starting.
func CheckEntryText(path, text string) error {
	ref, err := parseEntryPath(path)
	if err != nil {
		return err
	}
	if !entryOwnedByDB(ref) {
		return fmt.Errorf("%q is not stored in the database (the configuration file owns it)", path)
	}
	_, err = decodeEntry(ref, Entry{Path: path, ValueYAML: text})
	return err
}

// NoteShadowRemoved records that the stored entry the file shadowed was removed: the entry
// is the file's alone again.
func (c *Config) NoteShadowRemoved(path string) {
	if c == nil || c.entrySources[path] != EntrySourceShadowed {
		return
	}
	c.entrySources[path] = EntrySourceFile
	prefix := fmt.Sprintf("config entry %q is also declared", path)
	kept := c.loadWarnings[:0:0]
	for _, w := range c.loadWarnings {
		if !strings.HasPrefix(w, prefix) {
			kept = append(kept, w)
		}
	}
	c.loadWarnings = kept
}

// ErrEntryNotShadowed is the answer to a cleanup request for an entry the file does not
// shadow (see core.Core.DeleteShadowedEntry).
var ErrEntryNotShadowed = errors.New("the entry is not shadowed by the configuration file")

// writesToFile reports whether a change of the field at path (an instance of the placement
// row) is written to the configuration file: the entry holding it is declared by the file or
// shadowed by it (see EntryChange.ToDB). before is the configuration ahead of the write.
func writesToFile(before *Config, row, path string) bool {
	segs := strings.Split(row, ".")
	var entry string
	if i := slices.Index(segs, "*"); i >= 0 {
		// `<map>.*.<field…>`: the entry is the map key; strip the field segments from the end
		// (a map key may itself contain dots).
		tail := len(segs) - i - 1
		parts := strings.Split(path, ".")
		if len(parts) <= tail {
			return false
		}
		entry = strings.Join(parts[:len(parts)-tail], ".")
	} else {
		for _, p := range entryWholePaths {
			if (row == p || strings.HasPrefix(row, p+".")) && len(p) > len(entry) {
				entry = p
			}
		}
	}
	src := before.EntrySource(entry)
	return src == EntrySourceFile || src == EntrySourceShadowed
}
