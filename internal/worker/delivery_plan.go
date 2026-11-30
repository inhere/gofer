package worker

import (
	"encoding/json"

	"github.com/inhere/gofer/internal/delivery"
	"github.com/inhere/gofer/internal/wsproto"
)

// deliveryCmd is the internal command that hands a worktree job's branch over
// (`gofer tool deliver`); its plan arrives as the dispatch's stdin.
var deliveryCmd = []string{"gofer", "tool", "deliver"}

// worktreeUserLister is the part of the local job service this file needs: the jobs
// still working in a managed worktree. A service that does not implement it leaves the
// plan as it is.
type worktreeUserLister interface {
	WorktreeUsers(path string) []string
}

// deliveryStdin fills the jobs still working in the plan's worktree into a delivery
// dispatch: the delivery runs on THIS machine, where the worktree and the jobs using it
// are, while the hub cannot see them — so `gofer tool deliver` refuses the same way the
// hub would instead of merging into a checkout another job is still editing. Any other
// dispatch keeps its stdin byte for byte.
func (cl *Client) deliveryStdin(d wsproto.Dispatch) string {
	if len(d.Cmd) != len(deliveryCmd) || d.Stdin == "" {
		return d.Stdin
	}
	for i, arg := range deliveryCmd {
		if d.Cmd[i] != arg {
			return d.Stdin
		}
	}
	lister, ok := cl.jobs.(worktreeUserLister)
	if !ok {
		return d.Stdin
	}
	var plan delivery.Plan
	if err := json.Unmarshal([]byte(d.Stdin), &plan); err != nil {
		return d.Stdin
	}
	users := lister.WorktreeUsers(plan.Worktree)
	if len(users) == 0 {
		return d.Stdin
	}
	plan.BusyWith = users
	b, err := json.Marshal(plan)
	if err != nil {
		return d.Stdin
	}
	return string(b)
}
