package config

import (
	"os"
	"path/filepath"
	"strings"
)

// ExpandHome expands a leading tilde to the user's home directory: "~" alone, "~/…"
// and — because a Windows operator types it that way — "~\…". Anything else is
// returned unchanged: in particular "~user" is NOT supported (no other account's
// home is resolvable here) and keeps its literal spelling, which makes the caller's
// existence check fail with the operator's own text instead of a silently wrong
// path. A home directory that cannot be resolved also leaves the path as written.
//
// It is the ONE tilde expander of the config layer: worker roots (roots[].to) run
// through it at load time, so MapRoot, `worker doctor` and `config validate worker`
// all see the same absolute path without rewriting worker.yaml.
func ExpandHome(p string) string {
	home, err := os.UserHomeDir()
	if err != nil {
		return p
	}
	return expandHomeIn(p, home)
}

// expandHomeIn is ExpandHome with an explicit home (tests pin it; hookrelay-style
// callers that already resolved the home use it directly).
func expandHomeIn(p, home string) string {
	if home == "" {
		return p
	}
	if p == "~" {
		return home
	}
	if strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		return filepath.Join(home, p[2:])
	}
	return p
}
