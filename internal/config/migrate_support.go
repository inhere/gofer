package config

import (
	"fmt"
	"math"
	"slices"
	"strings"

	yaml "github.com/goccy/go-yaml"
)

// Config-layer helpers of `gofer config migrate` / `gofer config export` (配置入库 P2 T6,
// design docs/design/2026-11-03-config-into-db-design.md §关键流程 迁移). The orchestration
// (backup, one transaction, verification, rollback) lives in internal/core; what is here is
// the part that needs the unexported state of a Config or the placement table.

// LoadMergedWith is LoadMerged for a file set that is not (all) on disk yet: the documents
// are read through read, so a caller can load the configuration a migration is ABOUT to
// write and check it before any file is replaced. entries is the stored entry list (non-nil:
// the merged load validates every reference).
func LoadMergedWith(path string, read func(string) ([]byte, error), entries []Entry) (*Config, error) {
	if entries == nil {
		entries = []Entry{}
	}
	cfg, _, err := loadFile(path, read, entries)
	return cfg, err
}

// MarkMigration prepares a clone for the rewrite of the configuration file(s) of a
// migration: the entries at dbPaths now live in the database (the save leaves them out of
// the file, keeping only their file-only fields), the entries at filePaths stay in the file,
// and the store marker id is the one the rewritten file will carry.
func (c *Config) MarkMigration(dbPaths, filePaths []string, id string) {
	if c == nil {
		return
	}
	src := make(map[string]EntrySource, len(dbPaths)+len(filePaths))
	for _, p := range filePaths {
		src[p] = EntrySourceFile
	}
	for _, p := range dbPaths {
		src[p] = EntrySourceDB
	}
	c.entrySources = src
	c.storeMerged = true
	c.storeMarkerID = id
}

// EntryOwnerOf returns the owner the placement table gives the entry at path ("" for a
// path the table does not know).
func EntryOwnerOf(path string) Owner {
	fp, _, ok := FieldPlacementFor(path)
	if !ok {
		return ""
	}
	return fp.Owner
}

// EntryExecKeys lists the entry-exec fields (placement exception entry-exec) the entry at
// path actually sets in valueYAML, as table row paths, sorted. An entry that sets none has
// nothing a plain config write must refuse.
func EntryExecKeys(path, valueYAML string) []string {
	ref, err := parseEntryPath(path)
	if err != nil {
		return nil
	}
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(valueYAML), &doc); err != nil || len(doc) == 0 {
		return nil
	}
	prefix := ref.normalized() + "."
	var out []string
	for _, row := range EntryExecFields("") {
		rest, ok := strings.CutPrefix(row, prefix)
		if !ok || rest == "" {
			continue
		}
		var cur any = doc
		for _, seg := range strings.Split(rest, ".") {
			m, isMap := cur.(map[string]any)
			if !isMap {
				cur = nil
				break
			}
			cur = m[seg]
		}
		if !emptyYAMLValue(cur) {
			out = append(out, row)
		}
	}
	slices.Sort(out)
	return out
}

func emptyYAMLValue(v any) bool {
	switch t := v.(type) {
	case nil:
		return true
	case string:
		return t == ""
	case bool:
		return !t
	case []any:
		return len(t) == 0
	case map[string]any:
		return len(t) == 0
	}
	return false
}

// weakTokenMinLen is the shortest token the migration check does not flag.
const weakTokenMinLen = 24

// WeakTokenReason says why a hand-set token is weak ("" = not weak). The rule: shorter than
// 24 characters, or fewer than 8 distinct characters, or a Shannon entropy below 3 bits per
// character. A hash without salt is fine for a generated random token and not for these.
func WeakTokenReason(tok string) string {
	runes := []rune(tok)
	if len(runes) < weakTokenMinLen {
		return fmt.Sprintf("shorter than %d characters", weakTokenMinLen)
	}
	freq := map[rune]int{}
	for _, r := range runes {
		freq[r]++
	}
	if len(freq) < 8 {
		return "fewer than 8 distinct characters"
	}
	var h float64
	for _, n := range freq {
		p := float64(n) / float64(len(runes))
		h -= p * math.Log2(p)
	}
	if h < 3.0 {
		return fmt.Sprintf("low entropy (%.1f bits per character)", h)
	}
	return ""
}

// ExportYAML renders the merged configuration (file entries, database entries and users;
// never a user's token hash) as one YAML document. A worker stored in the database
// exports its token hash (masked unless includeSecrets), never a token. Without includeSecrets every value the
// placement table marks secret reads as MaskedValue — the same table MaskEntryValue masks
// the audit rows with.
func ExportYAML(cfg *Config, includeSecrets bool) ([]byte, error) {
	if cfg == nil {
		return nil, fmt.Errorf("export config: nil config")
	}
	out, err := yaml.Marshal(CanonicalConfig(cfg))
	if err != nil {
		return nil, fmt.Errorf("export config: %w", err)
	}
	var tree any
	if err := yaml.Unmarshal(out, &tree); err != nil {
		return nil, fmt.Errorf("export config: %w", err)
	}
	if !includeSecrets {
		tree = maskTree(tree, nil)
	}
	masked, err := yaml.Marshal(tree)
	if err != nil {
		return nil, fmt.Errorf("export config: %w", err)
	}
	return masked, nil
}
