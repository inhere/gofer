package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strings"

	yaml "github.com/goccy/go-yaml"
)

// The exec write path (配置入库 P3 T12, design
// docs/design/2026-11-03-config-into-db-design.md §权限 / §路由 `/v1/config/exec/*`).
//
// High-risk configuration — the entries the placement table owns as db-exec (hooks,
// triggers, the update source, MCP servers, the proxy) and the runners of type peer-http,
// plus the command-running fields INSIDE an otherwise ordinary entry (placement exception
// entry-exec) — is stored in the database like every other entry, but only config.exec.write
// may change it. This file is the config-layer half: which paths are high risk, how a value
// is set or cleared on a configuration clone, and the masked read view. The permission and
// the transaction (staging, audit) live in internal/httpapi and internal/core.
//
// A path is either an ENTRY path (`server.event_hooks`, `mcp_servers.<key>`, `runners.<key>`,
// …: the whole entry is the value) or a FIELD path (`projects.<key>.verify`,
// `session.inject_commands`, …: one entry-exec field of an entry). Keys that contain a dot
// can only be addressed as entries.

// MaskedValue in a written value keeps the stored value at the same place (a client that
// read the masked view and sends it back must not overwrite a secret with the mask).
const errMaskedNoPrevious = "the value %q at %s has no stored value to keep: send the real value"

// ErrExecNeedsStore is the answer to an exec write on a deployment whose configuration
// lives in the file: the high-risk entries are edited in the file there.
var ErrExecNeedsStore = errors.New("this deployment keeps its configuration in the file: edit the configuration file")

// IsExecEntry reports whether the whole entry at path is high risk in this configuration:
// the placement table owns it as db-exec, or it is a runner of type peer-http (a per-value
// rule: `type` itself is an ordinary field).
func (c *Config) IsExecEntry(path string) bool {
	ref, err := parseEntryPath(path)
	if err != nil {
		return false
	}
	if fp, _, ok := FieldPlacementFor(path); ok && fp.Owner == OwnerDBExec {
		return true
	}
	if ref.isMap && len(ref.segs) == 1 && ref.segs[0] == "runners" && c != nil {
		return c.Runners[ref.key].Type == peerHTTPRunnerType
	}
	return false
}

// ExecKind says what an exec path addresses.
type ExecKind string

const (
	ExecKindEntry ExecKind = "entry"
	ExecKindField ExecKind = "field"
)

// ExecTarget is a resolved exec path.
type ExecTarget struct {
	// Path is the path as given.
	Path string
	Kind ExecKind
	// Entry is the entry path the target lives in (== Path for an entry).
	Entry string
	// Segs navigates from Config to the target (map keys included).
	segs []string
	// ref is the entry the target belongs to.
	ref entryRef
}

// ParseExecPath resolves path to a high-risk target, or says it is not one: ordinary
// configuration is written through the plain routes.
func ParseExecPath(path string) (ExecTarget, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return ExecTarget{}, errors.New("path is required")
	}
	segs := strings.Split(path, ".")
	for _, row := range entryExecRows() {
		rs := strings.Split(row, ".")
		if len(rs) != len(segs) || !rowMatches(rs, segs) {
			continue
		}
		// The entry is the shortest prefix that is an entry path.
		for end := 1; end < len(segs); end++ {
			entry := strings.Join(segs[:end], ".")
			if ref, err := parseEntryPath(entry); err == nil {
				return ExecTarget{Path: path, Kind: ExecKindField, Entry: entry, segs: segs, ref: ref}, nil
			}
		}
	}
	if ref, err := parseEntryPath(path); err == nil {
		if fp, _, ok := FieldPlacementFor(path); ok && fp.Owner == OwnerDBExec {
			return entryTarget(path, ref), nil
		}
		if ref.isMap && len(ref.segs) == 1 && ref.segs[0] == "runners" {
			return entryTarget(path, ref), nil
		}
		return ExecTarget{}, fmt.Errorf("%q is not a high-risk entry: it is written through the plain config routes", path)
	}
	return ExecTarget{}, fmt.Errorf("%q is not a high-risk path (see GET /v1/config/exec for the paths)", path)
}

func entryTarget(path string, ref entryRef) ExecTarget {
	segs := slices.Clone(ref.segs)
	if ref.isMap {
		segs = append(segs, ref.key)
	}
	return ExecTarget{Path: path, Kind: ExecKindEntry, Entry: path, segs: segs, ref: ref}
}

func entryExecRows() []string {
	return EntryExecFields("")
}

func rowMatches(row, segs []string) bool {
	for i := range row {
		if row[i] != "*" && row[i] != segs[i] {
			return false
		}
	}
	return true
}

// SetExecValue sets the target to the JSON value on cfg (a clone the caller is about to
// publish). A masked placeholder in the value keeps what is stored at the same place.
func SetExecValue(cfg *Config, path string, raw []byte) error {
	t, err := ParseExecPath(path)
	if err != nil {
		return err
	}
	generic, err := jsonValue(raw)
	if err != nil {
		return err
	}
	if generic == nil {
		return errors.New("value is required (DELETE clears a high-risk value)")
	}
	root := reflect.ValueOf(cfg).Elem()
	return setAt(root, t.segs, t.Path, false, func(typ reflect.Type, cur reflect.Value) (reflect.Value, error) {
		old := genericOf(cur)
		merged, err := keepMasked(generic, old, t.Path)
		if err != nil {
			return reflect.Value{}, err
		}
		out := reflect.New(typ)
		if err := decodeInto(merged, out.Interface()); err != nil {
			return reflect.Value{}, err
		}
		nv := out.Elem()
		if t.Kind == ExecKindEntry && t.ref.isMap && len(t.ref.segs) == 1 && t.ref.segs[0] == "runners" {
			if r, ok := nv.Interface().(RunnerConfig); ok && r.Type != peerHTTPRunnerType {
				return reflect.Value{}, fmt.Errorf("%s: only a runner of type %s is written through the exec path (other runners use the plain config routes)", t.Path, peerHTTPRunnerType)
			}
		}
		return nv, nil
	})
}

// ClearExecValue removes the entry or empties the field.
func ClearExecValue(cfg *Config, path string) error {
	t, err := ParseExecPath(path)
	if err != nil {
		return err
	}
	root := reflect.ValueOf(cfg).Elem()
	if t.Kind == ExecKindEntry && t.ref.isMap && len(t.ref.segs) == 1 && t.ref.segs[0] == "runners" && cfg.Runners[t.ref.key].Type != peerHTTPRunnerType {
		return fmt.Errorf("%s: only a runner of type %s is removed through the exec path (other runners use the plain config routes)", t.Path, peerHTTPRunnerType)
	}
	return setAt(root, t.segs, t.Path, true, func(typ reflect.Type, _ reflect.Value) (reflect.Value, error) {
		return reflect.Zero(typ), nil
	})
}

// setAt walks segs from v (a struct or map value) and replaces the value it ends on with
// mk's result, or removes it (del) when it is a map entry.
func setAt(v reflect.Value, segs []string, path string, del bool, mk func(reflect.Type, reflect.Value) (reflect.Value, error)) error {
	if len(segs) == 0 {
		nv, err := mk(v.Type(), v)
		if err != nil {
			return err
		}
		v.Set(nv)
		return nil
	}
	switch v.Kind() {
	case reflect.Pointer:
		if v.IsNil() {
			v.Set(reflect.New(v.Type().Elem()))
		}
		return setAt(v.Elem(), segs, path, del, mk)
	case reflect.Struct:
		f, ok := entryField(v, segs[0])
		if !ok {
			return fmt.Errorf("%s: no such field %q", path, segs[0])
		}
		return setAt(f, segs[1:], path, del, mk)
	case reflect.Map:
		key := reflect.ValueOf(segs[0])
		cur := v.MapIndex(key)
		if len(segs) == 1 && del {
			if cur.IsValid() {
				v.SetMapIndex(key, reflect.Value{})
			}
			return nil
		}
		if !cur.IsValid() && len(segs) > 1 {
			return fmt.Errorf("%s: no such entry %q", path, segs[0])
		}
		cp := reflect.New(v.Type().Elem()).Elem()
		if cur.IsValid() {
			cp.Set(cur)
		}
		if err := setAt(cp, segs[1:], path, del, mk); err != nil {
			return err
		}
		if v.IsNil() {
			v.Set(reflect.MakeMap(v.Type()))
		}
		v.SetMapIndex(key, cp)
		return nil
	}
	return fmt.Errorf("%s: cannot address %q", path, strings.Join(segs, "."))
}

// ---- value conversion --------------------------------------------------------------------

// jsonValue decodes JSON into plain Go values, integers staying integers.
func jsonValue(raw []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, fmt.Errorf("value is not valid JSON: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("value is not valid JSON: trailing data")
	}
	return fixNumbers(v), nil
}

func fixNumbers(v any) any {
	switch t := v.(type) {
	case json.Number:
		if i, err := t.Int64(); err == nil {
			return i
		}
		if f, err := t.Float64(); err == nil {
			return f
		}
		return t.String()
	case map[string]any:
		for k, c := range t {
			t[k] = fixNumbers(c)
		}
		return t
	case []any:
		for i, c := range t {
			t[i] = fixNumbers(c)
		}
		return t
	}
	return v
}

// genericOf renders a typed value as plain maps / lists (the yaml keys), or nil.
func genericOf(v reflect.Value) any {
	if !v.IsValid() || v.IsZero() {
		return nil
	}
	b, err := yaml.Marshal(v.Interface())
	if err != nil {
		return nil
	}
	var out any
	if err := yaml.Unmarshal(b, &out); err != nil {
		return nil
	}
	return out
}

// decodeInto decodes generic into out (a pointer) with the strict typed decode a file goes
// through: an unknown key is an error.
func decodeInto(generic any, out any) error {
	b, err := yaml.Marshal(generic)
	if err != nil {
		return fmt.Errorf("encode value: %w", err)
	}
	if err := yaml.UnmarshalWithOptions(b, out, yaml.Strict()); err != nil {
		return fmt.Errorf("decode: %w", err)
	}
	return nil
}

// keepMasked replaces every MaskedValue string of fresh with the value old holds at the
// same place (maps by key, lists by index). A mask with nothing to keep is an error.
func keepMasked(fresh, old any, path string) (any, error) {
	switch f := fresh.(type) {
	case string:
		if f != MaskedValue {
			return f, nil
		}
		if s, ok := old.(string); ok && s != "" {
			return s, nil
		}
		return nil, fmt.Errorf(errMaskedNoPrevious, MaskedValue, path)
	case map[string]any:
		om, _ := old.(map[string]any)
		out := make(map[string]any, len(f))
		for k, c := range f {
			v, err := keepMasked(c, om[k], path+"."+k)
			if err != nil {
				return nil, err
			}
			out[k] = v
		}
		return out, nil
	case []any:
		ol, _ := old.([]any)
		out := make([]any, len(f))
		for i, c := range f {
			var o any
			if i < len(ol) {
				o = ol[i]
			}
			v, err := keepMasked(c, o, fmt.Sprintf("%s[%d]", path, i))
			if err != nil {
				return nil, err
			}
			out[i] = v
		}
		return out, nil
	}
	return fresh, nil
}

// ---- the read view -----------------------------------------------------------------------

// ExecItem is one high-risk value of the configuration as the masked read view shows it.
type ExecItem struct {
	// Path addresses the value on PUT / DELETE /v1/config/exec/{path}.
	Path string `json:"path"`
	// Kind is entry (the whole entry) or field (one command-running field of an entry).
	Kind ExecKind `json:"kind"`
	// Entry is the entry the value belongs to.
	Entry string `json:"entry"`
	// Source is where the entry's effective value came from: file, shadowed or db ("" for
	// a configuration without a store).
	Source EntrySource `json:"source,omitempty"`
	// Writable reports whether the exec path can change it (the entry lives in the
	// database; a file entry is edited in the file).
	Writable bool `json:"writable"`
	// Restart reports that the entry is read when the process starts.
	Restart bool `json:"restart,omitempty"`
	// PendingRestart reports a stored change that waits for the restart.
	PendingRestart bool `json:"pending_restart,omitempty"`
	// Value is the value with every secret masked.
	Value any `json:"value"`
}

// ExecView lists the high-risk values cfg holds, ordered by path, secrets masked by the one
// masking function (MaskEntryValue).
func ExecView(cfg *Config) []ExecItem {
	if cfg == nil {
		return nil
	}
	pending := cfg.PendingRestart()
	var out []ExecItem
	for _, e := range SplitForStore(cfg) {
		ref, err := parseEntryPath(e.Path)
		if err != nil {
			continue
		}
		src := cfg.EntrySource(e.Path)
		base := ExecItem{
			Entry: e.Path, Source: src,
			Writable:       src != EntrySourceFile && src != EntrySourceShadowed,
			Restart:        cfg.IsRestartEntry(e.Path),
			PendingRestart: slices.Contains(pending, e.Path),
		}
		var tree any
		if err := yaml.Unmarshal([]byte(MaskEntryValue(e.Path, e.ValueYAML)), &tree); err != nil {
			tree = MaskedValue
		}
		if cfg.IsExecEntry(e.Path) {
			it := base
			it.Path, it.Kind, it.Value = e.Path, ExecKindEntry, tree
			out = append(out, it)
			continue
		}
		prefix := ref.normalized() + "."
		for _, row := range entryExecRows() {
			rest, ok := strings.CutPrefix(row, prefix)
			if !ok || rest == "" {
				continue
			}
			var cur any = tree
			for _, seg := range strings.Split(rest, ".") {
				m, isMap := cur.(map[string]any)
				if !isMap {
					cur = nil
					break
				}
				cur = m[seg]
			}
			if emptyYAMLValue(cur) {
				continue
			}
			it := base
			it.Path, it.Kind, it.Value = e.Path+"."+rest, ExecKindField, cur
			out = append(out, it)
		}
	}
	slices.SortFunc(out, func(a, b ExecItem) int { return strings.Compare(a.Path, b.Path) })
	return out
}
