package jobstore

import (
	"strings"
	"testing"

	"github.com/gookit/goutil/x/assert"
)

func TestNormalizeAskKey(t *testing.T) {
	assert.Eq(t, "a b", NormalizeAskKey("  a \n b  "))
	assert.Eq(t, "", NormalizeAskKey("  \n "))
	assert.Eq(t, MaxAskKeyLen, len([]rune(NormalizeAskKey(strings.Repeat("长", 300)))))
}

func TestAskDecisionOrRepeatWindowAndScope(t *testing.T) {
	s := openTest(t)
	ask := func(key, scope string) (PlanDecision, bool) {
		d := PlanDecision{Title: "t", Question: "q", AskKey: key, AskScope: scope}
		rep, err := s.AskDecisionOrRepeat(&d)
		assert.NoErr(t, err)
		return d, rep
	}
	a, rep := ask("k", "todo:1")
	assert.False(t, rep)
	assert.Eq(t, 1, a.RepeatCount)
	// another scope with the same key is another question
	b, rep := ask("k", "todo:2")
	assert.False(t, rep)
	assert.NotEq(t, a.ID, b.ID)

	ok, err := s.AnswerDecision(a.ID, "x", "u")
	assert.NoErr(t, err)
	assert.True(t, ok)
	again, rep := ask("k", "todo:1")
	assert.True(t, rep)
	assert.Eq(t, a.ID, again.ID)

	// answered long ago: a fresh card
	_, err = s.db.Exec(`UPDATE plan_decisions SET answered_at = answered_at - ? WHERE id = ?`, DecisionRepeatAnsweredWindowSec+5, a.ID)
	assert.NoErr(t, err)
	fresh, rep := ask("k", "todo:1")
	assert.False(t, rep)
	assert.NotEq(t, a.ID, fresh.ID)
	assert.Eq(t, 1, fresh.RepeatCount)
}
