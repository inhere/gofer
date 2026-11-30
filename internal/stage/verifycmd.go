package stage

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/inhere/gofer/internal/jobstore"
)

// The built-in `verify` workflow template runs whatever `cmd` the caller gave it, so a run
// of it proves nothing about the project's own checks. The verify gate therefore counts a
// run of that template only when the command it ran is the project's stage.verify_cmd.

const builtinVerifyTemplate = "verify"

// isBuiltinVerifyRun reports whether w is a run of the built-in verify template (a project
// or global template of the same name is the project's own and is judged as before). A run
// recorded before the template source was kept counts as built-in.
func isBuiltinVerifyRun(w jobstore.Workflow) bool {
	return w.Template == builtinVerifyTemplate && (w.TemplateSource == "builtin" || w.TemplateSource == "")
}

// onlyBuiltinVerify reports whether the project's verify templates are just the verify one.
func onlyBuiltinVerify(templates []string) bool {
	return len(templates) == 1 && strings.TrimSpace(templates[0]) == builtinVerifyTemplate
}

// normCmd makes two spellings of one script comparable: line endings and the surrounding
// whitespace carry no meaning.
func normCmd(s string) string {
	return strings.TrimSpace(strings.ReplaceAll(s, "\r\n", "\n"))
}

// errRunCmdUnknown means the command a run executed cannot be read from its record.
var errRunCmdUnknown = errors.New("the command the workflow run executed is not recorded in a readable form")

// runCommand is the check script the run executed, read from the spec stored at submit
// (the template's `run:` is converted there into `bash -eo pipefail -c <script>`).
func runCommand(w jobstore.Workflow) (string, error) {
	var spec struct {
		Steps []struct {
			Cmd []string `json:"cmd"`
		} `json:"steps"`
	}
	if err := json.Unmarshal([]byte(w.SpecJSON), &spec); err != nil || len(spec.Steps) != 1 {
		return "", errRunCmdUnknown
	}
	cmd := spec.Steps[0].Cmd
	if len(cmd) != 5 || cmd[0] != "bash" || !slices.Equal(cmd[1:4], []string{"-eo", "pipefail", "-c"}) {
		return "", errRunCmdUnknown
	}
	return cmd[4], nil
}

// runCmdMatches reports whether the built-in verify run w ran the project's configured
// check command. An error means it cannot be told (the gate counts that as undecided).
func (in evalInput) runCmdMatches(w jobstore.Workflow) (bool, error) {
	got, err := runCommand(w)
	if err != nil {
		return false, err
	}
	return normCmd(got) == normCmd(in.verifyCmd), nil
}
