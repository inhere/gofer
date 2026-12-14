package config

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
)

// Restart-required entries (配置入库 P3 T11, design
// docs/design/2026-11-03-config-into-db-design.md §架构 `StagePending`).
//
// An entry whose placement says "db-restart" (schedule, pty, server.governance, …) is read
// when the process starts. A write to it is STAGED: the database row changes at once, the
// running configuration does not. The three helpers below keep that promise across the
// operations that would otherwise leak the new value into the running process:
//
//   - PinRestartEntries: a reload reads the rows again; the restart entries are pinned to
//     the value the process started with, so the reload never applies the new row early.
//   - Config.WithPendingEntries / Config.RestoreEntries: a write sees the pending values
//     (so changing a field back to its running value cancels the pending one) and publishes
//     the running values again, so a later write never reverts a pending row.
//   - Config.PendingRestart: the entries whose stored value differs from the running one.
//
// Only entries the DATABASE owns take part. An entry the file declares keeps today's
// behaviour (the file wins and is applied on reload, as before); the console refuses to
// write it.

// peerHTTPRunnerType is the runner type that is built once at startup.
const peerHTTPRunnerType = "peer-http"

// StartupEntry is the value of one restart entry as the process started with it.
type StartupEntry struct {
	// Text is the authored YAML text of the entry ("" never occurs: absent entries are not
	// recorded).
	Text string
	// FromDB reports that the value came from the database (not from the file).
	FromDB bool
}

// RestartEntryPath reports whether the placement table classes the whole entry at path as
// "db-restart". A `runners.<key>` entry is restart-class by VALUE (type peer-http): see
// Config.IsRestartEntry.
func RestartEntryPath(path string) bool {
	if !slices.Contains(entryWholePaths, path) {
		return false
	}
	fp, _, ok := FieldPlacementFor(path)
	return ok && fp.Owner == OwnerDBRestart && fp.Timing == TimingRestart
}

// IsRestartEntry reports whether the entry at path is applied only at process start in this
// configuration: a db-restart entry, or a runner entry of type peer-http.
func (c *Config) IsRestartEntry(path string) bool {
	if RestartEntryPath(path) {
		return true
	}
	if c == nil {
		return false
	}
	if key, ok := strings.CutPrefix(path, "runners."); ok && key != "" {
		return c.Runners[key].Type == peerHTTPRunnerType
	}
	return false
}

// FixedRestartEntryPaths returns the restart-class entries whose path is a FIXED key: a
// whole `server.<field>` entry, which is the granularity a store-mode `PUT
// /v1/config/server` names (config_write_handler's staged write; a top-level section such
// as `pty` is not in the console's write vocabulary, so it is not listed). The result does
// not depend on the configuration, which is the point: the console marks a field "takes
// effect after a restart" BEFORE it is written, so a field no one has set yet must already
// be in the list. A map entry (`runners.<key>`) is restart-class by VALUE (type peer-http)
// and stays in Config.IsRestartEntry — which keys exist is only known from the
// configuration.
func FixedRestartEntryPaths() []string {
	var out []string
	for _, path := range entryWholePaths {
		if !strings.HasPrefix(path, "server.") {
			continue
		}
		if RestartEntryPath(path) {
			out = append(out, path)
		}
	}
	slices.Sort(out)
	return out
}

// normalizedEntryText decodes text as the entry at path and renders it the way the
// authored model is rendered, so two spellings of one value compare equal.
func normalizedEntryText(path, text string) (string, error) {
	ref, err := parseEntryPath(path)
	if err != nil {
		return "", err
	}
	part, err := decodeEntry(ref, Entry{Path: path, ValueYAML: text})
	if err != nil {
		return "", err
	}
	for _, e := range entriesOfRoot(reflect.ValueOf(part).Elem()) {
		if e.Path == path {
			return e.ValueYAML, nil
		}
	}
	return "", nil
}

// authoredEntryTexts renders the authored text of every database-owned entry of c, by path.
func (c *Config) authoredEntryTexts() map[string]string {
	out := map[string]string{}
	for _, e := range SplitForStore(c) {
		out[e.Path] = e.ValueYAML
	}
	return out
}

// StartupRestartEntries records the restart entries of c, the configuration the process
// starts with, so that a later reload can pin them (PinRestartEntries).
func (c *Config) StartupRestartEntries() map[string]StartupEntry {
	if c == nil {
		return nil
	}
	out := map[string]StartupEntry{}
	for path, text := range c.authoredEntryTexts() {
		if !c.IsRestartEntry(path) {
			continue
		}
		out[path] = StartupEntry{Text: text, FromDB: c.EntrySource(path) == EntrySourceDB}
	}
	return out
}

// PinRestartEntries is what a reload feeds the merge instead of the raw rows: every
// restart-class row is replaced by the value the process started with (a row the process
// did not start with is dropped; a startup value whose row is gone is put back). The second
// result lists the entries whose stored value differs from the pinned one — the pending
// ones. A row the file shadows is dormant, not pending.
//
// The input is not modified.
func PinRestartEntries(rows []Entry, startup map[string]StartupEntry) ([]Entry, []string, error) {
	pinned := make([]Entry, 0, len(rows)+len(startup))
	have := map[string]bool{}
	var pending []string
	var errs []error
	for _, row := range rows {
		start, started := startup[row.Path]
		if !started && !rowIsRestart(row) {
			pinned = append(pinned, row)
			continue
		}
		have[row.Path] = true
		if started && !start.FromDB {
			// The file declared the entry at startup: the row is dormant (or, if the file
			// dropped the entry since, held back like any other restart entry).
			pinned = append(pinned, Entry{Path: row.Path, ValueYAML: start.Text})
			continue
		}
		stored, err := normalizedEntryText(row.Path, row.ValueYAML)
		if err != nil {
			// An undecodable row must fail the load loudly with its path, as it does
			// anywhere else: hand it over unchanged.
			errs = append(errs, err)
			pinned = append(pinned, row)
			continue
		}
		if !started {
			if stored != "" {
				pending = append(pending, row.Path)
			}
			continue
		}
		pinned = append(pinned, Entry{Path: row.Path, ValueYAML: start.Text})
		if stored != start.Text {
			pending = append(pending, row.Path)
		}
	}
	for path, start := range startup {
		if have[path] {
			continue
		}
		pinned = append(pinned, Entry{Path: path, ValueYAML: start.Text})
		if start.FromDB {
			pending = append(pending, path) // the row was removed; the entry goes at restart
		}
	}
	slices.Sort(pending)
	return pinned, pending, errors.Join(errs...)
}

// rowIsRestart reports whether a stored row is a restart entry by its path or, for a runner,
// by its type.
func rowIsRestart(row Entry) bool {
	if RestartEntryPath(row.Path) {
		return true
	}
	key, ok := strings.CutPrefix(row.Path, "runners.")
	if !ok || key == "" {
		return false
	}
	ref, err := parseEntryPath(row.Path)
	if err != nil {
		return false
	}
	part, err := decodeEntry(ref, row)
	if err != nil {
		return false
	}
	return part.Runners[key].Type == peerHTTPRunnerType
}

// PendingRestart returns the entry paths whose stored value differs from the running one
// and takes effect at the next restart (sorted, a copy).
func (c *Config) PendingRestart() []string {
	if c == nil || len(c.pendingRestart) == 0 {
		return nil
	}
	return slices.Clone(c.pendingRestart)
}

// SetPendingRestart records the pending entry paths on the configuration about to be
// published.
func (c *Config) SetPendingRestart(paths []string) {
	if c == nil {
		return
	}
	c.pendingRestart = slices.Clone(paths)
	slices.Sort(c.pendingRestart)
	c.pendingRestart = slices.Compact(c.pendingRestart)
	if len(c.pendingRestart) == 0 {
		c.pendingRestart = nil
	}
}

// IsPendingRestart reports whether the entry at path has a stored value waiting for a restart.
func (c *Config) IsPendingRestart(path string) bool {
	return c != nil && slices.Contains(c.pendingRestart, path)
}

// WithPendingEntries returns a copy of c in which the entries at paths hold their STORED
// value (rows; an entry without a row is removed) instead of the running one. A write
// starts from this view, so the mutation sees what a restart would bring: a field written
// back to its running value is a real change (it cancels the pending one), and a field the
// write does not name keeps its pending value.
func (c *Config) WithPendingEntries(rows []Entry, paths []string) (*Config, error) {
	out := c.Clone()
	byPath := make(map[string]Entry, len(rows))
	for _, r := range rows {
		byPath[r.Path] = r
	}
	for _, path := range paths {
		ref, err := parseEntryPath(path)
		if err != nil {
			return nil, err
		}
		row, ok := byPath[path]
		if !ok {
			out.clearEntry(ref)
			continue
		}
		part, err := decodeEntry(ref, row)
		if err != nil {
			return nil, fmt.Errorf("config entry %q: %w", path, err)
		}
		if err := out.setEntryFromPart(ref, part); err != nil {
			return nil, fmt.Errorf("config entry %q: %w", path, err)
		}
		if out.entrySources == nil {
			out.entrySources = map[string]EntrySource{}
		}
		if _, known := out.entrySources[path]; !known {
			out.entrySources[path] = EntrySourceDB
		}
	}
	return out, nil
}

// RestoreEntries puts the entries at paths back to the value (and source) they have in
// from: the running configuration. It is the publish half of a staged write.
func (c *Config) RestoreEntries(from *Config, paths []string) {
	if c == nil || from == nil {
		return
	}
	for _, path := range paths {
		ref, err := parseEntryPath(path)
		if err != nil {
			continue
		}
		c.copyEntryFrom(from, ref)
		if src, ok := from.entrySources[path]; ok {
			if c.entrySources == nil {
				c.entrySources = map[string]EntrySource{}
			}
			c.entrySources[path] = src
		} else {
			delete(c.entrySources, path)
		}
	}
}

// clearEntry removes the entry from c (a map key is deleted, a whole entry is zeroed).
func (c *Config) clearEntry(ref entryRef) {
	root := reflect.ValueOf(c).Elem()
	if ref.isMap {
		if m, ok := entryNavigate(root, ref.segs); ok && m.Kind() == reflect.Map && !m.IsNil() {
			m.SetMapIndex(reflect.ValueOf(ref.key), reflect.Value{})
		}
		return
	}
	if v, ok := entryNavigate(root, ref.segs); ok && v.CanSet() {
		v.Set(reflect.Zero(v.Type()))
	}
}

// copyEntryFrom sets the entry of c to the one in from (removing it when from has none).
func (c *Config) copyEntryFrom(from *Config, ref entryRef) {
	dst, src := reflect.ValueOf(c).Elem(), reflect.ValueOf(from.Clone()).Elem()
	if ref.isMap {
		sm, ok := entryNavigate(src, ref.segs)
		if !ok {
			return
		}
		key := reflect.ValueOf(ref.key)
		val := sm.MapIndex(key)
		if !val.IsValid() {
			c.clearEntry(ref)
			return
		}
		dm, ok := entryNavigate(dst, ref.segs)
		if !ok {
			return
		}
		if dm.IsNil() {
			dm.Set(reflect.MakeMap(dm.Type()))
		}
		dm.SetMapIndex(key, val)
		return
	}
	sv, ok1 := entryNavigate(src, ref.segs)
	dv, ok2 := entryNavigate(dst, ref.segs)
	if ok1 && ok2 && dv.CanSet() {
		dv.Set(sv)
	}
}

// StagedRestartText renders the authored text of the entry at path as c holds it, or ""
// when c has no such entry. The staged write compares it with the stored text.
func (c *Config) StagedRestartText(path string) string {
	return c.authoredEntryTexts()[path]
}

// SetEntryText sets the whole entry at path from text (YAML, so a JSON document works too),
// decoded with the very decode a file goes through. An empty or `null` text removes the
// entry. It is how the console's server write carries a restart-class block.
func (c *Config) SetEntryText(path, text string) error {
	ref, err := parseEntryPath(path)
	if err != nil {
		return err
	}
	if t := strings.TrimSpace(text); t == "" || t == "null" {
		c.clearEntry(ref)
		return nil
	}
	part, err := decodeEntry(ref, Entry{Path: path, ValueYAML: text})
	if err != nil {
		return err
	}
	return c.setEntryFromPart(ref, part)
}
