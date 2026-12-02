package stage

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/inhere/gofer/internal/jobstore"
)

// What waits for a person on a flow (plan F4): the facts behind the 「等我」 flow cards. They
// are derived from work_stages and the stored facts every time, not kept anywhere, so a card
// is gone the moment its fact is (an approval, a step back, a passing verify run).

// Kinds of a waiting flow.
const (
	// WaitReview: the review step waits for a person's approval.
	WaitReview = "review"
	// WaitNeedsHuman: the current step's gate cannot be judged here; a person confirms.
	WaitNeedsHuman = "needs_human"
	// WaitVerifyFailed: the newest verify-template run since doing finished failed.
	WaitVerifyFailed = "verify_failed"
	// WaitFeedback: a review sent the flow back with annotations and no session (nor review
	// job) took them, so a person has to pass them on.
	WaitFeedback = "feedback"
	// WaitOrphan: every issue the work item is linked to is closed while the flow still stands
	// in the middle of its steps; a person either finishes the flow or gives it up.
	WaitOrphan = "orphan"
)

// WaitingFact is one flow that waits for a person.
type WaitingFact struct {
	WorkItemID string   `json:"work_item_id"`
	Title      string   `json:"title"`
	ProjectKey string   `json:"project_key,omitempty"`
	Step       string   `json:"step"`
	Kind       string   `json:"kind"`
	Missing    []string `json:"missing,omitempty"`
	// Since is when the wait began: entering the step, or the failed run.
	Since int64 `json:"since"`
	// Review is what a review card asks the person to approve (WaitReview only).
	Review *ReviewDetail `json:"review,omitempty"`
	// Issues are the closed issues an orphan card names (WaitOrphan only).
	Issues []string `json:"issues,omitempty"`
	// Fingerprint is the flow's fingerprint (Fingerprint) when the fact was read: the card
	// carries it and its actions send it back as `expect`.
	Fingerprint string `json:"fingerprint,omitempty"`
}

// gateCacheTTL keeps a gate evaluation for card derivation: the 「等我」 list is read by every
// seat status and sweep, and a gate may run git.
const gateCacheTTL = 10 * time.Second

type cachedGate struct {
	at time.Time
	g  Gate
}

type gateCache struct {
	mu sync.Mutex
	m  map[string]cachedGate
}

// Waiting lists the flows in progress that wait for a person; allow, when non-nil, is the
// caller's project scope.
func (s *Service) Waiting(allow func(string) bool) ([]WaitingFact, error) {
	// The facts are derived for every project and narrowed by scope afterwards (allow only ever
	// looks at the item's project), so the views that read at the same moment, whatever their
	// scope, share one derivation.
	all, err := s.waitFlight.do("all", s.waitingAll)
	if err != nil {
		return nil, err
	}
	if allow == nil {
		return slices.Clone(all), nil
	}
	var out []WaitingFact
	for _, f := range all {
		if allow(f.ProjectKey) {
			out = append(out, f)
		}
	}
	return out, nil
}

// waitingAll derives the waiting facts of every open flow.
func (s *Service) waitingAll() ([]WaitingFact, error) {
	list, err := s.store.ListOpenWorkStages("")
	if err != nil {
		return nil, err
	}
	var out []WaitingFact
	for _, ws := range list {
		item, ok, err := s.store.GetWorkItem(ws.WorkItemID)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		fact := WaitingFact{WorkItemID: ws.WorkItemID, Title: item.Title, ProjectKey: item.ProjectKey, Step: ws.StepName(), Since: ws.StepEnteredAt, Fingerprint: Fingerprint(ws)}
		// The orphan case comes before everything else: the issues are closed, so nothing the
		// step still asks for matters — the flow itself is what a person has to end (active or
		// blocked both: a blocked flow whose issue is gone is just as stranded).
		if issues, all := s.store.AllLinkedIssuesClosed(ws.WorkItemID); all {
			fact.Kind, fact.Issues = WaitOrphan, issues
			fact.Missing = []string{fmt.Sprintf("its issue(s) %s are closed while the flow is still at %s: finish the flow or give it up", strings.Join(issues, ", "), ws.StepName())}
			out = append(out, fact)
			continue
		}
		if ws.Status != jobstore.StageActive {
			continue // a blocked flow is the agent's own report, not something to decide
		}
		if round, ok := s.pendingFeedback(ws); ok {
			fact.Kind = WaitFeedback
			fact.Missing = []string{fmt.Sprintf("the review (round %d) sent the flow back with annotations that no session took: give them to the agent (gofer stage status shows the round's annotations)", round)}
			out = append(out, fact)
			continue
		}
		switch ws.StepName() {
		case StepReview:
			if ws.ApprovedStep == ws.Step {
				continue
			}
			fact.Kind = WaitReview
			fact.Review = s.reviewDetail(ws)
			out = append(out, fact)
			continue
		case StepDone, "":
			continue
		case StepVerify:
			if run, failed, err := s.failedVerifyRun(ws, item); err != nil {
				return nil, err
			} else if failed {
				fact.Kind, fact.Since = WaitVerifyFailed, run.CreatedAt
				fact.Missing = []string{fmt.Sprintf("verify run %s (%s) failed; fix it and run it again", run.ID, run.Title)}
				out = append(out, fact)
				continue
			}
		}
		g, err := s.cachedGate(ws, item)
		if err != nil {
			return nil, err
		}
		if !g.OK && g.NeedsHuman {
			fact.Kind, fact.Missing = WaitNeedsHuman, g.Missing
			out = append(out, fact)
		}
	}
	return out, nil
}

func (s *Service) cachedGate(ws jobstore.WorkStage, item jobstore.WorkItem) (Gate, error) {
	key := fmt.Sprintf("%s|%d|%s|%d|%d", ws.WorkItemID, ws.Step, ws.Status, ws.ApprovedStep, ws.UpdatedAt)
	now := s.now()
	s.gates.mu.Lock()
	if c, ok := s.gates.m[key]; ok && now.Sub(c.at) < gateCacheTTL {
		s.gates.mu.Unlock()
		return c.g, nil
	}
	s.gates.mu.Unlock()
	// Concurrent views (today, inbox, seat status) of the same flow share one evaluation.
	g, err := s.gateFlight.do(key, func() (Gate, error) { return s.evalFor(ws, item) })
	if err != nil {
		return Gate{}, err
	}
	s.gates.mu.Lock()
	if s.gates.m == nil || len(s.gates.m) > 256 {
		s.gates.m = map[string]cachedGate{}
	}
	s.gates.m[key] = cachedGate{at: now, g: g}
	s.gates.mu.Unlock()
	return g, nil
}

// failedVerifyRun finds the newest run of a verify template that started after doing
// finished (the verify step was entered) and whose base commit contains the commit doing
// finished at — the verify gate's own criterion (runContains), so a failed run of another
// flow never raises this card. It reports whether that run failed.
//
// The verify step's rule for a run of a repository template is the gate's: a small flow of a
// project that lets the agent verify itself counts it (verifyRunKindOf).
//
// A flow with no recorded doing commit, and a run that cannot be compared (no recorded base
// commit, git not readable), are the gate's undecidable case: nothing is matched here, and the
// gate itself answers needs_human.
func (s *Service) failedVerifyRun(ws jobstore.WorkStage, item jobstore.WorkItem) (jobstore.Workflow, bool, error) {
	if ws.DoingDoneSHA == "" || !shaRe.MatchString(ws.DoingDoneSHA) {
		return jobstore.Workflow{}, false, nil
	}
	// A run may have started on a commit BEFORE the doing commit (the flow went back and did
	// more): the run's base only counts when it contains that commit. Newer runs first, so the
	// first match is the newest one.
	sha := ws.DoingDoneSHA
	in, err := s.evalInputOf(ws, item)
	if err != nil {
		return jobstore.Workflow{}, false, err
	}
	in = in.atCode()
	var newest jobstore.Workflow
	for _, tpl := range in.verifyTemplates {
		f := jobstore.WorkflowListFilter{Template: strings.TrimSpace(tpl)}
		if item.ProjectKey != "" {
			f.ProjectKeys = []string{item.ProjectKey}
		}
		runs, _, err := s.store.ListWorkflowsPage(f, 10, 0)
		if err != nil {
			return jobstore.Workflow{}, false, err
		}
		for _, run := range runs {
			if run.CreatedAt < ws.StepEnteredAt || run.CreatedAt < newest.CreatedAt {
				continue
			}
			if verifyRunKindOf(in, run) != verifyRunJudged {
				continue // the gate does not count this run either (verifyrun.go)
			}
			contains, err := s.runContains(in, run.ID, sha)
			if err != nil || !contains {
				continue // undecidable or another flow's run: the gate decides
			}
			newest = run
		}
	}
	return newest, newest.ID != "" && newest.Status == jobstore.WorkflowFailed, nil
}
