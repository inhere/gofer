package httpapi

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/testutil/wait"
)

// A finished flow waits on its issue, which a client closes by pushing it to the server: the
// push itself wakes the work service, so the item is closed within the debounce rather than at
// the next 30s sweep (a container's `gofer issue close` only reaches the mirror this way).
func TestTrackerPushOfTheLastClosedIssueClosesAFinishedFlowsItem(t *testing.T) {
	t.Parallel()
	s := newTestServer(t, testToken, false)
	stop := make(chan struct{})
	defer close(stop)
	s.SetTrackerStore(s.jobs.Meta())
	go s.work.Run(stop)

	var v stageViewBody
	stageCall(t, s, http.MethodPost, "/v1/work-items/stage", map[string]any{"issue": "gofer-31", "template": "feature", "project": "self"}, http.StatusCreated, &v)
	open, _ := json.Marshal(map[string]any{"id": "gofer-31", "title": "x", "status": "open"})
	if err := s.jobs.Meta().UpsertTrackerIssue(jobstore.TrackerRecord{TrackerID: "t1", ID: "gofer-31", Body: open, Rev: 1}); err != nil {
		t.Fatal(err)
	}
	stageCall(t, s, http.MethodPost, "/v1/work-items/"+v.WorkItemID+"/stage/finish", map[string]any{"reason": "done"}, http.StatusOK, nil)
	if got := workGet(t, s, "/v1/work-items/"+v.WorkItemID); got.Status == "done" {
		t.Fatalf("item closed while its issue is still open: %+v", got)
	}

	closed, _ := json.Marshal(map[string]any{"id": "gofer-31", "title": "x", "status": "closed"})
	stageCall(t, s, http.MethodPost, "/v1/tracker/sync", map[string]any{
		"tracker_id": "t1", "project_key": "self",
		"issues": []map[string]any{{"id": "gofer-31", "body": json.RawMessage(closed), "rev": 1}},
	}, http.StatusOK, nil)

	wait.Until(t, 10*time.Second, "the item closes after the push", func() bool {
		return workGet(t, s, "/v1/work-items/"+v.WorkItemID).Status == "done"
	})
}
