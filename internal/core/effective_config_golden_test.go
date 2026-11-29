package core

import (
	"bytes"
	"flag"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	yaml "github.com/goccy/go-yaml"

	configtmpl "github.com/inhere/gofer/config"
	"github.com/inhere/gofer/internal/agent"
	"github.com/inhere/gofer/internal/config"
)

// T1 (config-into-db P2/P3) safety net: in FILE mode (no store marker) the effective
// configuration serve starts with must not change when the loading path is rebuilt
// (T3: config.LoadMerged). Each case runs the same chain serve uses — Load → project
// overlays → ApplyStoredCallers (no stored rows) → agent.Resolve → InjectDefaultProject —
// normalizes the result (secrets masked, temp paths replaced, injected agent templates
// reduced to their keys) and compares it with testdata/effective/<case>.golden.yaml.
// Refresh deliberately with `go test ./internal/core -run TestEffectiveConfigGolden -update`.

var updateEffectiveGolden = flag.Bool("update", false, "rewrite testdata/effective golden files")

// goldenDetector reports a fixed set of agent keys as installed, so the injected
// built-in templates are the same on every machine.
type goldenDetector map[string]bool

func (d goldenDetector) Detect(agents map[string]config.AgentConfig) map[string]agent.DetectResult {
	out := make(map[string]agent.DetectResult, len(agents))
	for key := range agents {
		out[key] = agent.DetectResult{Available: d[key]}
	}
	return out
}

// effectiveView is what the golden file records.
type effectiveView struct {
	Config           any      `yaml:"config"`
	InjectedAgents   []string `yaml:"injected_agents"`
	InjectedProjects []string `yaml:"injected_projects"`
	OverlayWarnings  []string `yaml:"overlay_warnings"`
	CallerWarnings   []string `yaml:"caller_warnings"`
	SourceFiles      []string `yaml:"source_files"`
}

func copyEffectiveCase(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(target, []byte(strings.ReplaceAll(string(b), "{{TMP}}", filepath.ToSlash(dst))), 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
}

var secretKeyRe = regexp.MustCompile(`(?i)token|secret|password|api_key|apikey`)

// normalize masks secret values, replaces the temp root and sorts nothing else: the yaml
// encoder already orders map keys.
func normalizeEffective(v any, parent string) any {
	switch x := v.(type) {
	case map[string]any:
		for k, val := range x {
			if s, ok := val.(string); ok && s != "" &&
				((secretKeyRe.MatchString(k) && !strings.HasSuffix(strings.ToLower(k), "_env")) || strings.EqualFold(parent, "env")) {
				x[k] = "***"
				continue
			}
			x[k] = normalizeEffective(val, k)
		}
		return x
	case []any:
		for i := range x {
			x[i] = normalizeEffective(x[i], parent)
		}
		return x
	case string:
		return x
	}
	return v
}

func scrub(s, tmp string) string {
	// Windows paths come back with backslashes: compare both sides in slash form.
	tmp = strings.ReplaceAll(tmp, `\`, "/")
	if slashed := strings.ReplaceAll(s, `\`, "/"); strings.Contains(slashed, tmp) {
		s = strings.ReplaceAll(slashed, tmp, "<TMP>")
	}
	return s
}

func scrubTree(v any, tmp string) any {
	switch x := v.(type) {
	case map[string]any:
		for k, val := range x {
			x[k] = scrubTree(val, tmp)
		}
		return x
	case []any:
		for i := range x {
			x[i] = scrubTree(x[i], tmp)
		}
		return x
	case string:
		return scrub(x, tmp)
	}
	return v
}

func scrubList(in []string, tmp string) []string {
	out := make([]string, 0, len(in))
	for _, s := range in {
		out = append(out, scrub(s, tmp))
	}
	slices.Sort(out)
	return out
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// effectiveChain runs the serve start-up chain on the config file at path.
func effectiveChain(t *testing.T, path, tmp string) []byte {
	t.Helper()
	cfg, _, err := config.Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	overlayWarn := config.ApplyProjectOverlays(cfg)
	res, err := config.ApplyStoredCallers(cfg, nil)
	if err != nil {
		t.Fatalf("ApplyStoredCallers: %v", err)
	}
	if err := config.Validate(cfg); err != nil {
		t.Fatalf("Validate after stored callers: %v", err)
	}
	cfg, _ = agent.Resolve(cfg, goldenDetector{"claude": true, "codex": true})
	config.InjectDefaultProject(cfg)

	injectedAgents := cfg.InjectedAgents()
	injectedProjects := cfg.InjectedProjects()

	raw, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var tree map[string]any
	if err := yaml.Unmarshal(raw, &tree); err != nil {
		t.Fatal(err)
	}
	// Injected agent templates are the agent package's data, not the loading path's:
	// keep only their keys so a template edit does not churn these goldens.
	if agents, ok := tree["agents"].(map[string]any); ok {
		for key := range injectedAgents {
			if _, has := agents[key]; has {
				agents[key] = "<injected template>"
			}
		}
	}
	// Injected projects (the built-in `default`) point at the default workspace.
	tree = scrubTree(normalizeEffective(tree, ""), tmp).(map[string]any)

	view := effectiveView{
		Config:           tree,
		InjectedAgents:   sortedKeys(injectedAgents),
		InjectedProjects: sortedKeys(injectedProjects),
		OverlayWarnings:  scrubList(overlayWarn, tmp),
		CallerWarnings:   scrubList(res.Warnings, tmp),
		SourceFiles:      scrubList(cfg.SourceFiles(), tmp),
	}
	out, err := yaml.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestEffectiveConfigGolden(t *testing.T) {
	cases, err := os.ReadDir(filepath.Join("testdata", "effective"))
	if err != nil {
		t.Fatal(err)
	}
	names := []string{"example"}
	for _, c := range cases {
		if c.IsDir() {
			names = append(names, c.Name())
		}
	}
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			tmp := filepath.ToSlash(t.TempDir())
			t.Setenv("GOFER_WORKSPACE", filepath.Join(tmp, "default-ws"))
			t.Setenv("GOFER_CONFIG_DIR", filepath.Join(tmp, "cfg-dir"))
			t.Setenv(config.EnvConfigPath, "")
			t.Setenv("GOFER_RUN_MODE", "")
			if name == "example" {
				if err := os.WriteFile(filepath.Join(tmp, "config.yaml"), []byte(configtmpl.ExampleYAML), 0o600); err != nil {
					t.Fatal(err)
				}
			} else {
				copyEffectiveCase(t, filepath.Join("testdata", "effective", name), tmp)
			}
			got := effectiveChain(t, filepath.Join(tmp, "config.yaml"), filepath.FromSlash(tmp))
			golden := filepath.Join("testdata", "effective", name+".golden.yaml")
			if *updateEffectiveGolden {
				if err := os.WriteFile(golden, got, 0o644); err != nil {
					t.Fatal(err)
				}
				return
			}
			want, err := os.ReadFile(golden)
			if err != nil {
				t.Fatalf("read golden (run with -update to create): %v", err)
			}
			// A Windows checkout (autocrlf) has CRLF goldens.
			want = bytes.ReplaceAll(want, []byte("\r\n"), []byte("\n"))
			if string(want) != string(got) {
				t.Errorf("effective config for %q changed (file mode must stay identical; refresh with -update only for an intended change)\n--- want\n%s\n--- got\n%s", name, want, got)
			}
		})
	}
}
