package servicemgr

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/daemon"
)

// FindServerUsingExe reports the managed serve registration whose program file is
// exe, if one is readable. It scans <config-dir>/run/service/*.json of each given
// directory (default: the effective config dir and ~/.config/gofer) and compares
// with daemon.SameExecutable, which follows the file identity (case-insensitive and
// 8.3 short names on Windows, hard links and symlinks elsewhere).
//
// Limit: only registrations stored under the given config dirs are visible. A server
// registered under another config dir is not found.
func FindServerUsingExe(exe string, configDirs ...string) (Spec, bool) {
	if exe == "" {
		return Spec{}, false
	}
	if len(configDirs) == 0 {
		configDirs = defaultConfigDirs()
	}
	seen := map[string]bool{}
	for _, dir := range configDirs {
		if dir == "" || seen[dir] {
			continue
		}
		seen[dir] = true
		entries, err := os.ReadDir(filepath.Join(dir, "run", "service"))
		if err != nil {
			continue
		}
		for _, e := range entries {
			name := e.Name()
			if e.IsDir() || !strings.HasSuffix(name, ".json") || strings.HasSuffix(name, ".state.json") {
				continue
			}
			spec, err := LoadSpec(filepath.Join(dir, "run", "service", name))
			if err != nil || spec.EffectiveKind() != KindServe {
				continue
			}
			if daemon.SameExecutable(spec.Exe, exe) {
				return spec, true
			}
		}
	}
	return Spec{}, false
}

func defaultConfigDirs() []string {
	var dirs []string
	if dir, err := config.ConfigDir(); err == nil {
		dirs = append(dirs, dir)
	}
	if home, err := os.UserHomeDir(); err == nil {
		dirs = append(dirs, filepath.Join(home, ".config", config.DefaultConfigDirName))
	}
	return dirs
}
