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
