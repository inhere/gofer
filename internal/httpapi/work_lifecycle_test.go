package httpapi

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/inhere/gofer/internal/jobstore"
)

// A work item follows its goal, not the session it happens to be on: once the issue it was started
// for is closed by a tracker push, the session that keeps working no longer moves it, the journal
// says so once, and ending the item detaches the session — whose next turn then reads that it is on
// no work item (once).
func TestWorkItemStopsFollowingTheSessionOnceItsIssueIsClosed(t *testing.T) {
	t.Parallel()
	s := newTestServer(t, testToken, false)
	s.SetTrackerStore(s.jobs.Meta())
	registerSessionInProject(t, s, "sess-life-aaaa", "/ws/a", "self")

	var v stageViewBody
	resp := stageDo(t, s, http.MethodPost, "/v1/work-items/stage", testToken,
		map[string]any{"issue": "gofer-life1", "template": "feature", "project": "self"}, map[string]string{sessionHeader: "sess-life-aaaa"})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("stage start = %d", resp.StatusCode)
	}
	decode(t, resp, &v)
	body := func(status string) json.RawMessage {
		raw, _ := json.Marshal(map[string]any{"id": "gofer-life1", "title": "x", "status": status})
		return raw
	}
	if err := s.jobs.Meta().UpsertTrackerIssue(jobstore.TrackerRecord{TrackerID: "t1", ID: "gofer-life1", Body: body("open"), Rev: 1}); err != nil {
		t.Fatal(err)
	}
	// The session is on the item: its state drives the status.
	heartbeat(t, s, "sess-life-aaaa", map[string]any{"event": "Stop", "state": "waiting_reply"})
	s.work.SyncAll()
	if got := workGet(t, s, "/v1/work-items/"+v.WorkItemID); got.Status != "needs_me" {
		t.Fatalf("status = %s, want needs_me", got.Status)
	}

	// The issue is closed through the server's push endpoint; a session beat follows.
	stageCall(t, s, http.MethodPost, "/v1/tracker/sync", map[string]any{
		"tracker_id": "t1", "project_key": "self",
		"issues": []map[string]any{{"id": "gofer-life1", "body": body("closed"), "rev": 2}},
	}, http.StatusOK, nil)
	heartbeat(t, s, "sess-life-aaaa", map[string]any{"event": "UserPromptSubmit", "title": "接着做别的"})
	s.work.SyncAll()
	got := workGet(t, s, "/v1/work-items/"+v.WorkItemID)
	if got.Status != "needs_me" {
		t.Fatalf("a closed issue must not be re-derived from the session: %s", got.Status)
	}
	if n := settledJournalLines(t, got); n != 1 {
		t.Fatalf("the journal must say it once, got %d: %+v", n, got.Journal)
	}
	s.work.SyncAll()
	if n := settledJournalLines(t, workGet(t, s, "/v1/work-items/"+v.WorkItemID)); n != 1 {
		t.Fatalf("a second sweep repeats the line: %d", n)
	}

	// Ending it (a person finishes the flow) detaches the session.
	stageCall(t, s, http.MethodPost, "/v1/work-items/"+v.WorkItemID+"/stage/finish", map[string]any{"reason": "issue closed"}, http.StatusOK, nil)
	detail := workGet(t, s, "/v1/work-items/"+v.WorkItemID)
	if detail.Status != "done" {
		t.Fatalf("status = %s, want done", detail.Status)
	}
	if len(detail.SessionIDs) != 0 {
		t.Fatalf("the ended item still lists current sessions: %v", detail.SessionIDs)
	}
	if len(detail.Sessions) != 1 || detail.Sessions[0].Role != jobstore.WorkSessionPast {
		t.Fatalf("the session must stay as history: %+v", detail.Sessions)
	}

	// The next turn reads "no work item", and only that one.
	b, _ := sessionStageOf(t, s, http.MethodPost, "/v1/sessions/sess-life-aaaa/heartbeat", map[string]any{"event": "UserPromptSubmit", "title": "新活"})
	if b == nil || !b.NoWork || b.InFlow() {
		t.Fatalf("the next turn = %+v", b)
	}
	b, _ = sessionStageOf(t, s, http.MethodPost, "/v1/sessions/sess-life-aaaa/heartbeat", map[string]any{"event": "UserPromptSubmit", "title": "又一句"})
	if b == nil || b.NoWork {
		t.Fatalf("the hint must be said once: %+v", b)
	}
	// Nothing was created for the session.
	if items, _ := workList(t, s, "?session=sess-life-aaaa"); len(items) != 0 {
		t.Fatalf("the hint created work items: %+v", items)
	}
}

// heartbeat posts one hook beat of sid.
func heartbeat(t *testing.T, s *Server, sid string, body map[string]any) {
	t.Helper()
	resp := do(t, s, http.MethodPost, "/v1/sessions/"+sid+"/heartbeat", testToken, body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("heartbeat %s = %d", sid, resp.StatusCode)
	}
}

// settledJournalLines counts the "every linked issue is closed" lines (the completion write-back
// writes a note of its own about the same issue, so the kind alone does not identify them).
func settledJournalLines(t *testing.T, w wItem) int {
	t.Helper()
	n := 0
	for _, j := range w.Journal {
		if j.Kind == "note" && j.By == "system" && strings.Contains(j.Text, "不再随会话活动变化") {
			n++
		}
	}
	return n
}
