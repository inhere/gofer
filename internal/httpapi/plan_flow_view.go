package httpapi

import "github.com/inhere/gofer/internal/jobstore"

// planWorkItemView is the flow a plan belongs to: the work item that links the plan, and the
// step its stage flow is on. step / steps are omitted when the item carries no flow.
type planWorkItemView struct {
	ID     string   `json:"id"`
	Title  string   `json:"title"`
	Step   string   `json:"step,omitempty"`
	Steps  []string `json:"steps,omitempty"`
	Status string   `json:"status"`
}

func toPlanWorkItemView(f jobstore.PlanFlow) *planWorkItemView {
	return &planWorkItemView{ID: f.WorkItemID, Title: f.Title, Step: f.Step, Steps: f.Steps, Status: f.Status}
}

// planWorkItemOf reads the flow of one plan (nil when no work item links it or the read
// fails: the field is an addition, never a reason to fail the plan read).
func (s *Server) planWorkItemOf(planID string) *planWorkItemView {
	flows, err := s.jobs.Meta().PlanFlows([]string{planID})
	if err != nil {
		return nil
	}
	if f, ok := flows[planID]; ok {
		return toPlanWorkItemView(f)
	}
	return nil
}
