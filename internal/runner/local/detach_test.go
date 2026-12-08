package local

import "testing"

// Only gofer itself may let its descendants break away from a job's containment; a
// shell, an agent or a dev server must stay inside so a timeout ends all of it.
func TestSelfDetachingOnlyForTheGoferBinary(t *testing.T) {
	cases := map[string]bool{
		`C:\tools\gofer.exe`:                    true,
		`D:\tmp\gofer-release\dist\GOFER.EXE`:   true,
		"/usr/local/bin/gofer":                  true,
		`C:\Program Files\Git\usr\bin\bash.exe`: false,
		`C:\Python\python.exe`:                  false,
		"/usr/bin/gofer-helper":                 false,
		"sh":                                    false,
		"":                                      false,
	}
	for path, want := range cases {
		if got := selfDetaching(path); got != want {
			t.Errorf("selfDetaching(%q) = %v, want %v", path, got, want)
		}
	}
}
