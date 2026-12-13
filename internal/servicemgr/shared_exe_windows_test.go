//go:build windows

package servicemgr

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The registration may spell the path with other letter case than the worker's
// resolved executable; both name the same file.
func TestFindServerUsingExeWindowsCaseInsensitive(t *testing.T) {
	cfg := t.TempDir()
	bin := filepath.Join(t.TempDir(), "Gofer.exe")
	if err := os.WriteFile(bin, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeServeSpec(t, cfg, DefaultName, bin, KindServe)
	if _, ok := FindServerUsingExe(strings.ToUpper(bin), cfg); !ok {
		t.Fatal("case-differing path must match the registered binary")
	}
	if _, ok := FindServerUsingExe(strings.ToLower(bin), cfg); !ok {
		t.Fatal("lower-case path must match the registered binary")
	}
}
