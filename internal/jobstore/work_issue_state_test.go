package jobstore

import (
	"encoding/json"
	"testing"
)

// The rule both services share: the item's issues are all closed, judged from the mirror only.
func TestAllLinkedIssuesClosed(t *testing.T) {
	s, _ := openTestDB(t)
	w, err := s.CreateWorkItem(WorkItemInput{Title: "t", Source: WorkOriginHuman})
	if err != nil {
		t.Fatal(err)
	}
	if _, all := s.AllLinkedIssuesClosed(w.ID); all {
		t.Fatal("an item with no issue link is never all-closed")
	}
	issue := func(trackerID, id, status string) {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"id": id, "title": id, "status": status})
		if err := s.UpsertTrackerIssue(TrackerRecord{TrackerID: trackerID, ID: id, Body: body, Rev: 1}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.AddWorkLink(w.ID, WorkLinkIssue, "g-1", "h"); err != nil {
		t.Fatal(err)
	}
	// Not in the mirror yet: unknown, which is not "closed".
	if _, all := s.AllLinkedIssuesClosed(w.ID); all {
		t.Fatal("an issue absent from the mirror must not count as closed")
	}
	issue("t1", "g-1", "open")
	if _, all := s.AllLinkedIssuesClosed(w.ID); all {
		t.Fatal("an open issue is not closed")
	}
	issue("t1", "g-1", "closed")
	issues, all := s.AllLinkedIssuesClosed(w.ID)
	if !all || len(issues) != 1 || issues[0] != "g-1" {
		t.Fatalf("closed issue = %v %v", issues, all)
	}
	// Two ids: one still open keeps the pair open; two mirror rows of one id must agree.
	if _, err := s.AddWorkLink(w.ID, WorkLinkIssue, "g-2", "h"); err != nil {
		t.Fatal(err)
	}
	issue("t1", "g-2", "closed")
	if _, all := s.AllLinkedIssuesClosed(w.ID); !all {
		t.Fatal("both issues are closed")
	}
	issue("t2", "g-2", "open") // the same id in another repository disagrees
	if _, all := s.AllLinkedIssuesClosed(w.ID); all {
		t.Fatal("two mirror rows of one id must agree")
	}
}

// The read-only judgement next to the rule: every linked issue's mirror state, with the
// repository its prefix names (and how old that mirror is) when the issue is missing.
func TestLinkedIssueStates(t *testing.T) {
	s, _ := openTestDB(t)
	if err := s.UpsertTrackerRepo(TrackerRepo{TrackerID: "repo-a", ProjectKey: "p", RelPath: "r", Prefix: "gofer", LastSyncAt: 1700}); err != nil {
		t.Fatal(err)
	}
	// A longer prefix of another repository claims the same ids: the longest one wins.
	if err := s.UpsertTrackerRepo(TrackerRepo{TrackerID: "repo-b", ProjectKey: "p", RelPath: "r2", Prefix: "gofer-sub", LastSyncAt: 1600}); err != nil {
		t.Fatal(err)
	}
	w, err := s.CreateWorkItem(WorkItemInput{Title: "t", Source: WorkOriginHuman})
	if err != nil {
		t.Fatal(err)
	}
	issue := func(trackerID, id, status string) {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"id": id, "title": id, "status": status})
		if err := s.UpsertTrackerIssue(TrackerRecord{TrackerID: trackerID, ID: id, Body: body, Rev: 1}); err != nil {
			t.Fatal(err)
		}
	}
	issue("repo-a", "gofer-1", "closed")
	issue("repo-a", "gofer-2", "open")
	for _, ref := range []string{"gofer-1", "gofer-2", "gofer-sub-3", "other-4"} {
		if _, err := s.AddWorkLink(w.ID, WorkLinkIssue, ref, "h"); err != nil {
			t.Fatal(err)
		}
	}
	states, err := s.LinkedIssueStates(w.ID)
	if err != nil {
		t.Fatal(err)
	}
	want := []LinkedIssueState{
		{IssueID: "gofer-1", State: IssueMirrorClosed, TrackerID: "repo-a"},
		{IssueID: "gofer-2", State: IssueMirrorOpen, TrackerID: "repo-a"},
		{IssueID: "gofer-sub-3", State: IssueMirrorMissing, TrackerID: "repo-b", LastSyncAt: 1600},
		{IssueID: "other-4", State: IssueMirrorMissing},
	}
	if len(states) != len(want) {
		t.Fatalf("states = %+v, want %d entries", states, len(want))
	}
	for i := range want {
		if states[i] != want[i] {
			t.Errorf("state %d = %+v, want %+v", i, states[i], want[i])
		}
	}
	// The judgement is read-only: the rule still treats a missing issue as not closed.
	if _, all := s.AllLinkedIssuesClosed(w.ID); all {
		t.Fatal("a missing issue must still count as not closed for the close rule")
	}
}
