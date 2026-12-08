package work

import (
	"testing"

	"github.com/gookit/goutil/x/assert"

	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/jobstore"
)

// journalKindOf returns the item's journal lines of one kind (oldest first).
func journalKindOf(t *testing.T, st *jobstore.Store, id, kind string) []jobstore.WorkJournalEntry {
	t.Helper()
	js, err := st.ListWorkJournal(id, 200, 0)
	assert.NoErr(t, err)
	var out []jobstore.WorkJournalEntry
	for _, j := range js {
		if j.Kind == kind {
			out = append(out, j)
		}
	}
	return out
}

// settledNotes counts the "issues are closed" lines of the item; the completion write-back writes a
// note of its own, so the kind alone does not identify them.
func settledNotes(t *testing.T, st *jobstore.Store, id, issues string) int {
	t.Helper()
	want := i18n.T(i18n.Default, "work.journal.issues_settled", "issues", issues)
	n := 0
	for _, j := range journalKindOf(t, st, id, jobstore.WorkJournalNote) {
		if j.Text == want {
			n++
		}
	}
	return n
}

// sessionRoleMap maps a session id to its role on the item ("" = not on it at all).
func sessionRoleMap(t *testing.T, st *jobstore.Store, id string) map[string]string {
	t.Helper()
	rows, err := st.ListWorkItemSessions(id)
	assert.NoErr(t, err)
	out := map[string]string{}
	for _, r := range rows {
		out[r.SessionID] = r.Role
	}
	return out
}

// Once every issue the item links is closed the goal is met: what the session does next no longer
// moves the item, the journal says so exactly once, and the flow's own close still ends it.
func TestClosedIssuesStopTheSessionFromMovingTheItem(t *testing.T) {
	svc, st, _ := newSvc(t)
	session(t, st, "sess-life0001", jobstore.SessionIdle)
	w := draftFor(t, st, "sess-life0001", "修登录页")
	_, _ = st.AddWorkLink(w.ID, jobstore.WorkLinkIssue, "g-life1", "h")
	trackerIssue(t, st, "g-life1", "open")

	// The issue is open: the session's state still drives the item.
	_, _, err := st.TouchAgentSession("sess-life0001", jobstore.SessionHeartbeat{State: jobstore.SessionRunning})
	assert.NoErr(t, err)
	svc.SyncAll()
	got, _, _ := st.GetWorkItem(w.ID)
	assert.Eq(t, jobstore.WorkActive, got.Status)

	trackerIssue(t, st, "g-life1", "closed")
	_, _, err = st.TouchAgentSession("sess-life0001", jobstore.SessionHeartbeat{State: jobstore.SessionWaitingReply})
	assert.NoErr(t, err)
	svc.SyncAll()
	got, _, _ = st.GetWorkItem(w.ID)
	assert.Eq(t, jobstore.WorkActive, got.Status) // kept: no derivation from the session any more

	assert.Eq(t, 1, settledNotes(t, st, w.ID, "g-life1"))
	// A second sweep says nothing new.
	svc.SyncAll()
	assert.Eq(t, 1, settledNotes(t, st, w.ID, "g-life1"))

	// The flow that was started on it settles: the existing rule still closes the item.
	flowDone(t, st, w.ID)
	svc.SyncAll()
	got, _, _ = st.GetWorkItem(w.ID)
	assert.Eq(t, jobstore.WorkDone, got.Status)
	assert.Eq(t, 1, len(stageJournalOf(t, st, w.ID)))
}

// A reopened issue (or a new open one linked) puts the item back under the session: the mark of
// "already told" is dropped, and the next settling speaks again.
func TestReopenedIssuePutsTheItemBackUnderTheSession(t *testing.T) {
	svc, st, _ := newSvc(t)
	session(t, st, "sess-life0002", jobstore.SessionRunning)
	w := draftFor(t, st, "sess-life0002", "两段 work")
	_, _ = st.AddWorkLink(w.ID, jobstore.WorkLinkIssue, "g-life2", "h")
	trackerIssue(t, st, "g-life2", "closed")
	svc.SyncAll()
	assert.Eq(t, 1, settledNotes(t, st, w.ID, "g-life2"))

	trackerIssue(t, st, "g-life2", "open")
	_, _, err := st.TouchAgentSession("sess-life0002", jobstore.SessionHeartbeat{State: jobstore.SessionWaitingReply})
	assert.NoErr(t, err)
	svc.SyncAll()
	got, _, _ := st.GetWorkItem(w.ID)
	assert.Eq(t, jobstore.WorkNeedsMe, got.Status)

	trackerIssue(t, st, "g-life2", "closed")
	_, _, err = st.TouchAgentSession("sess-life0002", jobstore.SessionHeartbeat{State: jobstore.SessionRunning})
	assert.NoErr(t, err)
	svc.SyncAll()
	got, _, _ = st.GetWorkItem(w.ID)
	assert.Eq(t, jobstore.WorkNeedsMe, got.Status) // kept once more
	assert.Eq(t, 2, settledNotes(t, st, w.ID, "g-life2"))
}

// An item with no issue link is never settled that way: nothing says the work is over.
func TestItemWithoutIssuesStillFollowsItsSession(t *testing.T) {
	svc, st, _ := newSvc(t)
	session(t, st, "sess-life0003", jobstore.SessionIdle)
	w := draftFor(t, st, "sess-life0003", "没有 issue")
	_, _, err := st.TouchAgentSession("sess-life0003", jobstore.SessionHeartbeat{State: jobstore.SessionRunning})
	assert.NoErr(t, err)
	svc.SyncAll()
	got, _, _ := st.GetWorkItem(w.ID)
	assert.Eq(t, jobstore.WorkActive, got.Status)
	assert.Eq(t, 0, settledNotes(t, st, w.ID, ""))
}

// A person's status still wins: the settling rule only withholds the session derivation, it
// never writes a status of its own.
func TestHumanStatusStillWinsAfterTheIssuesClose(t *testing.T) {
	svc, st, _ := newSvc(t)
	session(t, st, "sess-life0004", jobstore.SessionRunning)
	w := draftFor(t, st, "sess-life0004", "人工放行")
	_, _ = st.AddWorkLink(w.ID, jobstore.WorkLinkIssue, "g-life4", "h")
	trackerIssue(t, st, "g-life4", "closed")
	svc.SyncAll()
	parked, src := jobstore.WorkParked, jobstore.WorkSourceHuman
	_, _, err := st.UpdateWorkItem(w.ID, jobstore.WorkItemPatch{Status: &parked, StatusSource: &src}, 0, "human:me")
	assert.NoErr(t, err)
	svc.SyncAll()
	got, _, _ := st.GetWorkItem(w.ID)
	assert.Eq(t, jobstore.WorkParked, got.Status)
	assert.Eq(t, jobstore.WorkSourceHuman, got.StatusSource)
}

// Ending an item moves its current sessions to the history and leaves each of them the "no work
// item" marker; the session's later activity writes nothing to the finished item.
func TestEndingAnItemDetachesItsSessions(t *testing.T) {
	svc, st, _ := newSvc(t)
	session(t, st, "sess-life0005", jobstore.SessionRunning)
	w := draftFor(t, st, "sess-life0005", "做完的活")
	_, _, err := st.TouchAgentSession("sess-life0005", jobstore.SessionHeartbeat{State: jobstore.SessionRunning})
	assert.NoErr(t, err)
	svc.SyncAll()
	assert.Eq(t, jobstore.WorkSessionCurrent, sessionRoleMap(t, st, w.ID)["sess-life0005"])

	done, src := jobstore.WorkDone, jobstore.WorkSourceHuman
	_, _, err = st.UpdateWorkItem(w.ID, jobstore.WorkItemPatch{Status: &done, StatusSource: &src}, 0, "human:me")
	assert.NoErr(t, err)
	assert.Eq(t, jobstore.WorkSessionPast, sessionRoleMap(t, st, w.ID)["sess-life0005"])
	// The item lists it as history only.
	view, err := svc.DetailIn("", w.ID, 50)
	assert.NoErr(t, err)
	assert.Eq(t, 0, len(view.SessionIDs))
	assert.Eq(t, 1, len(view.Sessions))

	// A beat of the session afterwards reaches neither the status nor the journal.
	before := len(journalKindOf(t, st, w.ID, jobstore.WorkJournalStatus))
	_, _, err = st.TouchAgentSession("sess-life0005", jobstore.SessionHeartbeat{State: jobstore.SessionWaitingReply})
	assert.NoErr(t, err)
	svc.MarkSessionDirty("sess-life0005")
	svc.SyncAll()
	got, _, _ := st.GetWorkItem(w.ID)
	assert.Eq(t, jobstore.WorkDone, got.Status)
	assert.Eq(t, before, len(journalKindOf(t, st, w.ID, jobstore.WorkJournalStatus)))

	// The marker is there for the session's next turn (internal/stage reads it once).
	v, err := st.GetWorkKV(jobstore.WorkNoWorkHintKey("sess-life0005"))
	assert.NoErr(t, err)
	assert.Eq(t, w.ID, v)
}

// Dropping an item detaches too, and so does the automatic close of a settled flow.
func TestDroppedAndAutoClosedItemsDetachTheirSessions(t *testing.T) {
	svc, st, _ := newSvc(t)
	session(t, st, "sess-life0006", jobstore.SessionRunning)
	dropped := draftFor(t, st, "sess-life0006", "放弃了")
	dst, dsrc := jobstore.WorkDropped, jobstore.WorkSourceHuman
	_, _, err := st.UpdateWorkItem(dropped.ID, jobstore.WorkItemPatch{Status: &dst, StatusSource: &dsrc}, 0, "human:me")
	assert.NoErr(t, err)
	assert.Eq(t, jobstore.WorkSessionPast, sessionRoleMap(t, st, dropped.ID)["sess-life0006"])

	session(t, st, "sess-life0007", jobstore.SessionRunning)
	auto := draftFor(t, st, "sess-life0007", "自动收尾")
	_, _ = st.AddWorkLink(auto.ID, jobstore.WorkLinkIssue, "g-life6", "h")
	trackerIssue(t, st, "g-life6", "closed")
	flowDone(t, st, auto.ID)
	svc.SyncAll()
	got, _, _ := st.GetWorkItem(auto.ID)
	assert.Eq(t, jobstore.WorkDone, got.Status)
	assert.Eq(t, jobstore.WorkSessionPast, sessionRoleMap(t, st, auto.ID)["sess-life0007"])
}
