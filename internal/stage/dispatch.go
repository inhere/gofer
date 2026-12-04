package stage

import (
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/inhere/gofer/internal/jobstore"
)

// Handing the current step to an agent (design 2026-12-03-flows-page-phase2 §6.2): the flow
// decides whether the step may be dispatched and where the work runs, the entry layer submits
// the job (or delivers to the session) through its own admission, and the flow records the
// hand-over — a job link under the step's name and a `stage dispatch:` journal line. A
// dispatch only starts work; the step is passed by the work's own `stage done`, so the gate
// keeps judging facts.

// ErrNotDispatchable is returned by CheckDispatch for a step that is not handed to an agent:
// verify runs through a workflow and done has nothing left to do; a review step only goes to a
// job. The entry layer answers it with 400.
var ErrNotDispatchable = errors.New("this step cannot be handed to an agent that way")

// DispatchBusyError is the refusal of a second dispatch on a step whose earlier job is still
// unfinished (again=false): JobID is that job.
type DispatchBusyError struct {
	Step  string
	JobID string
}

func (e *DispatchBusyError) Error() string {
	return fmt.Sprintf("step %s already has an unfinished dispatch: job %s (send again=true to hand it out once more)", e.Step, e.JobID)
}

// DispatchTarget is where a dispatch from the flow runs: its project, and the code repository
// sub-directory relative to the project root ("" = the root).
type DispatchTarget struct {
	Step       string `json:"step"`
	ProjectKey string `json:"project_key"`
	CodeRel    string `json:"code_rel,omitempty"`
	// Role is the role of the job link the dispatch adds (the step's name; review for the
	// review step).
	Role string `json:"role"`
	// Worktree says whether a worktree job is allowed on this step: doing only, because the
	// documents of the other steps have to be committed on the flow's current branch.
	Worktree bool `json:"worktree"`
}

// CheckDispatch decides whether step of the flow of work item id may be handed to an agent now
// and says where. step "" = the current step. A finished flow is jobstore.ErrStageClosed, a
// step the flow is not at ErrNotCurrentStep, a fingerprint other than expect (empty = no
// condition) a *StaleError, a step that is not dispatched (verify, done; review to a session)
// ErrNotDispatchable, and an unfinished earlier dispatch of the step, unless again, a
// *DispatchBusyError.
func (s *Service) CheckDispatch(id, step, expect string, toSession, again bool) (DispatchTarget, error) {
	ws, item, err := s.load(id)
	if err != nil {
		return DispatchTarget{}, err
	}
	if !ws.Open() {
		return DispatchTarget{}, jobstore.ErrStageClosed
	}
	cur := ws.StepName()
	if want := strings.TrimSpace(step); want != "" && want != cur {
		return DispatchTarget{}, fmt.Errorf("%w: the flow is at %s, not %s", ErrNotCurrentStep, cur, want)
	}
	switch cur {
	case StepDesign, StepPlan, StepDoing:
	case StepReview:
		if toSession {
			return DispatchTarget{}, fmt.Errorf("%w: a review step is handed to a job only", ErrNotDispatchable)
		}
	default:
		return DispatchTarget{}, fmt.Errorf("%w: %s", ErrNotDispatchable, cur)
	}
	if _, err := checkExpect(ws, expect); err != nil {
		return DispatchTarget{}, err
	}
	in, err := s.evalInputOf(ws, item)
	if err != nil {
		return DispatchTarget{}, err
	}
	if !again {
		busy, err := s.unfinishedDispatch(in, cur)
		if err != nil {
			return DispatchTarget{}, err
		}
		if busy != "" {
			return DispatchTarget{}, &DispatchBusyError{Step: cur, JobID: busy}
		}
	}
	return DispatchTarget{Step: cur, ProjectKey: item.ProjectKey, CodeRel: in.codeRel, Role: cur, Worktree: cur == StepDoing}, nil
}

// unfinishedDispatch is the id of a job linked under role since the flow entered its current
// step that has not reached an end state ("" = none).
func (s *Service) unfinishedDispatch(in evalInput, role string) (string, error) {
	var ids []string
	for _, l := range in.runLinksOf(jobstore.WorkLinkJob, role) {
		if l.CreatedAt >= in.ws.StepEnteredAt {
			ids = append(ids, l.Ref)
		}
	}
	if len(ids) == 0 {
		return "", nil
	}
	jobs, err := s.store.GetJobsByIDs(ids)
	if err != nil {
		return "", err
	}
	for _, id := range ids {
		if rec, ok := jobs[id]; ok && !jobstore.IsTerminalJobStatus(rec.Status) {
			return id, nil
		}
	}
	return "", nil
}

// RecordDispatchJob links the job the step was handed to (role = the step's name) and writes
// the `stage dispatch:` line.
func (s *Service) RecordDispatchJob(id, step, jobID, by string) error {
	return s.RecordDispatchJobIf(id, step, jobID, by, "")
}

// RecordDispatchJobIf is RecordDispatchJob that, in the same write as the link, checks the flow
// is still open at step and (expect != "") still has fingerprint expect: the job was submitted
// after CheckDispatch looked, and the flow may have moved on meanwhile. It returns a *StaleError
// when the fingerprint changed, ErrNotCurrentStep / jobstore.ErrStageClosed when the step is no
// longer the flow's; nothing is linked then, and the caller cancels the job it submitted.
func (s *Service) RecordDispatchJobIf(id, step, jobID, by, expect string) error {
	check := func(ws jobstore.WorkStage, found bool) error {
		if !found {
			return jobstore.ErrStageNotFound
		}
		if !ws.Open() {
			return jobstore.ErrStageClosed
		}
		if _, err := checkExpect(ws, expect); err != nil {
			return err
		}
		if cur := ws.StepName(); cur != step {
			return fmt.Errorf("%w: the flow is at %s, not %s", ErrNotCurrentStep, cur, step)
		}
		return nil
	}
	if _, err := s.store.AddWorkLinkRoleChecked(id, jobstore.WorkLinkJob, jobID, step, by, check); err != nil {
		return err
	}
	// The link is the fact; a failed journal line must not undo the hand-over.
	if err := s.store.AppendStageJournal(id, fmt.Sprintf("%s %s job %s", prefixDispatch, step, jobID), by, jobstore.WorkLevelDetail,
		jobstore.StageEvent{Kind: HistDispatch, Step: step, Job: jobID}); err != nil {
		slog.Warn("stage.dispatch_journal_failed", "event", "stage.dispatch_journal_failed", "id", id, "job", jobID, "err", err)
	}
	return nil
}

// RecordDispatchSession attaches the session the step was handed to and writes the
// `stage dispatch:` line.
func (s *Service) RecordDispatchSession(id, step, sid, by string) error {
	if err := s.store.AttachWorkSession(id, sid, by); err != nil {
		return err
	}
	return s.store.AppendStageJournal(id, fmt.Sprintf("%s %s session %s", prefixDispatch, step, sid), by, jobstore.WorkLevelDetail,
		jobstore.StageEvent{Kind: HistDispatch, Step: step, Session: sid})
}
