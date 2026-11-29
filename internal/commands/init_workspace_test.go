package commands

import (
	"testing"
)

// setTestHome points os.UserHomeDir() at a temp dir on both platforms (HOME on
// unix, USERPROFILE on Windows) so the default workspace is never created in the
// developer's real home.
func setTestHome(t *testing.T, home string) {
	t.Helper()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
}
