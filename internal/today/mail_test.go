package today

import (
	"testing"

	"github.com/gookit/goutil/x/assert"

	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/jobstore"
)

// heldMail inserts one letter nobody could receive and parks it as held (that is what the
// mailbox does when an address matches no unique recipient or the deadline passes).
func heldMail(t *testing.T, st *jobstore.Store, in jobstore.MailInput) jobstore.Mail {
	t.Helper()
	m, err := st.InsertMail(in)
	assert.NoErr(t, err)
	held, ok, err := st.HoldMail(m.ID, "topic:nobody matched no deliverable session")
	assert.NoErr(t, err)
	assert.True(t, ok)
	return held
}

func TestMailHeldSummaryCard(t *testing.T) {
	svc, st := newTestService(t)

	// No held letter: no card.
	cards, err := svc.Decisions(false)
	assert.NoErr(t, err)
	_, ok := find(cards, MailHeldCardKey)
	assert.False(t, ok)

	first := heldMail(t, st, jobstore.MailInput{
		FromKind: jobstore.MailKindSession, FromID: "s-abcdef1234567", FromCaller: "c1",
		ToAddress: "topic:nobody", Body: "第一封没人收的信",
	})
	second := heldMail(t, st, jobstore.MailInput{
		FromKind: jobstore.MailKindCaller, FromCaller: "c2",
		ToAddress: "path:nowhere", Body: "第二封没人收的信",
	})

	cards, err = svc.Decisions(false)
	assert.NoErr(t, err)
	sum, ok := find(cards, MailHeldCardKey)
	assert.True(t, ok)
	assert.Eq(t, KindMailHeld, sum.Kind)
	assert.Eq(t, "信箱", sum.Tag)
	assert.Eq(t, "信件 2 封待指派", sum.Title)
	assert.Eq(t, []string{"open"}, actionIDs(sum.Actions))
	assert.Eq(t, MailHeldLink, sum.Actions[0].Value)
	// The summary line describes the NEWEST held letter (the second one).
	assert.Eq(t, "调用方 c2 → path:nowhere：第二封没人收的信", sum.Summary)
	// WaitingSince is the oldest letter's creation, activity the newest one's.
	assert.Eq(t, first.CreatedAt, sum.WaitingSince)
	assert.Eq(t, second.CreatedAt, sum.ActivityAt)

	alive, err := svc.cardAlive(MailHeldCardKey)
	assert.NoErr(t, err)
	assert.True(t, alive)

	// Readdressing / cancelling one letter (held → cancelled) drops the count.
	cancelled, ok, err := st.CancelMail(second.ID, "cancelled by the test")
	assert.NoErr(t, err)
	assert.True(t, ok)
	assert.Eq(t, jobstore.MailCancelled, cancelled.State)
	cards, _ = svc.Decisions(false)
	sum, _ = find(cards, MailHeldCardKey)
	assert.Eq(t, "信件 1 封待指派", sum.Title)

	// A letter that is only pending (in flight) is not 「待指派」 and must not be counted.
	_, err = st.InsertMail(jobstore.MailInput{
		FromKind: jobstore.MailKindSession, FromID: "s1", ToKind: jobstore.MailKindSession, ToID: "s2",
		ToAddress: "session:s2", Body: "投递中的信",
	})
	assert.NoErr(t, err)
	cards, _ = svc.Decisions(false)
	sum, _ = find(cards, MailHeldCardKey)
	assert.Eq(t, "信件 1 封待指派", sum.Title)
}

func TestMailHeldSummaryLineFallsBackWithoutAnAddress(t *testing.T) {
	st := jobstore.Mail{}
	assert.Eq(t, "未知来源 → （无地址）：", mailHeldSummary(i18n.ZhCN, st))
	assert.Eq(t, "会话 s1 → session:s2：看这个", mailHeldSummary(i18n.ZhCN, jobstore.Mail{
		FromKind: jobstore.MailKindSession, FromID: "s1", ToAddress: "session:s2", Body: " 看这个 ",
	}))
	assert.Eq(t, "job job-1 → job:j2：把这一行", mailHeldSummary(i18n.ZhCN, jobstore.Mail{
		FromKind: jobstore.MailKindJob, FromID: "job-1", ToAddress: "job:j2", Body: " 把这一行\n压成一行 ",
	}))
}

func TestMailNoticeCardAndHeldExclusion(t *testing.T) {
	svc, st := newTestService(t)
	sys := jobstore.MailInput{
		FromKind: jobstore.MailKindGofer, ToKind: jobstore.MailKindCaller, ToCaller: "c1", ToAddress: "caller:c1",
		Body: "team result", SystemKind: "chain_end",
	}
	m, err := st.InsertMail(sys)
	assert.NoErr(t, err)
	_, ok, err := st.DeliverNotice(m.ID)
	assert.NoErr(t, err)
	assert.True(t, ok)
	// a system letter parked by an older build does not count as held mail either
	old := heldMail(t, st, sys)
	assert.Eq(t, jobstore.MailHeld, old.State)

	cards, err := svc.Decisions(false)
	assert.NoErr(t, err)
	_, held := find(cards, MailHeldCardKey)
	assert.False(t, held)
	card, ok := find(cards, MailNoticeCardKey)
	assert.True(t, ok)
	assert.Eq(t, KindMailNotice, card.Kind)
	assert.Eq(t, "系统通知 1 封未读", card.Title)
	assert.Eq(t, MailNoticeLink, card.Actions[0].Value)
	alive, err := svc.cardAlive(MailNoticeCardKey)
	assert.NoErr(t, err)
	assert.True(t, alive)

	// reading it clears the card
	_, _, err = st.MarkMailRead(m.ID)
	assert.NoErr(t, err)
	cards, err = svc.Decisions(false)
	assert.NoErr(t, err)
	_, ok = find(cards, MailNoticeCardKey)
	assert.False(t, ok)
	alive, err = svc.cardAlive(MailNoticeCardKey)
	assert.NoErr(t, err)
	assert.False(t, alive)
}
