package stage

import (
	"github.com/inhere/gofer/internal/jobstore"
)

// ReviewDetail is what a person approving the review step is asked to approve: the linked
// design / plan documents, the review round the step is in and the linked issues.
type ReviewDetail struct {
	// Docs are the linked documents (design and plan roles) as "<role>: <path>".
	Docs []string `json:"docs,omitempty"`
	// Round is the review round of this step: the review jobs linked since the step began,
	// at least 1.
	Round  int      `json:"round,omitempty"`
	Issues []string `json:"issues,omitempty"`
}

// reviewDetail reads the facts a review card names. A link read that fails leaves the card
// without detail rather than failing the whole 「等我」 list.
func (s *Service) reviewDetail(ws jobstore.WorkStage) *ReviewDetail {
	links, err := s.store.ListWorkLinksRole(ws.WorkItemID, "")
	if err != nil {
		return nil
	}
	d := &ReviewDetail{Round: 1}
	rounds := 0
	for _, l := range links {
		switch {
		case l.Kind == jobstore.WorkLinkDoc && (l.Role == StepDesign || l.Role == StepPlan):
			d.Docs = append(d.Docs, l.Role+": "+l.Ref)
		case l.Kind == jobstore.WorkLinkIssue:
			d.Issues = append(d.Issues, l.Ref)
		case l.Kind == jobstore.WorkLinkJob && l.Role == jobstore.WorkJobRoleReview && l.CreatedAt >= ws.StepEnteredAt:
			rounds++
		}
	}
	if rounds > 0 {
		d.Round = rounds
	}
	return d
}
