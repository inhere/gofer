package inbox

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/today"
)

// TestThreadLimitedCards: a thread stopped by its daily cap with events left pending is a
// card (scoped by project, keyed per thread); once the cap lets a batch through the card is
// gone, and a source that cannot list threads yields none.
func TestThreadLimitedCards(t *testing.T) {
	s, err := jobstore.Open(filepath.Join(t.TempDir(), "gofer.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	mk := func(key, project string) jobstore.Thread {
		th, _, err := s.GetOrCreateThread(jobstore.Thread{Source: "im", ExternalKey: key, ProjectKey: project})
		if err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 2; i++ {
			if _, _, err := s.AppendThreadEvent(th.ID, jobstore.ThreadEvent{Summary: "x"}); err != nil {
				t.Fatal(err)
			}
		}
		return th
	}
	mine, other := mk("a", "self"), mk("b", "other")
	for _, th := range []jobstore.Thread{mine, other} {
		// cap of 0 days used up: claim once with max 1, finish, then the next claim is capped
		b, evs, _, err := s.ClaimThreadBatch(th.ID, 10, "d1", 1)
		if err != nil || len(evs) == 0 {
			t.Fatalf("first claim: %v %d", err, len(evs))
		}
		s.CompleteThreadBatch(th.ID, b, 11)
		s.AppendThreadEvent(th.ID, jobstore.ThreadEvent{Summary: "more"})
		if _, _, limited, _ := s.ClaimThreadBatch(th.ID, 12, "d1", 1); !limited {
			t.Fatal("want limited")
		}
	}
	cards, err := ThreadLimitedCards(s, i18n.ZhCN, func(p string) bool { return p == "self" })
	if err != nil {
		t.Fatal(err)
	}
	if len(cards) != 1 {
		t.Fatalf("cards=%+v, want the in-scope thread only", cards)
	}
	c := cards[0]
	if c.Kind != today.KindThreadLimited || c.Key != "thread.limited:"+mine.ID || c.Refs.ThreadID != mine.ID || !strings.Contains(c.Title, "im a") {
		t.Fatalf("card=%+v", c)
	}
	key, sig, ok := signalsOf(c)
	if !ok || key != "thread:"+mine.ID || !sig.Attention {
		t.Fatalf("signals: %q %+v %v", key, sig, ok)
	}
	// the next day lets the pending event through: the card goes away on its own
	if _, evs, limited, _ := s.ClaimThreadBatch(mine.ID, 100000, "d2", 1); limited || len(evs) == 0 {
		t.Fatal("next day must dispatch")
	}
	if cards, _ := ThreadLimitedCards(s, i18n.ZhCN, nil); len(cards) != 1 || cards[0].Refs.ThreadID != other.ID {
		t.Fatalf("after release cards=%+v", cards)
	}
	if cards, err := ThreadLimitedCards(struct{}{}, i18n.ZhCN, nil); err != nil || len(cards) != 0 {
		t.Fatalf("unsupported source: %v %v", cards, err)
	}
}
