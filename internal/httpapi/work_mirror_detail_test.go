package httpapi

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/inhere/gofer/internal/jobstore"
)

// The work-item detail — the console's page and `gofer work show` share it — reports the
// tracker-mirror state of every linked issue (an additive field) and, when the mirror does not
// hold one of them, the sentence that says which repository has to sync. A mirrored issue
// leaves no hint.
func TestWorkDetailIssueMirrorHint(t *testing.T) {
	t.Parallel()
	s := newTestServer(t, testToken, false)
	w, err := s.jobs.Meta().CreateWorkItem(jobstore.WorkItemInput{Title: "镜像里没有", Source: jobstore.WorkOriginHuman})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.jobs.Meta().AddWorkLink(w.ID, jobstore.WorkLinkIssue, "gofer-miss", "h"); err != nil {
		t.Fatal(err)
	}

	resp := do(t, s, http.MethodGet, "/v1/work-items/"+w.ID, testToken, nil)
	var raw map[string]any
	decode(t, resp, &raw)
	if _, ok := raw["issue_mirror"]; !ok {
		t.Errorf("detail JSON has no issue_mirror: %v", raw)
	}
	if _, ok := raw["issue_mirror_hint"]; !ok {
		t.Errorf("detail JSON has no issue_mirror_hint: %v", raw)
	}

	d := itemDetail(t, s, w.ID)
	if len(d.IssueMirror) != 1 || d.IssueMirror[0].IssueID != "gofer-miss" || d.IssueMirror[0].State != jobstore.IssueMirrorMissing {
		t.Fatalf("issue_mirror = %+v", d.IssueMirror)
	}
	if !strings.Contains(d.IssueMirrorHint, "gofer-miss") || !strings.Contains(d.IssueMirrorHint, "gofer repo sync") {
		t.Fatalf("issue_mirror_hint = %q", d.IssueMirrorHint)
	}

	// The mirror takes the issue, closed: the hint is gone (the item is not held open any more).
	body, _ := json.Marshal(map[string]any{"id": "gofer-miss", "title": "gofer-miss", "status": "closed"})
	if err := s.jobs.Meta().UpsertTrackerIssue(jobstore.TrackerRecord{TrackerID: "t1", ID: "gofer-miss", Body: body, Rev: 1}); err != nil {
		t.Fatal(err)
	}
	d = itemDetail(t, s, w.ID)
	if d.IssueMirrorHint != "" {
		t.Fatalf("issue_mirror_hint = %q, want none for a mirrored issue", d.IssueMirrorHint)
	}
	if len(d.IssueMirror) != 1 || d.IssueMirror[0].State != jobstore.IssueMirrorClosed {
		t.Fatalf("issue_mirror = %+v", d.IssueMirror)
	}
}
