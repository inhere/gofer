package hookrelay

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/inhere/gofer/hooks"
	"github.com/inhere/gofer/internal/i18n"
)

// ourCommandPrefix identifies hook entries owned by gofer inside a user's
// hook config, so install/remove never touch entries from other tools.
const ourCommandPrefix = "gofer hook"

const trackerPrimePrefix = "gofer repo prime --hook-json"
const trackerPrimeCommand = trackerPrimePrefix

func trackerPrimeCommandFor(agent string) string {
	return trackerPrimePrefix + " --agent " + agent
}

// InstallTrackerPrime merges only the tracker SessionStart command under root,
// leaving every other hook alone.
func InstallTrackerPrime(agent, root string) (bool, error) {
	path, err := ConfigFileFor(agent, root)
	if err != nil {
		return false, err
	}
	return InstallTrackerPrimeAt(agent, path)
}

// InstallTrackerPrimeAt merges only the tracker SessionStart command into an
// explicit hook config file path (needed when user-level and project-level
// relative paths differ, such as agy's ~/.gemini/config/hooks.json vs .agents/hooks.json).
func InstallTrackerPrimeAt(agent, path string) (bool, error) {
	if agent == AgentAgy {
		return installAgyTrackerPrime(path)
	}
	doc := map[string]any{}
	raw, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	if len(bytes.TrimSpace(raw)) != 0 {
		if err := json.Unmarshal(raw, &doc); err != nil {
			return false, fmt.Errorf("invalid hook JSON %s: %w", path, err)
		}
	}
	hookMap, _ := doc["hooks"].(map[string]any)
	if hookMap == nil {
		hookMap = map[string]any{}
	}
	changed := false
	entries, _ := hookMap["SessionStart"].([]any)
	found := false
	for _, entry := range entries {
		group, _ := entry.(map[string]any)
		hooks, _ := group["hooks"].([]any)
		for _, hook := range hooks {
			item, _ := hook.(map[string]any)
			if cmd, _ := item["command"].(string); cmd == trackerPrimeCommandFor(agent) {
				found = true
			}
		}
	}
	if !found {
		entries = append(entries, map[string]any{"matcher": "", "hooks": []any{map[string]any{"type": "command", "command": trackerPrimeCommandFor(agent)}}})
		changed = true
	}
	if !changed {
		return false, nil
	}
	hookMap["SessionStart"] = entries
	doc["hooks"] = hookMap
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return false, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return false, err
	}
	return true, os.WriteFile(path, append(out, '\n'), 0o644)
}

// RemoveTrackerPrime removes only gofer's SessionStart memory command under root.
// Relay hooks and foreign entries remain untouched, so --remove --prime-only is safe
// to use on a configuration that also has the full hook installation.
func RemoveTrackerPrime(agent, root string) (bool, error) {
	path, err := ConfigFileFor(agent, root)
	if err != nil {
		return false, err
	}
	return RemoveTrackerPrimeAt(agent, path)
}

// RemoveTrackerPrimeAt removes only gofer's SessionStart memory command from path.
func RemoveTrackerPrimeAt(agent, path string) (bool, error) {
	if agent == AgentAgy {
		return removeAgyTrackerPrime(path)
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	doc := map[string]any{}
	if len(bytes.TrimSpace(raw)) != 0 {
		if err := json.Unmarshal(raw, &doc); err != nil {
			return false, fmt.Errorf("invalid hook JSON %s: %w", path, err)
		}
	}
	hookMap, _ := doc["hooks"].(map[string]any)
	entries, _ := hookMap["SessionStart"].([]any)
	kept, removed := dropTrackerPrime(entries)
	if !removed {
		return false, nil
	}
	if len(kept) == 0 {
		delete(hookMap, "SessionStart")
	} else {
		hookMap["SessionStart"] = kept
	}
	if len(hookMap) == 0 {
		delete(doc, "hooks")
	}
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return false, err
	}
	if err := os.WriteFile(path, append(out, '\n'), 0o644); err != nil {
		return false, err
	}
	return true, nil
}

func dropTrackerPrime(groups []any) (kept []any, removed bool) {
	for _, entry := range groups {
		group, _ := entry.(map[string]any)
		hooks, _ := group["hooks"].([]any)
		keptHooks := make([]any, 0, len(hooks))
		for _, hook := range hooks {
			item, _ := hook.(map[string]any)
			cmd, _ := item["command"].(string)
			if cmd == trackerPrimeCommandFor(AgentClaude) || cmd == trackerPrimeCommandFor(AgentCodex) || cmd == trackerPrimePrefix {
				removed = true
				continue
			}
			keptHooks = append(keptHooks, hook)
		}
		if len(keptHooks) == 0 && len(hooks) > 0 {
			continue
		}
		if group != nil {
			group["hooks"] = keptHooks
		}
		kept = append(kept, entry)
	}
	return kept, removed
}

func HasTrackerPrime(agent, root string) bool {
	path, err := ConfigFileFor(agent, root)
	if err != nil {
		return false
	}
	return HasTrackerPrimeAt(agent, path)
}

// HasTrackerPrimeAt reports whether path contains gofer's SessionStart prime hook.
func HasTrackerPrimeAt(agent, path string) bool {
	if agent == AgentAgy {
		return hasAgyTrackerPrime(path)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	var doc map[string]any
	if json.Unmarshal(raw, &doc) != nil {
		return false
	}
	hookMap, _ := doc["hooks"].(map[string]any)
	entries, _ := hookMap["SessionStart"].([]any)
	for _, entry := range entries {
		group, _ := entry.(map[string]any)
		hooks, _ := group["hooks"].([]any)
		for _, hook := range hooks {
			item, _ := hook.(map[string]any)
			if cmd, _ := item["command"].(string); cmd == trackerPrimeCommandFor(agent) {
				return true
			}
		}
	}
	return false
}

// InstallResult reports what the merge changed.
type InstallResult struct {
	Path     string
	Created  bool
	Added    int // gofer entries written
	Replaced int // previous gofer entries dropped before re-adding
	Removed  int // entries removed (--remove)
	Notes    []string
}

// TemplateFor returns the embedded hook fragment for agent.
func TemplateFor(agent string) ([]byte, error) {
	switch agent {
	case AgentClaude:
		return hooks.ClaudeSettings, nil
	case AgentCodex:
		return hooks.CodexHooks, nil
	case AgentOmp:
		return hooks.OmpExtension, nil
	case AgentAgy:
		return hooks.AgyHooks, nil
	}
	return nil, fmt.Errorf("hookrelay: no hook template for agent %q", agent)
}

// ConfigFileFor returns the hook config file for agent under dir: Claude Code
// reads hooks from <dir>/.claude/settings.json, Codex from <dir>/.codex/hooks.json,
// Antigravity from <dir>/.agents/hooks.json.
func ConfigFileFor(agent, dir string) (string, error) {
	switch agent {
	case AgentClaude:
		return filepath.Join(dir, ".claude", "settings.json"), nil
	case AgentCodex:
		return filepath.Join(dir, ".codex", "hooks.json"), nil
	case AgentOmp:
		return filepath.Join(dir, ".omp", "extensions", ompExtensionFile), nil
	case AgentJcode:
		// jcode has no project-level hook config: <dir> is a jcode home (JCODE_HOME)
		// whose config.toml holds the [hooks] table.
		return filepath.Join(dir, "config.toml"), nil
	case AgentAgy:
		return filepath.Join(dir, ".agents", "hooks.json"), nil
	}
	return "", fmt.Errorf("hookrelay: unsupported agent %q", agent)
}

// GlobalConfigFileFor returns the user-level hook config for agent given the
// user's home directory: the same file ConfigFileFor names for Claude / Codex,
// ~/.omp/agent/extensions/ for omp (PI_CODING_AGENT_DIR overrides ~/.omp/agent),
// ~/.jcode/config.toml for jcode (JCODE_HOME overrides ~/.jcode), and
// ~/.gemini/config/hooks.json for agy.
func GlobalConfigFileFor(agent, home string) (string, error) {
	switch agent {
	case AgentOmp:
		base := strings.TrimSpace(os.Getenv("PI_CODING_AGENT_DIR"))
		if base == "" {
			base = filepath.Join(home, ".omp", "agent")
		}
		return filepath.Join(base, "extensions", ompExtensionFile), nil
	case AgentJcode:
		base := strings.TrimSpace(os.Getenv("JCODE_HOME"))
		if base == "" {
			base = filepath.Join(home, ".jcode")
		}
		return filepath.Join(base, "config.toml"), nil
	case AgentAgy:
		return filepath.Join(home, ".gemini", "config", "hooks.json"), nil
	}
	return ConfigFileFor(agent, home)
}

// HasRelayHooks reports whether dir (a project root, or the home dir for
// the user level when global is false-equivalent callers pass the path from
// ConfigFileFor / GlobalConfigFileFor) already holds gofer's relay hooks for agent.
func HasRelayHooks(agent, dir string) bool {
	path, err := ConfigFileFor(agent, dir)
	if err != nil {
		return false
	}
	return hasRelayHooksAt(agent, path)
}

// HasRelayHooksAt is HasRelayHooks for an explicit config file path.
func HasRelayHooksAt(agent, path string) bool { return hasRelayHooksAt(agent, path) }

// Where gofer's relay hook for an agent was found (FindRelayHooks).
const (
	// RelayHooksNone: installed at neither level gofer writes to.
	RelayHooksNone = ""
	// RelayHooksProject: under the project root (`gofer init hooks -p`).
	RelayHooksProject = "project"
	// RelayHooksUser: the user's own config (the default `gofer init hooks`, ~/.claude/settings.json).
	RelayHooksUser = "user"
)

// FindRelayHooks reports where gofer's relay hooks for agent are installed: RelayHooksProject,
// RelayHooksUser or RelayHooksNone. An agent's SessionStart hook fires from either level, so a
// check that looks at the project alone reports a missing hook for the common user-level install
// (`gofer init hooks`). known is false when the agent's hook config paths cannot be
// resolved at all, i.e. nothing can be said about this agent.
func FindRelayHooks(agent, root string) (level string, known bool) {
	home, homeErr := os.UserHomeDir()
	globalPath, globalErr := "", error(nil)
	if homeErr == nil {
		globalPath, globalErr = GlobalConfigFileFor(agent, home)
	}
	if _, err := ConfigFileFor(agent, root); err != nil && globalErr != nil {
		return RelayHooksNone, false
	}
	// jcode reads one user-level config.toml only: a project directory means nothing to it.
	if agent != AgentJcode && root != "" && HasRelayHooks(agent, root) {
		return RelayHooksProject, true
	}
	if globalErr == nil && hasRelayHooksAt(agent, globalPath) {
		return RelayHooksUser, true
	}
	return RelayHooksNone, true
}

func hasRelayHooksAt(agent, path string) bool {
	raw, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	switch agent {
	case AgentOmp:
		return bytes.Contains(raw, []byte(OmpExtensionMarker))
	case AgentJcode:
		for _, line := range strings.Split(string(raw), "\n") {
			if _, val, ok := jcodeHookLine(line); ok && isOurJcodeCommand(val) {
				return true
			}
		}
		return false
	case AgentAgy:
		return hasAgyRelayHooksAt(path)
	}
	var doc map[string]any
	if json.Unmarshal(raw, &doc) != nil {
		return false
	}
	hookMap, _ := doc["hooks"].(map[string]any)
	for _, entries := range hookMap {
		list, _ := entries.([]any)
		if _, dropped := stripOurs(list); dropped > 0 {
			return true
		}
	}
	return false
}

// Install merges agent's embedded hook fragment into the JSON file at path
// (created when absent): every gofer-owned entry is first dropped, then the
// template entries appended, so the call is idempotent and never duplicates.
// Other tools' hook entries and unrelated top-level keys are preserved. With
// remove=true only the drop happens. force lets an unparsable existing file be
// replaced instead of aborting.
func Install(agent, path string, remove, force bool) (InstallResult, error) {
	switch agent {
	case AgentOmp:
		return installOmp(path, remove, force)
	case AgentJcode:
		return installJcode(path, remove, force)
	case AgentAgy:
		return installAgy(path, remove, force)
	}
	tmpl, err := TemplateFor(agent)
	if err != nil {
		return InstallResult{}, err
	}
	var want map[string]any
	if err := json.Unmarshal(tmpl, &want); err != nil {
		return InstallResult{}, fmt.Errorf("hookrelay: embedded template for %s is invalid: %w", agent, err)
	}
	res := InstallResult{Path: path}
	doc := map[string]any{}
	raw, err := os.ReadFile(path)
	switch {
	case err == nil:
		if len(bytes.TrimSpace(raw)) > 0 {
			if uerr := json.Unmarshal(raw, &doc); uerr != nil {
				if !force {
					return res, fmt.Errorf("%s is not valid JSON (%v); fix it or pass --force to replace it", path, uerr)
				}
				res.Notes = append(res.Notes, "existing file was not valid JSON and has been replaced (--force)")
				doc = map[string]any{}
			}
		}
	case errors.Is(err, os.ErrNotExist):
		if remove {
			res.Notes = append(res.Notes, "nothing to remove: file does not exist")
			return res, nil
		}
		res.Created = true
	default:
		return res, fmt.Errorf("read %s: %w", path, err)
	}

	// hooks.<Event>[] merge.
	hooksAny, _ := doc["hooks"].(map[string]any)
	if hooksAny == nil {
		hooksAny = map[string]any{}
	}
	wantHooks, _ := want["hooks"].(map[string]any)
	for event, wantEntries := range wantHooks {
		existing, _ := hooksAny[event].([]any)
		kept, dropped := stripOurs(existing)
		if remove {
			res.Removed += dropped
		} else {
			res.Replaced += dropped
			wl, _ := wantEntries.([]any)
			kept = append(kept, wl...)
			res.Added += len(wl)
		}
		if len(kept) == 0 {
			delete(hooksAny, event)
		} else {
			hooksAny[event] = kept
		}
	}
	// Also strip gofer entries from events the template no longer lists.
	for event, entries := range hooksAny {
		if _, inTemplate := wantHooks[event]; inTemplate {
			continue
		}
		list, _ := entries.([]any)
		kept, dropped := stripOurs(list)
		if dropped > 0 {
			res.Removed += dropped
			if len(kept) == 0 {
				delete(hooksAny, event)
			} else {
				hooksAny[event] = kept
			}
		}
	}
	if len(hooksAny) == 0 {
		delete(doc, "hooks")
	} else {
		doc["hooks"] = hooksAny
	}

	// env merge (Claude template): set absent keys; never clobber a user value.
	if wantEnv, ok := want["env"].(map[string]any); ok {
		env, _ := doc["env"].(map[string]any)
		if env == nil {
			env = map[string]any{}
		}
		for k, v := range wantEnv {
			cur, has := env[k]
			switch {
			case remove:
				if has && fmt.Sprint(cur) == fmt.Sprint(v) {
					delete(env, k)
				}
			case !has:
				env[k] = v
			case fmt.Sprint(cur) != fmt.Sprint(v):
				res.Notes = append(res.Notes, fmt.Sprintf("env %s already set to %v (kept; template wants %v)", k, cur, v))
			}
		}
		if len(env) == 0 {
			delete(doc, "env")
		} else {
			doc["env"] = env
		}
	}

	if remove && len(doc) == 0 && !res.Created {
		// Leave an empty object rather than deleting the user's file.
		doc = map[string]any{}
	}
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return res, fmt.Errorf("encode %s: %w", path, err)
	}
	out = append(out, '\n')
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return res, fmt.Errorf("mkdir for %s: %w", path, err)
	}
	if err := os.WriteFile(path, out, 0o644); err != nil {
		return res, fmt.Errorf("write %s: %w", path, err)
	}
	return res, nil
}

// stripOurs removes gofer-owned hook entries from a hooks.<Event> array. An
// entry mixing gofer and foreign hooks keeps the foreign ones. dropped counts
// gofer entries (or partial entries) removed.
func stripOurs(entries []any) (kept []any, dropped int) {
	for _, e := range entries {
		m, ok := e.(map[string]any)
		if !ok {
			kept = append(kept, e)
			continue
		}
		hs, _ := m["hooks"].([]any)
		var foreign []any
		ours := 0
		for _, h := range hs {
			hm, ok := h.(map[string]any)
			if ok && isOurCommand(hm["command"]) {
				ours++
				continue
			}
			foreign = append(foreign, h)
		}
		if ours == 0 {
			kept = append(kept, e)
			continue
		}
		dropped++
		if len(foreign) > 0 {
			nm := map[string]any{}
			for k, v := range m {
				nm[k] = v
			}
			nm["hooks"] = foreign
			kept = append(kept, nm)
		}
	}
	return kept, dropped
}

func isOurCommand(v any) bool {
	s, ok := v.(string)
	if !ok {
		return false
	}
	s = strings.TrimSpace(s)
	return s == ourCommandPrefix || strings.HasPrefix(s, ourCommandPrefix+" ")
}

// PostInstallNotes is PostInstallNotesIn in the CLI's language (i18n.FromEnv).
func PostInstallNotes(agent string) []string {
	return PostInstallNotesIn(i18n.FromEnv(), agent)
}

// PostInstallNotesIn are the agent-specific reminders printed after install, in lang.
func PostInstallNotesIn(lang i18n.Lang, agent string) []string {
	texts := func(keys ...string) []string {
		out := make([]string, 0, len(keys))
		for _, key := range keys {
			out = append(out, i18n.T(lang, key))
		}
		return out
	}
	switch agent {
	case AgentCodex:
		return texts(
			"cli.setup.hooks.hook_note_codex_hooks",
			"cli.setup.hooks.hook_note_codex_trust",
		)
	case AgentOmp:
		return texts(
			"cli.setup.hooks.hook_note_omp_extension",
			"cli.setup.hooks.hook_note_omp_handler",
		)
	case AgentJcode:
		return texts(
			"cli.setup.hooks.hook_note_jcode_fire_forget",
			"cli.setup.hooks.hook_note_jcode_no_project",
		)
	case AgentClaude:
		return texts(
			"cli.setup.hooks.hook_note_claude_wait",
			"cli.setup.hooks.hook_note_claude_permission",
			"cli.setup.hooks.hook_note_claude_question",
		)
	case AgentAgy:
		return texts(
			"cli.setup.hooks.hook_note_agy_scope",
			"cli.setup.hooks.hook_note_agy_limits",
		)
	}
	return nil
}
