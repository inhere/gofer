package config

import (
	"path/filepath"
	"testing"
)

func TestIsDefaultLookupPath(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(EnvConfigDir, dir)
	t.Setenv(EnvConfigPath, "")

	defaultPath := filepath.Join(dir, "config.yaml")
	if !IsDefaultLookupPath(defaultPath) {
		t.Fatalf("%s should be the default lookup path", defaultPath)
	}
	if IsDefaultLookupPath(filepath.Join(dir, ".gofer.yaml")) {
		t.Fatal("a project-level .gofer.yaml is not found from any directory")
	}

	// $GOFER_CONFIG takes over the lookup chain's first tier: a file written
	// there is the one every directory reads.
	envPath := filepath.Join(t.TempDir(), "picked.yaml")
	t.Setenv(EnvConfigPath, envPath)
	if !IsDefaultLookupPath(envPath) {
		t.Fatalf("%s (from $%s) should be the default lookup path", envPath, EnvConfigPath)
	}
	if IsDefaultLookupPath(defaultPath) {
		t.Fatalf("%s is no longer what the CLI reads while $%s is set", defaultPath, EnvConfigPath)
	}
}
