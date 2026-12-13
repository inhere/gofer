package servicemgr

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/inhere/gofer/internal/config"
)

func writeServeSpec(t *testing.T, configDir, name, exe string, kind Kind) {
	t.Helper()
	m, err := NewManager(configDir, name)
	if err != nil {
		t.Fatal(err)
	}
	spec := Spec{
		SchemaVersion: SpecSchema, Backend: BackendSystemdUser, Name: name, Owner: "o",
		Exe: exe, WorkDir: configDir, ConfigFile: filepath.Join(configDir, "config.yaml"),
		ConfigDir: configDir, RuntimeDir: filepath.Join(configDir, "run"), Kind: kind,
	}
	if kind == KindWorker {
		spec.ConfigFile = filepath.Join(configDir, config.WorkerConfigFileName)
		spec.Worker = WorkerOptions{ID: "w1", ConfigDir: configDir}
	}
	if err := os.MkdirAll(filepath.Dir(m.SpecPath()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := saveSpec(m.SpecPath(), spec); err != nil {
		t.Fatal(err)
	}
}

func TestFindServerUsingExe(t *testing.T) {
	cfg := t.TempDir()
	bin := filepath.Join(t.TempDir(), "gofer-bin")
	other := filepath.Join(t.TempDir(), "gofer-copy")
	for _, p := range []string{bin, other} {
		if err := os.WriteFile(p, []byte("x"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeServeSpec(t, cfg, DefaultName, bin, KindServe)

	if spec, ok := FindServerUsingExe(bin, cfg); !ok || spec.Name != DefaultName {
		t.Fatalf("shared exe not found: ok=%v spec=%+v", ok, spec)
	}
	if _, ok := FindServerUsingExe(other, cfg); ok {
		t.Fatal("a separate copy must not match")
	}
	if _, ok := FindServerUsingExe(bin, t.TempDir()); ok {
		t.Fatal("no registration in the dir must not match")
	}
	if _, ok := FindServerUsingExe("", cfg); ok {
		t.Fatal("empty exe must not match")
	}
}

func TestFindServerUsingExeIgnoresWorkerRegistration(t *testing.T) {
	cfg := t.TempDir()
	bin := filepath.Join(t.TempDir(), "gofer-bin")
	if err := os.WriteFile(bin, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeServeSpec(t, cfg, DefaultWorkerName("w1"), bin, KindWorker)
	if _, ok := FindServerUsingExe(bin, cfg); ok {
		t.Fatal("a worker registration is not the managed server")
	}
}
