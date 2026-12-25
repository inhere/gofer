package httpapi

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/inhere/gofer/internal/job"
	"github.com/inhere/gofer/internal/jobstore"
)

// A person ends the flow where it stands: the step is kept in the journal with the reason, the
// flow is done, and the item is closed once its issue is closed too.
func TestStageFinishIsAPersonsOwnEnd(t *testing.T) {
	t.Parallel()
	s := newTestServer(t, testToken, false)
	var v stageViewBody
	stageCall(t, s, http.MethodPost, "/v1/work-items/stage", map[string]any{"issue": "gofer-7", "template": "feature", "project": "self"}, http.StatusCreated, &v)

	var fin stageViewBody
	stageCall(t, s, http.MethodPost, "/v1/work-items/"+v.WorkItemID+"/stage/finish", map[string]any{"reason": "the issue was closed first"}, http.StatusOK, &fin)
	if fin.Status != jobstore.StageDone || fin.Step != "design" {
		t.Fatalf("finished flow = %+v", fin)
	}
	// A finished flow cannot be finished twice.
	stageCall(t, s, http.MethodPost, "/v1/work-items/"+v.WorkItemID+"/stage/finish", nil, http.StatusConflict, nil)
	// The journal keeps the step it was finished at and the reason, in the person's voice.
	after := workGet(t, s, "/v1/work-items/"+v.WorkItemID)
	found := false
	for _, j := range after.Journal {
		if j.Kind == jobstore.WorkJournalStage && j.By != "" && j.By != "system" && strings.Contains(j.Text, "stage finish:") && strings.Contains(j.Text, "the issue was closed first") {
			found = true
		}
	}
	if !found {
		t.Fatalf("finish journal = %+v", after.Journal)
	}
}

// The caller rule is approve's: a session's own request and a job credential are both refused.
func TestStageFinishIsRefusedInsideASessionAndForAJob(t *testing.T) {
	t.Parallel()
	s := newTestServer(t, testToken, false)
	registerSessionInProject(t, s, "sess-stage-cccc", "/ws/a", "self")
	var v stageViewBody
	stageCall(t, s, http.MethodPost, "/v1/work-items/stage", map[string]any{"issue": "gofer-8", "template": "feature", "project": "self"}, http.StatusCreated, &v)
	path := "/v1/work-items/" + v.WorkItemID + "/stage/finish"

	resp := stageDo(t, s, http.MethodPost, path, testToken, map[string]any{"reason": "x"}, map[string]string{sessionHeader: "sess-stage-cccc"})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("finish from a session = %d, want 403", resp.StatusCode)
	}
	resp.Body.Close()

	jobTok := seedJobToken(t, s, "job-stage-fin", jobstore.JobCredentialMember, "")
	seedWorkbenchJob(t, s, jobstore.JobRecord{ID: "job-stage-fin", Status: job.StatusRunning, StartedAt: time.Now().Unix()}, "stage job", "")
	resp = stageDo(t, s, http.MethodPost, path, jobTok, map[string]any{"reason": "x"}, nil)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("job credential finish = %d, want 403", resp.StatusCode)
	}
	resp.Body.Close()

	// The flow is untouched: a person can still finish it.
	stageCall(t, s, http.MethodPost, path, map[string]any{}, http.StatusOK, nil)
}

// The flow's view says the flow outlived its issue (the console's flow bar offers its two ways
// out from it).
func TestStageViewReportsAClosedIssue(t *testing.T) {
	t.Parallel()
	s := newTestServer(t, testToken, false)
	var v stageViewBody
	stageCall(t, s, http.MethodPost, "/v1/work-items/stage", map[string]any{"issue": "gofer-9", "template": "feature", "project": "self"}, http.StatusCreated, &v)
	body, _ := json.Marshal(map[string]any{"id": "gofer-9", "title": "x", "status": "open"})
	if err := s.jobs.Meta().UpsertTrackerIssue(jobstore.TrackerRecord{TrackerID: "t1", ID: "gofer-9", Body: body, Rev: 1}); err != nil {
		t.Fatal(err)
	}

	resp := stageDo(t, s, http.MethodGet, "/v1/work-items/"+v.WorkItemID+"/stage", testToken, nil, nil)
	var view struct {
		IssuesClosed bool `json:"issues_closed"`
	}
	decode(t, resp, &view)
	if view.IssuesClosed {
		t.Fatal("an open issue is not the orphan case")
	}

	closed, _ := json.Marshal(map[string]any{"id": "gofer-9", "title": "x", "status": "closed"})
	if err := s.jobs.Meta().UpsertTrackerIssue(jobstore.TrackerRecord{TrackerID: "t1", ID: "gofer-9", Body: closed, Rev: 2}); err != nil {
		t.Fatal(err)
	}
	resp = stageDo(t, s, http.MethodGet, "/v1/work-items/"+v.WorkItemID+"/stage", testToken, nil, nil)
	decode(t, resp, &view)
	if !view.IssuesClosed {
		t.Fatal("a closed issue must show up in the flow's view")
	}
}

// A work item marked done outside the flow (before a person's status write ended the flow with
// it) leaves the flow open: its view says so, and the console offers the same two exits.
func TestStageViewReportsAClosedItem(t *testing.T) {
	t.Parallel()
	s := newTestServer(t, testToken, false)
	var v stageViewBody
	stageCall(t, s, http.MethodPost, "/v1/work-items/stage", map[string]any{"issue": "gofer-8", "template": "feature", "project": "self"}, http.StatusCreated, &v)
	var view struct {
		ItemClosed bool `json:"item_closed"`
	}
	resp := stageDo(t, s, http.MethodGet, "/v1/work-items/"+v.WorkItemID+"/stage", testToken, nil, nil)
	decode(t, resp, &view)
	if view.ItemClosed {
		t.Fatal("an open item is not the closed-item case")
	}

	st, src := jobstore.WorkDone, jobstore.WorkSourceHuman
	if _, _, err := s.jobs.Meta().UpdateWorkItem(v.WorkItemID, jobstore.WorkItemPatch{Status: &st, StatusSource: &src}, 0, "human:a"); err != nil {
		t.Fatal(err)
	}
	resp = stageDo(t, s, http.MethodGet, "/v1/work-items/"+v.WorkItemID+"/stage", testToken, nil, nil)
	decode(t, resp, &view)
	if !view.ItemClosed {
		t.Fatal("a done item with an open flow must show up in the flow's view")
	}
}
