package inbox

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/today"
)

// TestThreadDroppedCards: a thread whose batch was given up is a card carrying the count and
// the reason (scoped by project); the next successful claim removes it.
func TestThreadDroppedCards(t *testing.T) {
	s, err := jobstore.Open(filepath.Join(t.TempDir(), "gofer.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	th, _, err := s.GetOrCreateThread(jobstore.Thread{Source: "im", ExternalKey: "a", ProjectKey: "self"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.AppendThreadEvent(th.ID, jobstore.ThreadEvent{Summary: "x"}); err != nil {
		t.Fatal(err)
	}
	batch, _, _, err := s.ClaimThreadBatch(th.ID, 10, "d", 0)
	if err != nil || batch == 0 {
		t.Fatalf("claim: %d %v", batch, err)
	}
	if n, err := s.DropThreadBatch(th.ID, batch, 20, "trigger gone"); err != nil || n != 1 {
		t.Fatalf("drop: %d %v", n, err)
	}
	cards, err := ThreadDroppedCards(s, i18n.ZhCN, func(p string) bool { return p == "self" })
	if err != nil || len(cards) != 1 {
		t.Fatalf("cards=%+v err=%v", cards, err)
	}
	c := cards[0]
	if c.Kind != today.KindThreadDropped || c.Key != "thread.dropped:"+th.ID || !strings.Contains(c.Title, "im a") || !strings.Contains(c.Summary, "trigger gone") {
		t.Fatalf("card=%+v", c)
	}
	if cards, _ := ThreadDroppedCards(s, i18n.ZhCN, func(string) bool { return false }); len(cards) != 0 {
		t.Fatalf("out-of-scope card shown: %+v", cards)
	}
	if _, _, err := s.AppendThreadEvent(th.ID, jobstore.ThreadEvent{Summary: "y"}); err != nil {
		t.Fatal(err)
	}
	if b, _, _, err := s.ClaimThreadBatch(th.ID, 30, "d", 0); err != nil || b == 0 {
		t.Fatalf("claim: %d %v", b, err)
	}
	if cards, _ := ThreadDroppedCards(s, i18n.ZhCN, nil); len(cards) != 0 {
		t.Fatalf("card kept after a dispatch: %+v", cards)
	}
	if cards, err := ThreadDroppedCards(struct{}{}, i18n.ZhCN, nil); err != nil || len(cards) != 0 {
		t.Fatalf("cards=%+v err=%v", cards, err)
	}
}
