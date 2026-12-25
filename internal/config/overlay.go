package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	yaml "github.com/goccy/go-yaml"
)

// ProjectOverlayName is the per-project thin config file (E29/D1). It lives in
// the project dir and carries ONLY preference fields — server/storage/host_path/
// container_path 与准入字段 (allowed_agents/allowed_runners/allow_exec) 一律不在此
// (D2: 准入真源在全局 config, overlay 不得放权).
const ProjectOverlayName = ".gofer.project.yaml"

// ProjectOverlay is the decoded .gofer.project.yaml (D5 白名单). Every field is a
// pointer so "absent" (nil) is distinguishable from a zero value — only non-nil
// fields override the global ProjectConfig (D8).
type ProjectOverlay struct {
	// Key is the project's self-identifier (xu64.15): the primary source `--project
	// auto` uses to resolve the current dir to a project key WITHOUT a central round
	// trip. It is decode-only — never merged into ProjectConfig (a dir 自我标识, not a
	// project setting), so MergeProjectConfig ignores it. Not a准入/server key, so it
	// is absent from forbiddenOverlayKeys (blacklist) and needs no allow-list entry.
	Key               *string `yaml:"key"`
	ExchangeSubdir    *string `yaml:"exchange_subdir"`
	ResultSubdir      *string `yaml:"result_subdir"`
	DefaultAgent      *string `yaml:"default_agent"`
	MaxConcurrentJobs *int    `yaml:"max_concurrent_jobs"`
	CaptureDiff       *bool   `yaml:"capture_diff"`
	NotifyEnabled     *bool   `yaml:"notify_enabled"`
}

type projectOverlayRuntime struct {
	before ProjectConfig
	after  ProjectConfig
	fields ProjectOverlay
}

// UnmarshalYAML mirrors ProjectConfig's capture_diff compatibility boundary so
// a thin project overlay can use auto/on/off as well as the legacy bool form.
func (p *ProjectOverlay) UnmarshalYAML(data []byte) error {
	type plain ProjectOverlay
	var raw map[string]any
	if err := yaml.Unmarshal(data, &raw); err != nil {
		return err
	}
	value, present := raw["capture_diff"]
	delete(raw, "capture_diff")
	b, err := yaml.Marshal(raw)
	if err != nil {
		return err
	}
	var decoded plain
	if err := yaml.Unmarshal(b, &decoded); err != nil {
		return err
	}
	*p = ProjectOverlay(decoded)
	if !present {
		return nil
	}
	v, err := decodeCaptureDiff(value)
	if err != nil {
		return err
	}
	p.CaptureDiff = v
	return nil
}

// forbiddenOverlayKeys are top-level keys that must NOT appear in an overlay
// (D2/D5). Presence is a config mistake → warn (not fatal): a project author
// cannot self-grant 准入 nor redefine the注册锚/server.
var forbiddenOverlayKeys = []string{
	"server", "storage", "projects", "agents", "runners",
	"host_path", "container_path",
	"allowed_agents", "allowed_runners", "allow_exec",
}

// MergeProjectConfig returns base with every non-nil overlay field applied (D8).
// Slice/准入/注册锚 fields are never touched (they are absent from ProjectOverlay).
func MergeProjectConfig(base ProjectConfig, ov ProjectOverlay) ProjectConfig {
	if ov.ExchangeSubdir != nil {
		base.ExchangeSubdir = *ov.ExchangeSubdir
	}
	if ov.ResultSubdir != nil {
		base.ResultSubdir = *ov.ResultSubdir
	}
	if ov.DefaultAgent != nil {
		base.DefaultAgent = *ov.DefaultAgent
	}
	if ov.MaxConcurrentJobs != nil {
		base.MaxConcurrentJobs = *ov.MaxConcurrentJobs
	}
	if ov.CaptureDiff != nil {
		base.CaptureDiff = ov.CaptureDiff
	}
	if ov.NotifyEnabled != nil {
		base.NotifyEnabled = ov.NotifyEnabled
	}
	return base
}

// ApplyProjectOverlays merges each project's .gofer.project.yaml into
// cfg.Projects IN PLACE (D6). Read dir = cfg.ExecPath(p) (D10, supersedes the
// original D4 ContainerPath||HostPath): the overlay is read from the SAME
// execution-root the rest of the gofer process uses (host_path by default, or
// container_path under server.path_view=container), so overlay lookup can never
// diverge from the execution chain. A missing file is skipped silently; a decode
// error or forbidden key appends a warning but never aborts (one bad project
// overlay must not take down serve). Returns the warnings for the caller to log.
func ApplyProjectOverlays(cfg *Config) []string {
	var warns []string
	for key, p := range cfg.Projects {
		dir := cfg.ExecPath(p)
		if dir == "" {
			continue
		}
		path := filepath.Join(dir, ProjectOverlayName)
		data, err := os.ReadFile(path)
		if err != nil {
			if !os.IsNotExist(err) {
				warns = append(warns, fmt.Sprintf("project %q: read overlay %s: %v (using global)", key, path, err))
			}
			continue // 不存在 → 纯走全局定义 (D9 向后兼容)
		}
		warns = append(warns, detectForbiddenOverlayKeys(key, data)...)
		var ov ProjectOverlay
		if err := yaml.Unmarshal(data, &ov); err != nil {
			warns = append(warns, fmt.Sprintf("project %q: decode overlay %s: %v (skipped)", key, path, err))
			continue
		}
		merged := MergeProjectConfig(p, ov)
		if cfg.projectOverlays == nil {
			cfg.projectOverlays = map[string]projectOverlayRuntime{}
		}
		cfg.projectOverlays[key] = projectOverlayRuntime{before: p, after: merged, fields: ov}
		cfg.Projects[key] = merged
	}
	return warns
}

// ProjectKeyFromDir reads dir/.gofer.project.yaml and returns its `key:` self-
// identifier (xu64.15), trimmed. It is the primary `--project auto` resolution
// source — client (thin MCP, no cfg) and standalone both use it, so it takes no
// Config. A missing file → ("", nil) (unregistered dir is not an error); a decode
// error → ("", err); a file without `key:` → ("", nil).
func ProjectKeyFromDir(dir string) (string, error) {
	b, err := os.ReadFile(filepath.Join(dir, ProjectOverlayName))
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var ov ProjectOverlay
	if err := yaml.Unmarshal(b, &ov); err != nil {
		return "", err
	}
	if ov.Key != nil {
		return strings.TrimSpace(*ov.Key), nil
	}
	return "", nil
}

// detectForbiddenOverlayKeys decodes the overlay loosely and warns on any
// forbidden top-level key (D2/D5). The forbidden key is otherwise ignored
// (ProjectOverlay has no field for it), so this only surfaces the mistake.
func detectForbiddenOverlayKeys(key string, data []byte) []string {
	var raw map[string]any
	if err := yaml.Unmarshal(data, &raw); err != nil {
		return nil // 真正的解码错误由调用方的 strict 解码报告
	}
	var warns []string
	for _, k := range forbiddenOverlayKeys {
		if _, ok := raw[k]; ok {
			warns = append(warns, fmt.Sprintf("project %q: overlay key %q is not allowed (admission and server keys stay global, D2) — ignored", key, k))
		}
	}
	return warns
}
