package commands

import "testing"

func TestSetConfigEnvCmd(t *testing.T) {
	if got, want := setConfigEnvCmd("windows", `D:\x\config.yaml`), `$env:GOFER_CONFIG="D:\x\config.yaml"`; got != want {
		t.Errorf("windows: got %q, want %q", got, want)
	}
	if got, want := setConfigEnvCmd("linux", "/h/config.yaml"), "export GOFER_CONFIG=/h/config.yaml"; got != want {
		t.Errorf("linux: got %q, want %q", got, want)
	}
}
