package httpapi

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/inhere/gofer/internal/jobstore"
)

func startFlowOnNewItem(t *testing.T, s *Server, issue string) string {
	t.Helper()
	var v stageViewBody
	stageCall(t, s, http.MethodPost, "/v1/work-items/stage", map[string]any{"issue": issue, "template": "feature", "project": "self"}, http.StatusCreated, &v)
	return v.WorkItemID
}

func flowStatus(t *testing.T, s *Server, id string) string {
	t.Helper()
	var v stageViewBody
	stageCall(t, s, http.MethodGet, "/v1/work-items/"+id+"/stage", nil, http.StatusOK, &v)
	return v.Status
}

// A person marking the item done ends the flow in progress through the finish path, with the
// reason in the journal; marking it dropped drops the flow.
func TestPatchWorkStatusByAPersonEndsTheFlow(t *testing.T) {
	t.Parallel()
	s := newTestServer(t, testToken, false)

	done := startFlowOnNewItem(t, s, "gofer-sd1")
	stageCall(t, s, http.MethodPatch, "/v1/work-items/"+done, map[string]any{"status": "done"}, http.StatusOK, nil)
	if got := flowStatus(t, s, done); got != jobstore.StageDone {
		t.Fatalf("flow after the item was marked done = %q, want done", got)
	}
	found := false
	for _, j := range workGet(t, s, "/v1/work-items/"+done).Journal {
		if j.Kind == jobstore.WorkJournalStage && strings.Contains(j.Text, "stage finish:") && (strings.Contains(j.Text, "工作项被标完成") || strings.Contains(j.Text, "Work item marked done")) {
			found = true
		}
	}
	if !found {
		t.Fatalf("no finish line with the reason in the journal")
	}

	dropped := startFlowOnNewItem(t, s, "gofer-sd2")
	stageCall(t, s, http.MethodPatch, "/v1/work-items/"+dropped, map[string]any{"status": "dropped"}, http.StatusOK, nil)
	if got := flowStatus(t, s, dropped); got != jobstore.StageDropped {
		t.Fatalf("flow after the item was dropped = %q, want dropped", got)
	}

	// Another status leaves the flow alone.
	other := startFlowOnNewItem(t, s, "gofer-sd3")
	stageCall(t, s, http.MethodPatch, "/v1/work-items/"+other, map[string]any{"status": "parked"}, http.StatusOK, nil)
	if got := flowStatus(t, s, other); got != jobstore.StageActive {
		t.Fatalf("flow after a park = %q, want active", got)
	}
}

// A session's own status write does not end the flow: finish / drop are a person's.
func TestPatchWorkStatusFromASessionLeavesTheFlow(t *testing.T) {
	t.Parallel()
	s := newTestServer(t, testToken, false)
	registerSessionInProject(t, s, "sess-settle-dddd", "/ws/a", "self")
	id := startFlowOnNewItem(t, s, "gofer-sd4")

	resp := stageDo(t, s, http.MethodPatch, "/v1/work-items/"+id, testToken, map[string]any{"status": "done"}, map[string]string{sessionHeader: "sess-settle-dddd"})
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("session patch = %d, want 200 (the item write itself is allowed)", resp.StatusCode)
	}
	if got := flowStatus(t, s, id); got != jobstore.StageActive {
		t.Fatalf("flow after a session marked the item done = %q, want still active", got)
	}
}

// The server wires the mirror's closed-issue hook to the work service: a flow that finished
// first and an issue that is closed afterwards (a repo sync) settle the item at once.
func TestIssueClosedInTheMirrorSettlesAFinishedFlowsItem(t *testing.T) {
	t.Parallel()
	s := newTestServer(t, testToken, false)
	id := startFlowOnNewItem(t, s, "gofer-sd5")
	body, _ := json.Marshal(map[string]any{"id": "gofer-sd5", "title": "t", "status": "open"})
	if err := s.jobs.Meta().UpsertTrackerIssue(jobstore.TrackerRecord{TrackerID: "t-sd5", ID: "gofer-sd5", Body: body, Rev: 1}); err != nil {
		t.Fatal(err)
	}
	stageCall(t, s, http.MethodPost, "/v1/work-items/"+id+"/stage/finish", map[string]any{"reason": "done early"}, http.StatusOK, nil)
	if got := workGet(t, s, "/v1/work-items/"+id).Status; got == jobstore.WorkDone {
		t.Fatalf("item = %q before its issue was closed", got)
	}

	body, _ = json.Marshal(map[string]any{"id": "gofer-sd5", "title": "t", "status": "closed"})
	if err := s.jobs.Meta().UpsertTrackerIssue(jobstore.TrackerRecord{TrackerID: "t-sd5", ID: "gofer-sd5", Body: body, Rev: 2}); err != nil {
		t.Fatal(err)
	}
	if got := workGet(t, s, "/v1/work-items/"+id).Status; got != jobstore.WorkDone {
		t.Fatalf("item = %q after the issue was closed, want done", got)
	}
}
