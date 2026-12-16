package work

import (
	"strings"
	"testing"

	"github.com/gookit/goutil/x/assert"

	"github.com/inhere/gofer/internal/jobstore"
)

// heldLetterOn stores a letter to the sender's own capture box and parks it as held on item,
// the shape mail.Service leaves behind for a to=caller letter from the same caller.
func heldLetterOn(t *testing.T, st *jobstore.Store, itemID string) jobstore.Mail {
	t.Helper()
	m, err := st.InsertMail(jobstore.MailInput{
		FromKind: jobstore.MailKindCaller, FromCaller: "human:a",
		ToAddress: "caller", ToKind: jobstore.MailKindCaller, ToCaller: "human:a",
		Body: "自测",
	})
	assert.NoErr(t, err)
	_, ok, err := st.HoldMail(m.ID, "caller: the sender's own capture box")
	assert.NoErr(t, err)
	assert.True(t, ok)
	_, err = st.SetMailCaptureItem(m.ID, itemID)
	assert.NoErr(t, err)
	return m
}

func mailState(t *testing.T, st *jobstore.Store, id int64) string {
	t.Helper()
	m, ok, err := st.GetMail(id)
	assert.NoErr(t, err)
	assert.True(t, ok)
	return m.State
}

// gofer-p72e: dropping a capture-box item withdraws the held letter it was recorded as, so the
// mailbox stops counting it as 待指派; the journal says so.
func TestDroppingCapturedItemWithdrawsItsHeldLetter(t *testing.T) {
	svc, st, _ := newSvc(t)
	c := mustCaptured(t, st, "自测")
	held := heldLetterOn(t, st, c.ID)
	sent := dispatchedLetter(t, st, c.ID, "交给会话的信") // pending, not held: left alone

	status := jobstore.WorkDropped
	_, err := svc.Update(c.ID, jobstore.WorkItemPatch{Status: &status, FromCapture: true}, 0, "human:a")
	assert.NoErr(t, err)

	assert.Eq(t, jobstore.MailCancelled, mailState(t, st, held.ID))
	assert.Eq(t, jobstore.MailPending, mailState(t, st, sent.ID))
	assert.True(t, strings.Contains(journalOf(t, st, c.ID), "#"+itoa(held.ID)+" 已撤回"))
}

// A dispatch (the item leaves the box through FinishDispatch) settles the held letter too.
func TestDispatchingCapturedItemWithdrawsItsHeldLetter(t *testing.T) {
	svc, st, _ := newSvc(t)
	c := mustCaptured(t, st, "自测")
	held := heldLetterOn(t, st, c.ID)

	_, err := svc.FinishDispatch(c.ID, jobstore.WorkActive, "", "", "", "human:a")
	assert.NoErr(t, err)
	assert.Eq(t, jobstore.MailCancelled, mailState(t, st, held.ID))
}

// An edit that keeps the item in the box (a title change) does not touch its letter.
func TestEditingCapturedItemKeepsItsHeldLetter(t *testing.T) {
	svc, st, _ := newSvc(t)
	c := mustCaptured(t, st, "自测")
	held := heldLetterOn(t, st, c.ID)

	title := "改个标题"
	_, err := svc.Update(c.ID, jobstore.WorkItemPatch{Title: &title}, 0, "human:a")
	assert.NoErr(t, err)
	assert.Eq(t, jobstore.MailHeld, mailState(t, st, held.ID))
}
