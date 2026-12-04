package work

import (
	"encoding/json"
	"testing"

	"github.com/gookit/goutil/x/assert"

	"github.com/inhere/gofer/internal/jobstore"
)

// The flow is already done and the issue is closed afterwards: the mirror write itself settles
// the item, with no sweep in between (the sweep's 30s tick is not what closes it).
func TestIssueClosedAfterFlowDoneClosesTheItemAtOnce(t *testing.T) {
	svc, st, _ := newSvc(t)
	st.SetTrackerIssueClosedHook(svc.AutoCloseOnIssueClosed)
	w, _ := st.CreateWorkItem(jobstore.WorkItemInput{Title: "修 bug", Source: jobstore.WorkOriginHuman})
	_, _ = st.AddWorkLink(w.ID, jobstore.WorkLinkIssue, "g-ev1", "h")
	trackerIssue(t, st, "g-ev1", "open")
	flowDone(t, st, w.ID)
	got, _, _ := st.GetWorkItem(w.ID)
	assert.Eq(t, jobstore.WorkActive, got.Status) // the issue is still open

	trackerIssue(t, st, "g-ev1", "closed") // no SyncAll
	got, _, _ = st.GetWorkItem(w.ID)
	assert.Eq(t, jobstore.WorkDone, got.Status)
	assert.Eq(t, jobstore.WorkSourceAuto, got.StatusSource)
	assert.Eq(t, 1, len(stageJournalOf(t, st, w.ID)))
}

// The same rule decides: a flow still in progress, or another linked issue still open, leaves
// the item alone.
func TestIssueClosedEventLeavesItemsTheRuleDoesNotClose(t *testing.T) {
	svc, st, _ := newSvc(t)
	st.SetTrackerIssueClosedHook(svc.AutoCloseOnIssueClosed)

	running, _ := st.CreateWorkItem(jobstore.WorkItemInput{Title: "还在走", Source: jobstore.WorkOriginHuman})
	_, _ = st.AddWorkLink(running.ID, jobstore.WorkLinkIssue, "g-ev2", "h")
	_, err := st.StartWorkStage(jobstore.WorkStage{WorkItemID: running.ID, Template: "feature", Steps: []string{"design", "review", "done"}, ReviewMax: 2}, "human:me")
	assert.NoErr(t, err)

	twoIssues, _ := st.CreateWorkItem(jobstore.WorkItemInput{Title: "两个 issue", Source: jobstore.WorkOriginHuman})
	_, _ = st.AddWorkLink(twoIssues.ID, jobstore.WorkLinkIssue, "g-ev3", "h")
	_, _ = st.AddWorkLink(twoIssues.ID, jobstore.WorkLinkIssue, "g-ev4", "h")
	trackerIssue(t, st, "g-ev4", "open")
	flowDone(t, st, twoIssues.ID)

	trackerIssue(t, st, "g-ev2", "closed")
	trackerIssue(t, st, "g-ev3", "closed")
	for _, id := range []string{running.ID, twoIssues.ID} {
		got, _, _ := st.GetWorkItem(id)
		assert.Eq(t, jobstore.WorkActive, got.Status)
	}
}

// A person closing the issue on the server (PatchTrackerIssue) and a repository pushing it
// (SyncTrackerIssue) both reach the item.
func TestIssueClosedThroughServerEditAndSyncReachTheItem(t *testing.T) {
	svc, st, _ := newSvc(t)
	st.SetTrackerIssueClosedHook(svc.AutoCloseOnIssueClosed)

	edited, _ := st.CreateWorkItem(jobstore.WorkItemInput{Title: "服务端关", Source: jobstore.WorkOriginHuman})
	_, _ = st.AddWorkLink(edited.ID, jobstore.WorkLinkIssue, "g-ev5", "h")
	trackerIssue(t, st, "g-ev5", "open")
	flowDone(t, st, edited.ID)
	_, err := st.PatchTrackerIssue("t1", "g-ev5", 0, map[string]json.RawMessage{"status": json.RawMessage(`"closed"`)}, "2026-12-03T00:00:00Z", "human:me")
	assert.NoErr(t, err)
	got, _, _ := st.GetWorkItem(edited.ID)
	assert.Eq(t, jobstore.WorkDone, got.Status)

	pushed, _ := st.CreateWorkItem(jobstore.WorkItemInput{Title: "同步关", Source: jobstore.WorkOriginHuman})
	_, _ = st.AddWorkLink(pushed.ID, jobstore.WorkLinkIssue, "g-ev6", "h")
	flowDone(t, st, pushed.ID)
	body, _ := json.Marshal(map[string]any{"id": "g-ev6", "title": "g-ev6", "status": "closed"})
	_, err = st.SyncTrackerIssue(jobstore.TrackerRecord{TrackerID: "t1", ID: "g-ev6", Body: body}, 0)
	assert.NoErr(t, err)
	got, _, _ = st.GetWorkItem(pushed.ID)
	assert.Eq(t, jobstore.WorkDone, got.Status)
}
