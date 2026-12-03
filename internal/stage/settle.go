package stage

import (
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
	return s.FinishIf(id, reason, by, "")
}

// FinishIf is Finish under the condition of ApproveIf: a card read at another fingerprint is
// refused (StaleError) and nothing is written.
func (s *Service) FinishIf(id, reason, by, expect string) (View, error) {
	ws, item, err := s.load(id)
	if err != nil {
		return View{}, err
	}
	if !ws.Open() {
		return View{}, jobstore.ErrStageClosed
	}
	rev, err := checkExpect(ws, expect)
	if err != nil {
		return View{}, err
	}
	text := fmt.Sprintf("stage finish: %s finished by a person", ws.StepName())
	if r := strings.TrimSpace(reason); r != "" {
		text += ": " + r
	}
	applied, err := s.store.TransitionWorkStage(jobstore.StageTransition{
		WorkItemID: ws.WorkItemID, FromStep: ws.Step, ToStep: ws.Step, ToStatus: jobstore.StageDone, Journal: text, By: by, ExpectRev: rev,
		Event: jobstore.StageEvent{Kind: HistFinished, Step: ws.StepName(), Reason: strings.TrimSpace(reason)},
	})
	if err != nil {
		return View{}, err
	}
	if !applied {
		if rev != nil {
			return View{}, s.staleNow(ws)
		}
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
