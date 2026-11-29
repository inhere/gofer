package config

import (
	"fmt"
	"os"

	yaml "github.com/goccy/go-yaml"
)

// LoadMerged is Load with the entries stored in the database layered over the file
// (配置入库 P2 T3). The order is
//
//	decodeConfig → applyConfigExtends → ApplyEntries → ApplyDefaults (authored snapshot) →
//	validate (refs on)
//
// so a stored entry is authored like a written one, while defaults, project overlays and
// runtime injections stay out of `authored`. The caller continues with overlays →
// ApplyStoredCallers → agent.Resolve → InjectDefaultProject.
//
// entries == nil means "no entries were read": a plain file load. A file that carries the
// `config_store` marker and was loaded that way is a PARTIAL configuration, so its
// reference checks are skipped (validateWith refs=false, see validate_refs.go) — the merged
// load, with a non-nil entries slice (possibly empty), validates everything. Without a
// marker the load is exactly the file load of old: Load is LoadMerged(path, nil).
func LoadMerged(path string, entries []Entry) (*Config, string, error) {
	if IsClientRunMode() && path == "" && os.Getenv(EnvConfigPath) == "" {
		cfg := &Config{}
		ApplyDefaults(cfg)
		return cfg, "", nil
	}
	resolved, err := Resolve(path)
	if err != nil {
		return nil, "", err
	}

	cfg := &Config{}
	if resolved == "" {
		ApplyDefaults(cfg)
		return cfg, "", nil
	}

	return loadFile(resolved, os.ReadFile, entries)
}

// loadFile is Load's body for a resolved path, reading files through read.
func loadFile(path string, read func(string) ([]byte, error), entries []Entry) (*Config, string, error) {
	cfg := &Config{}
	data, err := read(path)
	if err != nil {
		// An explicit --config that does not exist yet is treated as a fresh
		// config to be created (e.g. by `project add`): return a defaulted empty
		// Config but keep the path so callers write back to it.
		if os.IsNotExist(err) {
			if err := ApplyEntries(cfg, entries); err != nil {
				return nil, path, fmt.Errorf("invalid stored configuration: %w", err)
			}
			ApplyDefaults(cfg)
			return cfg, path, nil
		}
		return nil, path, fmt.Errorf("read config %s: %w", path, err)
	}
	// gofer-arsj: the main file may `include` fragment files, each holding whole
	// top-level sections; decodeConfig merges them and records where each lives.
	cfg, err = decodeConfig(path, data, read)
	if err != nil {
		return nil, path, err
	}
	if err := cfg.recordSources(path, data, read); err != nil {
		return nil, path, err
	}
	refs := entries != nil || !cfg.HasStoreMarker()
	cfg.storeMerged = entries != nil && cfg.HasStoreMarker()
	if len(entries) == 0 {
		// gofer-arsj: `extends: builtin` agents start from the built-in template; which
		// keys they wrote is read from the file holding the agents section.
		if err := applyConfigExtendsWith(cfg, path, data, read, !refs); err != nil {
			return nil, path, fmt.Errorf("invalid config %s: %w", cfg.SectionFile("agents"), err)
		}
	} else {
		if err := ApplyEntries(cfg, entries); err != nil {
			return nil, path, fmt.Errorf("invalid stored configuration: %w", err)
		}
		// An agent may extend one that lives on the other side (file ↔ database), so the
		// extends pass runs over the merged agents.
		if err := applyMergedExtends(cfg, path, data, read, entries); err != nil {
			return nil, path, fmt.Errorf("invalid config %s: %w", cfg.SectionFile("agents"), err)
		}
	}

	ApplyDefaults(cfg)
	if err := validateWith(cfg, refs); err != nil {
		if len(entries) > 0 {
			return nil, path, fmt.Errorf("invalid config %s (merged with %d stored entries): %w", path, len(entries), err)
		}
		return nil, path, fmt.Errorf("invalid config %s: %w", path, err)
	}
	return cfg, path, nil
}

// recordSources notes which entries the file(s) declare and the store marker id, from the
// raw documents (main file and include fragments).
func (c *Config) recordSources(path string, data []byte, read func(string) ([]byte, error)) error {
	raws := [][]byte{data}
	if c.sources != nil {
		for _, f := range c.sources.files {
			b, err := read(f)
			if err != nil {
				return fmt.Errorf("read config %s: %w", f, err)
			}
			raws = append(raws, b)
		}
	}
	c.recordFileEntries(raws...)
	return nil
}

// applyConfigExtendsWith is applyConfigExtends, tolerating a missing agent base when lenient.
func applyConfigExtendsWith(cfg *Config, mainPath string, mainData []byte, read func(string) ([]byte, error), lenient bool) error {
	if !lenient {
		return applyConfigExtends(cfg, mainPath, mainData, read)
	}
	raw, err := agentsRaw(cfg, mainPath, mainData, read)
	if err != nil {
		return err
	}
	return applyAgentExtends(cfg.Agents, raw, true)
}

// agentsRaw returns the raw document of the file holding the agents section.
func agentsRaw(cfg *Config, mainPath string, mainData []byte, read func(string) ([]byte, error)) ([]byte, error) {
	if f := cfg.SectionFile("agents"); f != "" && f != mainPath {
		return read(f)
	}
	return mainData, nil
}

// applyMergedExtends resolves `extends` over the agents of the merged configuration. The
// "which keys did the agent write" document is the agents section of the file plus the
// stored agent entries that are effective.
func applyMergedExtends(cfg *Config, mainPath string, mainData []byte, read func(string) ([]byte, error), entries []Entry) error {
	raw, err := agentsRaw(cfg, mainPath, mainData, read)
	if err != nil {
		return err
	}
	var doc struct {
		Agents map[string]map[string]any `yaml:"agents"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return fmt.Errorf("decode agents: %w", err)
	}
	if doc.Agents == nil {
		doc.Agents = map[string]map[string]any{}
	}
	for _, e := range entries {
		ref, err := parseEntryPath(e.Path)
		if err != nil || !ref.isMap || ref.segs[0] != "agents" || cfg.EntrySource(e.Path) != EntrySourceDB {
			continue
		}
		var body map[string]any
		if err := yaml.Unmarshal([]byte(e.ValueYAML), &body); err != nil {
			continue
		}
		doc.Agents[ref.key] = body
	}
	merged, err := yaml.Marshal(doc)
	if err != nil {
		return err
	}
	return ApplyAgentExtends(cfg.Agents, merged)
}
