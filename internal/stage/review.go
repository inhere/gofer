package stage

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/inhere/gofer/internal/stage/docreview"
	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/stage/note"
)

// Review rounds and annotation feedback (design 2026-12-01-stage-review-and-visibility, part
// 1). Every entry of a flow into its review step is a round that remembers the commit of each
// linked design / plan document; the annotations a person made in that round are sent back
// with `back`.

// AnnotationCount is the annotations of one review round, as `stage status` shows them.
type AnnotationCount struct {
	Round int `json:"round"`
	Total int `json:"total"`
	Open  int `json:"open"`
}

// recordReviewRound writes the round the flow just entered: the commit of each design / plan
// document link (the HEAD of the repository holding it), keyed by the document's
// project-root-relative path. A document whose repository cannot be read is left out.
func (s *Service) recordReviewRound(ws jobstore.WorkStage, item jobstore.WorkItem) {
	in, err := s.evalInputOf(ws, item)
	if err != nil {
		slog.Warn("stage review round", "work_item", ws.WorkItemID, "err", err)
		return
	}
	docs := map[string]string{}
	for _, role := range []string{jobstore.WorkDocRoleDesign, jobstore.WorkDocRolePlan} {
		for _, l := range in.linksOf(jobstore.WorkLinkDoc, role) {
			rel, ok := cleanDocPath(l.Ref)
			if !ok {
				continue
			}
			dir, _, ok := in.docRepoOf(l.Ref)
			if !ok || dir == "" {
				continue
			}
			out, err := s.gitAt(dir, "rev-parse", "HEAD")
			if err != nil || !shaRe.MatchString(strings.TrimSpace(out)) {
				continue
			}
			docs[rel] = strings.TrimSpace(out)
		}
	}
	if _, err := s.store.RecordReviewRound(ws.WorkItemID, docs); err != nil {
		slog.Warn("stage review round", "work_item", ws.WorkItemID, "err", err)
	}
}

// ReviewRounds lists the review rounds a flow has entered (first first).
func (s *Service) ReviewRounds(id string) ([]jobstore.ReviewRound, error) {
	return s.store.ListReviewRounds(id)
}

// CurrentRound is the number of the newest review round of a flow (0 = it never entered
// review since rounds are recorded).
func (s *Service) CurrentRound(id string) (int, error) {
	r, ok, err := s.store.LatestReviewRound(id)
	if err != nil || !ok {
		return 0, err
	}
	return r.Round, nil
}

// annotationCount counts the annotations of the flow's newest review round; nil when there
// is no round or no annotation.
func (s *Service) annotationCount(id string) *AnnotationCount {
	round, err := s.CurrentRound(id)
	if err != nil || round == 0 {
		return nil
	}
	list, err := s.store.ListDocAnnotations(jobstore.AnnotationFilter{WorkItemID: id, Round: round})
	if err != nil || len(list) == 0 {
		return nil
	}
	c := &AnnotationCount{Round: round, Total: len(list)}
	for _, a := range list {
		if a.State == jobstore.AnnOpen {
			c.Open++
		}
	}
	return c
}

// reviewFeedback is the structured summary of the open annotations of the newest round of ws
// ("" when there is none); round is that round.
func (s *Service) reviewFeedback(ws jobstore.WorkStage, item jobstore.WorkItem) (summary string, round int) {
	return s.reviewFeedbackIn(s.langOf(item.ProjectKey), ws, item)
}

// reviewFeedbackIn is reviewFeedback with the summary's text in lang (the task book of a step
// is read in the language of the request, not of the project).
func (s *Service) reviewFeedbackIn(lang i18n.Lang, ws jobstore.WorkStage, item jobstore.WorkItem) (summary string, round int) {
	round, err := s.CurrentRound(ws.WorkItemID)
	if err != nil || round == 0 {
		return "", 0
	}
	list, err := s.store.ListDocAnnotations(jobstore.AnnotationFilter{WorkItemID: ws.WorkItemID, Round: round, State: jobstore.AnnOpen})
	if err != nil || len(list) == 0 {
		return "", round
	}
	root := s.repoOf(item)
	// HEAD is resolved once per repository per call, and the text is read at that commit: an
	// advancing branch never mixes in the text of an older HEAD (docContentAt caches per commit).
	head := map[string]string{}
	content := func(_, rel string) string {
		if root == "" {
			return ""
		}
		dir, relIn := repoOfDoc(root, rel)
		sha, seen := head[dir]
		if !seen {
			out, err := s.gitAt(dir, "rev-parse", "HEAD")
			if err == nil && shaRe.MatchString(strings.TrimSpace(out)) {
				sha = strings.TrimSpace(out)
			}
			head[dir] = sha
		}
		if sha == "" {
			return ""
		}
		return s.docContentAt(dir, sha, relIn)
	}
	return docreview.Summary(lang, round, list, content), round
}

// sendFeedback hands the summary of a review's annotations to whoever carries the flow on:
// the work item's current session (its inbox, or its seat's queue), else the review job when
// it can still be spoken to; when neither takes it the round remembers that, and the flow
// shows up as waiting for a person (WaitFeedback). It answers where the summary went (a
// jobstore.Feedback* value) and to whom (a session label, a job id, or "" for nobody).
func (s *Service) sendFeedback(item jobstore.WorkItem, round int, toStep, summary string) (state, target string) {
	ws, ok, err := s.store.GetWorkStage(item.ID)
	if err != nil || !ok || !ws.Open() || ws.StepName() != toStep {
		return jobstore.FeedbackNone, ""
	}
	text := stagenote.FeedbackLine(s.langOf(item.ProjectKey), item.ID, toStep, summary)
	state = jobstore.FeedbackNone
	if sid := s.currentSession(item.ID); sid != "" && s.deliver != nil {
		ctx, cancel := context.WithTimeout(context.Background(), deliverTimeout)
		out, err := s.deliver(ctx, Delivery{WorkItemID: item.ID, SessionID: sid, Step: toStep, Text: text})
		cancel()
		short := jobstore.SessionLabel(sid)
		switch {
		case err != nil:
			s.noteStage(item.ID, fmt.Sprintf("stage feedback: review annotations not delivered to session %s: %v", short, err), HistFeedback)
		case out == DeliveredNow:
			state, target = jobstore.FeedbackSession, short
			s.noteStage(item.ID, fmt.Sprintf("stage feedback: review annotations sent to session %s", short), HistFeedback)
		case out == DeliveredQueued:
			state, target = jobstore.FeedbackSession, short
			s.noteStage(item.ID, fmt.Sprintf("stage feedback: review annotations queued for session %s", short), HistFeedback)
		default:
			s.noteStage(item.ID, fmt.Sprintf("stage feedback: review annotations not delivered, session %s is offline", short), HistFeedback)
		}
	}
	if state == jobstore.FeedbackNone && s.say != nil {
		if jobID := s.reviewJobOf(item.ID); jobID != "" {
			if err := s.say(jobID, text); err == nil {
				state, target = jobstore.FeedbackJob, jobID
				s.noteStage(item.ID, "stage feedback: review annotations sent to review job "+jobID, HistFeedback)
			}
		}
	}
	if state == jobstore.FeedbackNone {
		s.noteStage(item.ID, "stage feedback: nobody could take the review annotations; they wait for a person", HistFeedback)
	}
	if err := s.store.SetReviewRoundFeedback(item.ID, round, state); err != nil {
		slog.Warn("stage review feedback", "work_item", item.ID, "err", err)
	}
	return state, target
}

// currentSession is the current session of a work item ("" = none).
func (s *Service) currentSession(id string) string {
	list, err := s.store.ListWorkItemSessions(id)
	if err != nil {
		return ""
	}
	for _, x := range list {
		if x.Role == "current" {
			return x.SessionID
		}
	}
	return ""
}

// reviewJobOf is the newest job linked to the work item with the review role ("" = none).
func (s *Service) reviewJobOf(id string) string {
	links, err := s.store.ListWorkLinksRole(id, jobstore.WorkLinkJob)
	if err != nil {
		return ""
	}
	best := jobstore.WorkLink{}
	run := 0
	if ws, ok, err := s.store.GetWorkStage(id); err == nil && ok {
		run = ws.Run
	}
	for _, l := range links {
		if l.Role == jobstore.WorkJobRoleReview && l.CreatedAt >= best.CreatedAt && (run == 0 || jobstore.RunMatches(l.StageRun, run)) {
			best = l
		}
	}
	return best.Ref
}

// pendingFeedback reports the review round whose annotations nobody took: the flow sits on
// its design step again and the newest round's feedback went nowhere.
func (s *Service) pendingFeedback(ws jobstore.WorkStage) (round int, ok bool) {
	if ws.StepName() != StepDesign {
		return 0, false
	}
	r, found, err := s.store.LatestReviewRound(ws.WorkItemID)
	if err != nil || !found || r.Feedback != jobstore.FeedbackNone {
		return 0, false
	}
	return r.Round, true
}

// hasOpenAnnotations reports whether the flow's newest review round has an unresolved
// annotation, so a `back` from review may go without a typed reason.
func (s *Service) hasOpenAnnotations(id string) bool {
	round, err := s.CurrentRound(id)
	if err != nil || round == 0 {
		return false
	}
	list, err := s.store.ListDocAnnotations(jobstore.AnnotationFilter{WorkItemID: id, Round: round, State: jobstore.AnnOpen})
	return err == nil && len(list) > 0
}
