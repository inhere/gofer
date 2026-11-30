package job

import (
	"fmt"
	"strings"

	"github.com/inhere/gofer/internal/delivery"
)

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
