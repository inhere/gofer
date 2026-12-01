package stage

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/inhere/gofer/internal/jobstore"
)

// PlanLinkInput is what a plan creation tells the flow service: which issue / work item the
// plan is for (either may be empty) and the plan's own words for the id scan.
type PlanLinkInput struct {
	PlanID     string
	Issue      string
	WorkItemID string
	// Description and Title are scanned for issue ids when neither Issue nor WorkItemID is given.
	Description string
	Title       string
	Project     string
	// NoStageHint silences the "no flow yet" hint (the other hints stay).
	NoStageHint bool
	By          string
}

// PlanLink is the outcome of LinkPlan: the work item the plan was linked to (Linked) and the
// one-line hints for the caller to show. Nothing here is an error: a plan without a flow is
// legal.
type PlanLink struct {
	WorkItemID string   `json:"work_item_id,omitempty"`
	Linked     bool     `json:"linked"`
	Step       string   `json:"step,omitempty"`
	Hints      []string `json:"hints,omitempty"`
}

var issueIDToken = regexp.MustCompile(`\b[A-Za-z][A-Za-z0-9]*-[A-Za-z0-9]{3,8}\b`)

// maxIssueTokens bounds how many id-looking words of a description are looked up.
const maxIssueTokens = 8

// LinkPlan links a freshly created plan to the flow it belongs to. With an issue / work item
// named it links when that has a flow in progress (an explicitly named work item is linked
// even without a flow); without either it only hints: an issue id in the description whose
// flow is in progress, else — when the project runs flows — the start-a-flow hint.
func (s *Service) LinkPlan(in PlanLinkInput) (PlanLink, error) {
	var out PlanLink
	in.PlanID = strings.TrimSpace(in.PlanID)
	switch {
	case strings.TrimSpace(in.WorkItemID) != "":
		item, ok, err := s.store.GetWorkItem(strings.TrimSpace(in.WorkItemID))
		if err != nil {
			return out, err
		}
		if !ok {
			return out, jobstore.ErrWorkItemNotFound
		}
		return s.linkPlanTo(in, item, true)
	case strings.TrimSpace(in.Issue) != "":
		items, err := s.store.WorkItemsLinkedToIssue(strings.TrimSpace(in.Issue))
		if err != nil {
			return out, err
		}
		for _, it := range items {
			if ws, ok, err := s.store.GetWorkStage(it.ID); err == nil && ok && ws.Open() {
				return s.linkPlanTo(in, it, false)
			}
		}
		out.Hints = append(out.Hints, fmt.Sprintf("issue %s has no flow in progress; the plan was not linked (start one with `gofer stage start %s`)", strings.TrimSpace(in.Issue), strings.TrimSpace(in.Issue)))
		return out, nil
	}
	return s.planLinkHints(in)
}

// linkPlanTo adds the plan link of item and words the step hint. explicit marks a work item
// the caller named (linked even without a flow).
func (s *Service) linkPlanTo(in PlanLinkInput, item jobstore.WorkItem, explicit bool) (PlanLink, error) {
	out := PlanLink{WorkItemID: item.ID}
	ws, hasFlow, err := s.store.GetWorkStage(item.ID)
	if err != nil {
		return out, err
	}
	if !hasFlow && !explicit {
		return out, nil
	}
	if _, err := s.store.AddWorkLink(item.ID, jobstore.WorkLinkPlan, in.PlanID, in.By); err != nil {
		return out, err
	}
	out.Linked = true
	if !hasFlow {
		out.Hints = append(out.Hints, fmt.Sprintf("plan linked to work item %s (it has no flow)", item.ID))
		return out, nil
	}
	out.Step = ws.StepName()
	out.Hints = append(out.Hints, fmt.Sprintf("plan linked to work item %s (flow at %s)", item.ID, out.Step))
	if ws.Open() && (out.Step == StepDesign || out.Step == StepReview) {
		out.Hints = append(out.Hints, fmt.Sprintf("the flow is still at %s: confirm the plan should be created before the design is approved", out.Step))
	}
	return out, nil
}

// planLinkHints is the no-argument path: suggest a link or the start-a-flow hint.
func (s *Service) planLinkHints(in PlanLinkInput) (PlanLink, error) {
	var out PlanLink
	seen := make(map[string]bool)
	for _, tok := range issueIDToken.FindAllString(in.Title+"\n"+in.Description, -1) {
		if seen[tok] {
			continue
		}
		seen[tok] = true
		if len(seen) > maxIssueTokens {
			break
		}
		items, err := s.store.WorkItemsLinkedToIssue(tok)
		if err != nil {
			return out, err
		}
		for _, it := range items {
			if in.Project != "" && it.ProjectKey != "" && it.ProjectKey != in.Project {
				continue
			}
			if ws, ok, err := s.store.GetWorkStage(it.ID); err == nil && ok && ws.Open() {
				out.Hints = append(out.Hints, fmt.Sprintf("%s has a flow in progress (work item %s): link this plan with `gofer work link %s --plan %s`", tok, it.ID, it.ID, in.PlanID))
				return out, nil
			}
		}
	}
	if !in.NoStageHint && strings.TrimSpace(in.Project) != "" && s.Enabled(strings.TrimSpace(in.Project)) {
		out.Hints = append(out.Hints, "this project runs flows and this work has none: for a medium or larger feature start one first with `gofer stage start <issue>`")
	}
	return out, nil
}
