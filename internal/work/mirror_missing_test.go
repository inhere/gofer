package work

import (
	"strings"
	"testing"

	"github.com/gookit/goutil/x/assert"

	"github.com/inhere/gofer/internal/jobstore"
)

// A flow that reached done cannot close while an issue it links is absent from the tracker
// mirror: the item is reported as stranded (the 「等我」 hint card) and its detail says which
// repository has to sync. Everything is derived on read, so the report goes away with the fact.
func TestMirrorMissingReportsStrandedItemsAndDetailHint(t *testing.T) {
	svc, st, _ := newSvc(t)
	st.SetTrackerIssueClosedHook(svc.AutoCloseOnIssueClosed)
	stuck, _ := st.CreateWorkItem(jobstore.WorkItemInput{Title: "镜像里没有", Source: jobstore.WorkOriginHuman})
	_, _ = st.AddWorkLink(stuck.ID, jobstore.WorkLinkIssue, "gofer-miss", "h")
	flowDone(t, st, stuck.ID)

	items, err := svc.MirrorMissing()
	assert.NoErr(t, err)
	if len(items) != 1 || items[0].WorkItemID != stuck.ID || len(items[0].Issues) != 1 || items[0].Issues[0] != "gofer-miss" {
		t.Fatalf("stranded items = %+v", items)
	}

	d, err := svc.DetailIn("en", stuck.ID, 20)
	assert.NoErr(t, err)
	if d.IssueMirrorHint == "" || !strings.Contains(d.IssueMirrorHint, "gofer-miss") || !strings.Contains(d.IssueMirrorHint, "gofer repo sync") {
		t.Fatalf("detail hint = %q", d.IssueMirrorHint)
	}
	if len(d.IssueMirror) != 1 || d.IssueMirror[0].State != jobstore.IssueMirrorMissing {
		t.Fatalf("issue mirror = %+v", d.IssueMirror)
	}

	// The mirror takes the issue closed: the item closes by itself and nothing is stranded.
	trackerIssue(t, st, "gofer-miss", "closed")
	items, err = svc.MirrorMissing()
	assert.NoErr(t, err)
	if len(items) != 0 {
		t.Fatalf("after the issue closed, stranded items = %+v", items)
	}
	d, err = svc.DetailIn("en", stuck.ID, 20)
	assert.NoErr(t, err)
	if d.IssueMirrorHint != "" {
		t.Fatalf("a mirrored issue must not leave a hint: %q", d.IssueMirrorHint)
	}
}

// Only the item the close rule would otherwise settle is stranded: a flow still in progress, an
// issue the mirror holds open, and an item a person set the status of are all left out.
func TestMirrorMissingLeavesItemsTheRuleDoesNotSettle(t *testing.T) {
	svc, st, _ := newSvc(t)
	running, _ := st.CreateWorkItem(jobstore.WorkItemInput{Title: "还在走", Source: jobstore.WorkOriginHuman})
	_, _ = st.AddWorkLink(running.ID, jobstore.WorkLinkIssue, "gofer-run", "h")
	_, err := st.StartWorkStage(jobstore.WorkStage{WorkItemID: running.ID, Template: "feature", Steps: []string{"design", "review", "done"}, ReviewMax: 2}, "human:me")
	assert.NoErr(t, err)

	openIssue, _ := st.CreateWorkItem(jobstore.WorkItemInput{Title: "issue 还开着", Source: jobstore.WorkOriginHuman})
	_, _ = st.AddWorkLink(openIssue.ID, jobstore.WorkLinkIssue, "gofer-open", "h")
	trackerIssue(t, st, "gofer-open", "open")
	flowDone(t, st, openIssue.ID)

	human, _ := st.CreateWorkItem(jobstore.WorkItemInput{Title: "人自己定的状态", Source: jobstore.WorkOriginHuman})
	_, _ = st.AddWorkLink(human.ID, jobstore.WorkLinkIssue, "gofer-human", "h")
	flowDone(t, st, human.ID)
	st2 := jobstore.WorkNeedsMe
	src := jobstore.WorkSourceHuman
	_, _, err = st.UpdateWorkItem(human.ID, jobstore.WorkItemPatch{Status: &st2, StatusSource: &src}, 0, "human:me")
	assert.NoErr(t, err)

	items, err := svc.MirrorMissing()
	assert.NoErr(t, err)
	if len(items) != 0 {
		t.Fatalf("items the rule does not settle must not be reported: %+v", items)
	}
}
