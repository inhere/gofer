package stage

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/inhere/gofer/internal/jobstore"
)

// Wrapping a flow up (plan 2026-12-02 batch 26 §0.1 / §0.2): a flow whose issues are all closed
// is over as a record, whatever step it stands on. A person may end it on the spot (Finish), and
// 「等我」 says so while nobody has (the orphan card); the work item itself is closed by the work
// service once the flow has finished (Deps.Settle → work.Service.AutoCloseStageDone).

// SettleBy is the journal actor of what gofer itself settles on the flow's behalf.
const SettleBy = AutoLinkBy

// Finish ends the flow where it stands, on a person's word and without evaluating the step's
// gate: the journal keeps the step it was finished at and the reason. The entry layer admits only
// a person (see the handler).
func (s *Service) Finish(id, reason, by string) (View, error) {
	ws, item, err := s.load(id)
	if err != nil {
		return View{}, err
	}
	if !ws.Open() {
		return View{}, jobstore.ErrStageClosed
	}
	text := fmt.Sprintf("stage finish: %s finished by a person", ws.StepName())
	if r := strings.TrimSpace(reason); r != "" {
		text += ": " + r
	}
	applied, err := s.store.TransitionWorkStage(jobstore.StageTransition{
		WorkItemID: ws.WorkItemID, FromStep: ws.Step, ToStep: ws.Step, ToStatus: jobstore.StageDone, Journal: text, By: by,
	})
	if err != nil {
		return View{}, err
	}
	if !applied {
		return View{}, ErrMoved
	}
	s.settle(ws.WorkItemID)
	cur, _, err := s.store.GetWorkStage(ws.WorkItemID)
	if err != nil {
		return View{}, err
	}
	return s.viewOf(cur, item.ProjectKey), nil
}

// settle tells the listener a flow has just finished; without one nothing happens here.
func (s *Service) settle(workItemID string) {
	if s.settleFn == nil || strings.TrimSpace(workItemID) == "" {
		return
	}
	s.settleFn(workItemID)
}

// issuesClosed returns the issues linked to a work item and whether every one of them is closed
// in the server's tracker mirror. all=false when the item links no issue, or when an issue is not
// in the mirror (its state is unknown, which is not the same as closed). A flow linked to several
// ids of the same issue (two repositories) counts it closed only when every mirrored row agrees.
func (s *Service) issuesClosed(workItemID string) (issues []string, all bool) {
	links, err := s.store.ListWorkLinks(workItemID)
	if err != nil {
		return nil, false
	}
	seen := make(map[string]bool, len(links))
	for _, l := range links {
		if l.Kind != jobstore.WorkLinkIssue || strings.TrimSpace(l.Ref) == "" || seen[l.Ref] {
			continue
		}
		seen[l.Ref] = true
		issues = append(issues, l.Ref)
	}
	if len(issues) == 0 {
		return nil, false
	}
	for _, issue := range issues {
		if closed, known := s.issueClosed(issue); !known || !closed {
			return issues, false
		}
	}
	return issues, true
}

// issueClosed reads one issue from the tracker mirror. known=false when the mirror holds no
// machine-readable status for it (a missing issue, or rows without a status field).
func (s *Service) issueClosed(issueID string) (closed, known bool) {
	rows, err := s.store.FindTrackerIssues(issueID)
	if err != nil || len(rows) == 0 {
		return false, false
	}
	any := false
	for _, r := range rows {
		var is struct {
			Status string `json:"status"`
		}
		if json.Unmarshal(r.Body, &is) != nil {
			continue
		}
		any = true
		if is.Status != "closed" {
			return false, true
		}
	}
	return any, any
}
