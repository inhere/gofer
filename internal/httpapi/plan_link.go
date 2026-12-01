package httpapi

import (
	"log/slog"

	"github.com/gookit/rux/v2"

	"github.com/inhere/gofer/internal/stage"
)

// linkNewPlan hands a just-created plan to the flow service: it links the plan to the issue /
// work item the body names and collects the hints. The plan is already stored, so a failure
// here never fails the create: it becomes a hint saying the link was not made.
func (s *Server) linkNewPlan(c *rux.Context, planID string, body createPlanReq, project string) *stage.PlanLink {
	svc := s.stages()
	if svc == nil {
		return nil
	}
	in := stage.PlanLinkInput{
		PlanID: planID, Issue: body.Issue, WorkItemID: body.WorkItemID,
		Title: body.Title, Description: body.Description, Project: project,
		NoStageHint: body.NoStageHint, By: s.stageBy(c),
	}
	res, err := svc.LinkPlan(in)
	if err != nil {
		slog.Warn("link new plan to its flow failed", "plan", planID, "err", err)
		res.Hints = append(res.Hints, "the plan was created but linking it to its flow failed: "+err.Error())
	}
	if res.Linked && s.work != nil {
		s.work.SyncItem(res.WorkItemID)
	}
	if !res.Linked && len(res.Hints) == 0 && res.WorkItemID == "" {
		return nil
	}
	return &res
}
