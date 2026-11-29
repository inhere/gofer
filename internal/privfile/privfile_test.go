package privfile

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/gookit/goutil/x/assert"
)

func TestSecureAndPrepareAreNoOpsOutsideWindows(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("non-Windows behavior")
	}
	p := filepath.Join(t.TempDir(), "f")
	assert.NoErr(t, os.WriteFile(p, []byte("x"), 0o600))
	assert.NoErr(t, Secure(p, Full))
	assert.NoErr(t, Prepare(p))
	assert.NoErr(t, Prepare(p+".absent"))
}

// On Windows the ACL has no inherited entry for broad groups after Secure, and a missing
// file is an error (never a silent pass).
func TestSecureRestrictsWindowsACL(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows ACL")
	}
	p := filepath.Join(t.TempDir(), "f")
	assert.NoErr(t, os.WriteFile(p, []byte("x"), 0o600))
	assert.NoErr(t, Secure(p, Full))
	out, err := exec.Command("icacls", p).CombinedOutput()
	assert.NoErr(t, err)
	text := string(out)
	assert.NotContains(t, text, "Authenticated Users")
	assert.False(t, strings.Contains(text, "BUILTIN\\Users"))
	assert.Err(t, Secure(p+".absent", Full))
}
