package commands

import (
	"fmt"
	"strings"

	"github.com/gookit/gcli/v3"
)

// stageWorkArgDesc is the help text of the optional <work-id> positional argument.
const stageWorkArgDesc = "work item id (same as --work; default: the flow of this session's work item)"

// mergeStageWorkArg folds the optional <work-id> positional argument into --work: the two
// are equivalent, and giving both with different values is an error.
func mergeStageWorkArg(c *gcli.Command) error {
	arg := c.Arg("work-id")
	if arg == nil {
		return nil
	}
	pos := strings.TrimSpace(arg.String())
	if pos == "" {
		return nil
	}
	if w := strings.TrimSpace(stageOpts.work); w != "" && w != pos {
		return fmt.Errorf("work item given twice and differently: <work-id> %q and --work %q", pos, w)
	}
	stageOpts.work = pos
	return nil
}
