package work

import (
	"encoding/json"
	"testing"

	"github.com/gookit/goutil/x/assert"

	"github.com/inhere/gofer/internal/jobstore"
)

// flowDone puts a finished flow on the item (the stage service writes this row; here only the
// status matters).
func flowDone(t *testing.T, st *jobstore.Store, id string) {
	t.Helper()
	if _, err := st.StartWorkStage(jobstore.WorkStage{
		WorkItemID: id, Template: "feature", Steps: []string{"design", "review", "done"}, ReviewMax: 2,
	}, "human:me"); err != nil {
		t.Fatal(err)
	}
	ws, _, err := st.GetWorkStage(id)
	if err != nil {
		t.Fatal(err)
	}
	applied, err := st.TransitionWorkStage(jobstore.StageTransition{
		WorkItemID: id, FromStep: ws.Step, ToStep: ws.Step, ToStatus: jobstore.StageDone, Journal: "stage finish: test",
	})
	if err != nil || !applied {
		t.Fatalf("finish the flow: %v %v", applied, err)
	}
}

func trackerIssue(t *testing.T, st *jobstore.Store, id, status string) {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"id": id, "title": id, "status": status})
	assert.NoErr(t, st.UpsertTrackerIssue(jobstore.TrackerRecord{TrackerID: "t1", ID: id, Body: body, Rev: 1}))
}

func stageJournalOf(t *testing.T, st *jobstore.Store, id string) []jobstore.WorkJournalEntry {
	t.Helper()
	js, err := st.ListWorkJournal(id, 200, 0)
	assert.NoErr(t, err)
	var out []jobstore.WorkJournalEntry
	for _, j := range js {
		if j.By == stageCloseBy {
			out = append(out, j)
		}
	}
	return out
}

// The flow reached done: closing its issue closes the item, and the journal says gofer did it.
func TestFlowDoneThenIssueClosedClosesTheItem(t *testing.T) {
	svc, st, _ := newSvc(t)
	w, _ := st.CreateWorkItem(jobstore.WorkItemInput{Title: "修 bug", Source: jobstore.WorkOriginHuman})
	_, _ = st.AddWorkLink(w.ID, jobstore.WorkLinkIssue, "g-1", "h")
	trackerIssue(t, st, "g-1", "open")
	flowDone(t, st, w.ID)

	svc.SyncAll()
	got, _, _ := st.GetWorkItem(w.ID)
	assert.Eq(t, jobstore.WorkActive, got.Status) // the issue is still open

	trackerIssue(t, st, "g-1", "closed") // the tracker sync closes it: no change of its own
	svc.SyncAll()
	got, _, _ = st.GetWorkItem(w.ID)
	assert.Eq(t, jobstore.WorkDone, got.Status)
	lines := stageJournalOf(t, st, w.ID)
	assert.Eq(t, 1, len(lines))
	assert.True(t, len(lines[0].Text) > 0)
}

// The other order: the issue is closed first and the flow finishes afterwards (the flow's own
// settle hook, which the httpapi wiring calls).
func TestIssueClosedThenFlowDoneClosesTheItem(t *testing.T) {
	svc, st, _ := newSvc(t)
	w, _ := st.CreateWorkItem(jobstore.WorkItemInput{Title: "修 bug", Source: jobstore.WorkOriginHuman})
	_, _ = st.AddWorkLink(w.ID, jobstore.WorkLinkIssue, "g-2", "h")
	trackerIssue(t, st, "g-2", "closed")
	flowDone(t, st, w.ID)

	svc.SyncAll()
	got, _, _ := st.GetWorkItem(w.ID)
	// The sweep of the same rule is the hook that notices this order.
	assert.Eq(t, jobstore.WorkDone, got.Status)
	assert.Eq(t, jobstore.WorkSourceAuto, got.StatusSource)
	assert.Eq(t, 1, len(stageJournalOf(t, st, w.ID)))

	// The flow's own settle hook closes an item the sweep has not seen yet.
	w2, _ := st.CreateWorkItem(jobstore.WorkItemInput{Title: "另一件", Source: jobstore.WorkOriginHuman})
	_, _ = st.AddWorkLink(w2.ID, jobstore.WorkLinkIssue, "g-2b", "h")
	trackerIssue(t, st, "g-2b", "closed")
	flowDone(t, st, w2.ID)
	svc.AutoCloseStageDone(w2.ID) // what Deps.Settle calls when the flow reaches done
	got, _, _ = st.GetWorkItem(w2.ID)
	assert.Eq(t, jobstore.WorkDone, got.Status)
	assert.Eq(t, jobstore.WorkSourceAuto, got.StatusSource)
}

// A person's (or a report's) status is not gofer's to overwrite, and an item with no issue link
// is not closed either: nothing says the work is over.
func TestStageCloseLeavesAHumanStatusAndAnIssuelessItemAlone(t *testing.T) {
	svc, st, _ := newSvc(t)
	w, _ := st.CreateWorkItem(jobstore.WorkItemInput{Title: "人工放行", Source: jobstore.WorkOriginHuman})
	_, _ = st.AddWorkLink(w.ID, jobstore.WorkLinkIssue, "g-3", "h")
	trackerIssue(t, st, "g-3", "closed")
	flowDone(t, st, w.ID)
	st2, src := jobstore.WorkReview, jobstore.WorkSourceHuman
	_, _, err := st.UpdateWorkItem(w.ID, jobstore.WorkItemPatch{Status: &st2, StatusSource: &src}, 0, "human:me")
	assert.NoErr(t, err)

	svc.AutoCloseStageDone(w.ID)
	got, _, _ := st.GetWorkItem(w.ID)
	assert.Eq(t, jobstore.WorkReview, got.Status)
	assert.Eq(t, 0, len(stageJournalOf(t, st, w.ID)))

	bare, _ := st.CreateWorkItem(jobstore.WorkItemInput{Title: "没有 issue", Source: jobstore.WorkOriginHuman})
	flowDone(t, st, bare.ID)
	svc.AutoCloseStageDone(bare.ID)
	got, _, _ = st.GetWorkItem(bare.ID)
	assert.Eq(t, jobstore.WorkActive, got.Status)
}

// A flow that is still in progress closes nothing, whatever the tracker says.
func TestStageCloseWaitsForTheFlowToFinish(t *testing.T) {
	svc, st, _ := newSvc(t)
	w, _ := st.CreateWorkItem(jobstore.WorkItemInput{Title: "还在做", Source: jobstore.WorkOriginHuman})
	_, _ = st.AddWorkLink(w.ID, jobstore.WorkLinkIssue, "g-4", "h")
	trackerIssue(t, st, "g-4", "closed")
	_, err := st.StartWorkStage(jobstore.WorkStage{WorkItemID: w.ID, Template: "feature", Steps: []string{"design", "done"}, ReviewMax: 2}, "human:me")
	assert.NoErr(t, err)

	svc.AutoCloseStageDone(w.ID)
	got, _, _ := st.GetWorkItem(w.ID)
	assert.Eq(t, jobstore.WorkActive, got.Status)
}
