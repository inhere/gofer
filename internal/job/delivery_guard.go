package job

import (
	"fmt"
	"strings"

	"github.com/inhere/gofer/internal/delivery"
)

// WorktreeUsers names the jobs that still work in the managed worktree at path (the same
// list a merge delivery waits for). Exported for the worker, which fills it into a
// delivery plan: the machine that runs the delivery is the one that can see those jobs.
func (s *Service) WorktreeUsers(path string) []string { return s.worktreeUsers(path) }

// guardDeliveryWorktreeIdle refuses a merge (and a cleanup) delivery while a job other
// than the delivered one still works in its worktree; same rule as `worktree merge`.
func (s *Service) guardDeliveryWorktreeIdle(jobID string, plan delivery.Plan) error {
	if plan.Mode != delivery.ModeMerge && !plan.Cleanup {
		return nil
	}
	if users := s.worktreeUsersExcept(plan.Worktree, jobID); len(users) > 0 {
		return fmt.Errorf(worktreeInUseFormat, ErrWorktreeInUse, plan.Worktree, strings.Join(users, ", "))
	}
	return nil
}
