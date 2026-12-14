package config

import (
	"slices"
	"strings"
	"testing"
)

// FixedRestartEntryPaths is the console's "takes effect after a restart" class for the
// fields it can write before they exist: every path is a whole `server.<field>` entry the
// placement table classes db-restart (so a store-mode write stages it), the set does not
// depend on the configuration, and neither a hot field nor a value-graded map entry
// (`runners.<key>`) is in it.
func TestFixedRestartEntryPaths(t *testing.T) {
	t.Parallel()
	paths := FixedRestartEntryPaths()
	if len(paths) == 0 {
		t.Fatal("no paths, want the fixed server keys of the restart class")
	}
	if !slices.Contains(paths, "server.web_base_url") {
		t.Fatalf("paths=%v, want server.web_base_url", paths)
	}
	for _, p := range paths {
		if !strings.HasPrefix(p, "server.") || strings.Contains(p, "*") {
			t.Fatalf("path %q is not a fixed server key", p)
		}
		if !RestartEntryPath(p) {
			t.Fatalf("path %q is not restart-class", p)
		}
	}
	if slices.Contains(paths, "server.max_job_timeout_sec") {
		t.Fatalf("paths=%v, want no hot field", paths)
	}
	if slices.Contains(paths, "runners.*") || slices.Contains(paths, "pty") {
		t.Fatalf("paths=%v, want no map entry or top-level section", paths)
	}
	if !slices.IsSorted(paths) {
		t.Fatalf("paths=%v, want sorted", paths)
	}
}
