package httpapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/inhere/gofer/internal/job"
	"github.com/inhere/gofer/internal/jobstore"
)

type feedbackBody struct {
	Round     int    `json:"round"`
	Count     int    `json:"count"`
	SentTo    string `json:"sent_to"`
	Target    string `json:"target,omitempty"`
	Step      string `json:"step"`
	StepIndex int    `json:"step_index"`
}

// reviewAt puts item on the review step through the store: these tests are about sending the
// annotations, not about the gate that brings a flow there.
func reviewAt(t *testing.T, st *jobstore.Store, id string) {
	t.Helper()
	ws, ok, err := st.GetWorkStage(id)
	if err != nil || !ok {
		t.Fatalf("stage of %s: %v %v", id, ok, err)
	}
	idx := -1
	for i, name := range ws.Steps {
		if name == "review" {
			idx = i
		}
	}
	if idx < 0 {
		t.Fatalf("review is not a step of %v", ws.Steps)
	}
	applied, err := st.TransitionWorkStage(jobstore.StageTransition{
		WorkItemID: id, FromStep: ws.Step, ToStep: idx, ToStatus: jobstore.StageActive, Journal: "test: on review",
	})
	if err != nil || !applied {
		t.Fatalf("move to review: %v %v", applied, err)
	}
}

// TestStageReviewFeedbackOverHTTP: sending a round's unresolved annotations is a write of the
// flow's record (declared like stage back) that moves nothing; without an unresolved
// annotation it is refused with 409.
func TestStageReviewFeedbackOverHTTP(t *testing.T) {
	t.Parallel()
	s, repo := annServer(t)
	st := s.jobs.Meta()
	item, err := st.CreateWorkItem(jobstore.WorkItemInput{Title: "docs to review", ProjectKey: "self", By: "human:a"})
	if err != nil {
		t.Fatal(err)
	}
	var v stageViewBody
	stageCall(t, s, http.MethodPost, "/v1/work-items/"+item.ID+"/stage", map[string]any{"template": "feature"}, http.StatusCreated, &v)
	reviewAt(t, st, item.ID)
	if _, err := st.RecordReviewRound(item.ID, map[string]string{"docs/design/x.md": annGit(t, repo, "rev-parse", "HEAD")}); err != nil {
		t.Fatal(err)
	}
	base := "/v1/work-items/" + item.ID + "/review-feedback"

	// Round 1 has no annotation yet: there is nothing to send.
	stageCall(t, s, http.MethodPost, base, nil, http.StatusConflict, nil)

	var a annBody
	stageCall(t, s, http.MethodPost, "/v1/projects/self/annotations", map[string]any{
		"path": "docs/design/x.md", "quote": "the store keeps rows", "kind": "comment", "body": "which rows?", "work_item_id": item.ID,
	}, http.StatusCreated, &a)

	// A resident ACP session of the item takes the annotations (`job say`), so the answer names
	// the session and the flow stays on review.
	const uuid = "7b3f0c2d-4e66-4a55-8d0b-3b1f0c2d4e66"
	const jobID = "job-20261202-153000-ab12cd34"
	if err := st.UpsertJob(jobstore.JobRecord{ID: jobID, Status: "awaiting_input", Agent: "claude-acp", ProjectKey: "self", SessionID: uuid}); err != nil {
		t.Fatal(err)
	}
	if err := st.AttachWorkSession(item.ID, uuid, "human:a"); err != nil {
		t.Fatal(err)
	}
	sayer := &remindSayer{}
	s.work.SetSessionSayer(sayer)

	var fb feedbackBody
	stageCall(t, s, http.MethodPost, base, nil, http.StatusOK, &fb)
	if fb.Round != 1 || fb.Count != 1 || fb.SentTo != "session" || fb.Target == "" {
		t.Fatalf("feedback = %+v, want round 1's one annotation sent to the session", fb)
	}
	if fb.Step != "review" || sayer.id != jobID {
		t.Fatalf("feedback = %+v sayer = %+v, want the review step kept and the job spoken to", fb, sayer)
	}
	var got stageViewBody
	stageCall(t, s, http.MethodGet, "/v1/work-items/"+item.ID+"/stage", nil, http.StatusOK, &got)
	if got.Step != "review" || got.Status != "active" {
		t.Fatalf("stage after sending = %+v, want review/active (nothing moved)", got)
	}
	var rounds struct {
		Rounds []struct {
			Round    int    `json:"round"`
			Feedback string `json:"feedback"`
		} `json:"rounds"`
	}
	stageCall(t, s, http.MethodGet, "/v1/work-items/"+item.ID+"/review-rounds", nil, http.StatusOK, &rounds)
	if len(rounds.Rounds) != 1 || rounds.Rounds[0].Round != 1 || rounds.Rounds[0].Feedback != jobstore.FeedbackSession {
		t.Fatalf("rounds = %+v, want the one round fed to the session", rounds)
	}

	// The annotation is still unresolved (sending does not resolve it), so it may be sent again.
	stageCall(t, s, http.MethodPost, base, nil, http.StatusOK, nil)
}

// TestStageReviewFeedbackPermissions: a job credential reaches the route only inside its own
// project, as for stage back; an unknown item is 404 and a finished flow 409.
func TestStageReviewFeedbackPermissions(t *testing.T) {
	t.Parallel()
	s, _ := annServer(t)
	st := s.jobs.Meta()
	item, err := st.CreateWorkItem(jobstore.WorkItemInput{Title: "docs", ProjectKey: "self", By: "human:a"})
	if err != nil {
		t.Fatal(err)
	}
	stageCall(t, s, http.MethodPost, "/v1/work-items/"+item.ID+"/stage", map[string]any{"template": "feature"}, http.StatusCreated, nil)
	base := "/v1/work-items/" + item.ID + "/review-feedback"

	stageCall(t, s, http.MethodPost, "/v1/work-items/w-nope/review-feedback", nil, http.StatusNotFound, nil)

	// A job credential of another project cannot send this flow's annotations.
	otherTok := seedJobToken(t, s, "job-fb-other", jobstore.JobCredentialMember, "")
	seedWorkbenchJob(t, s, jobstore.JobRecord{ID: "job-fb-other", ProjectKey: "other", Status: job.StatusRunning, StartedAt: time.Now().Unix()}, "other job", "")
	resp := stageDo(t, s, http.MethodPost, base, otherTok, nil, nil)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("job of another project = %d, want 403", resp.StatusCode)
	}
	resp.Body.Close()

	// Its own project is not refused by the permission, only by the missing annotation (409).
	ownTok := seedJobToken(t, s, "job-fb-own", jobstore.JobCredentialMember, "")
	seedWorkbenchJob(t, s, jobstore.JobRecord{ID: "job-fb-own", ProjectKey: "self", Status: job.StatusRunning, StartedAt: time.Now().Unix()}, "own job", "")
	resp = stageDo(t, s, http.MethodPost, base, ownTok, nil, nil)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("job of the same project = %d, want 409 (nothing to send)", resp.StatusCode)
	}
	resp.Body.Close()
}

// TestStageFeedbackBodyIsStable guards the answer's shape: the run-time field names are what
// the console and `gofer stage feedback --json` read.
func TestStageFeedbackBodyIsStable(t *testing.T) {
	t.Parallel()
	raw, err := json.Marshal(feedbackBody{Round: 2, Count: 3, SentTo: "job", Target: "job-1", Step: "review", StepIndex: 1})
	if err != nil {
		t.Fatal(err)
	}
	var back map[string]any
	if err := json.NewDecoder(bytes.NewReader(raw)).Decode(&back); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"round", "count", "sent_to", "target", "step", "step_index"} {
		if _, ok := back[k]; !ok {
			t.Fatalf("the answer lacks %q: %s", k, raw)
		}
	}
}
