package agent

import (
	"regexp"
	"testing"

	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/runner/ndjsonfilter"
)

func TestAgyBuiltinTemplate(t *testing.T) {
	cfg, _ := Resolve(&config.Config{}, newFake("agy", "agy-acp"))
	if !cfg.IsInjectedAgent("agy") || !cfg.IsInjectedAgent("agy-acp") {
		t.Fatalf("agy templates were not injected (injected=%v)", cfg.InjectedAgents())
	}
	reg := NewRegistry(cfg)

	cli, ok := reg.Get("agy")
	if !ok || cli.Type != TypeCLIAgent {
		t.Fatalf("agy = %+v (ok=%v), want cli-agent", cli, ok)
	}
	if want := []string{"--output-format", "stream-json", "--dangerously-skip-permissions", "-p", "{{prompt}}"}; !equalStringSlices(cli.Args, want) {
		t.Errorf("agy args = %v, want %v", cli.Args, want)
	}
	if len(cli.InteractiveArgs) != 0 || cli.InteractiveArgs == nil {
		t.Errorf("agy interactive_args = %#v, want empty non-nil slice", cli.InteractiveArgs)
	}
	if !equalStringSlices(cli.ExitKeys, []string{"/exit", "enter"}) {
		t.Errorf("agy exit_keys = %v", cli.ExitKeys)
	}
	if !equalStringSlices(cli.AddDirArgs, []string{"--add-dir", "{{dir}}"}) {
		t.Errorf("agy add_dir_args = %v, want [--add-dir {{dir}}]", cli.AddDirArgs)
	}
	if !equalStringSlices(cli.ReadOnlyArgs, []string{"--mode", "plan"}) {
		t.Errorf("agy read_only_args = %v, want [--mode plan]", cli.ReadOnlyArgs)
	}
	if !equalStringSlices(cli.ModelArgs, []string{"--model", "{{model}}"}) {
		t.Errorf("agy model_args = %v, want [--model {{model}}]", cli.ModelArgs)
	}
	// WithModelArgs must keep `-p "{{prompt}}"` together (inserting `--model` before `-p`).
	withModel := WithModelArgs(cli.Args, cli.ModelArgs)
	wantWithModel := []string{"--output-format", "stream-json", "--dangerously-skip-permissions", "--model", "{{model}}", "-p", "{{prompt}}"}
	if !equalStringSlices(withModel, wantWithModel) {
		t.Errorf("WithModelArgs = %v, want %v", withModel, wantWithModel)
	}
	if want := []string{"--output-format", "stream-json", "--dangerously-skip-permissions", "--conversation", "{{session_id}}", "-p", "{{prompt}}"}; !equalStringSlices(cli.SessionResume, want) {
		t.Errorf("agy session_resume = %v, want %v", cli.SessionResume, want)
	}
	if want := []string{"--conversation", "{{session_id}}"}; !equalStringSlices(cli.SessionResumeInteractive, want) {
		t.Errorf("agy session_resume_interactive = %v, want %v", cli.SessionResumeInteractive, want)
	}
	m := regexp.MustCompile(cli.SessionCapture).FindStringSubmatch(`{"event":"init","conversation_id":"9abde357-789b-4f7e-9034-102ef6c77468"}`)
	if len(m) != 2 || m[1] != "9abde357-789b-4f7e-9034-102ef6c77468" {
		t.Errorf("agy session_capture = %v", m)
	}
	if got := NDJSONProjectorFor("agy", cli); got != ndjsonfilter.ProjectorAgy {
		t.Errorf("agy projector = %q, want %q", got, ndjsonfilter.ProjectorAgy)
	}

	acpAgent, ok := reg.Get("agy-acp")
	if !ok || acpAgent.Type != TypeACPAgent {
		t.Fatalf("agy-acp = %+v (ok=%v), want acp-agent", acpAgent, ok)
	}
	if acpAgent.ACP == nil || acpAgent.ACP.Modes["read_only"] != "plan" {
		t.Errorf("agy-acp acp block = %+v, want read_only -> plan", acpAgent.ACP)
	}
	if !acpAgent.ACP.AllowsLoadSession() {
		t.Error("agy-acp must allow session/load")
	}
}
