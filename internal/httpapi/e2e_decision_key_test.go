package httpapi

import (
	"net/http/httptest"
	"testing"

	"github.com/inhere/gofer/internal/client"
)

// TestE2EDecisionAskKeyFolds: a repeat of the same key over HTTP returns the first
// card with repeat_count counted; a different key is its own card (HR-07).
func TestE2EDecisionAskKeyFolds(t *testing.T) {
	t.Parallel()
	s := newTestServer(t, testToken, false)
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	c := client.New(ts.URL, testToken)
	if _, err := c.CreatePlan("plan-e2e-key", "e2e", "", "", ""); err != nil {
		t.Fatalf("CreatePlan: %v", err)
	}
	a1, err := c.AskDecisionKeyed("plan-e2e-key", "t", "q", nil, 0, "key-a", "job-x")
	if err != nil || a1.RepeatCount != 1 || a1.AskKey != "key-a" {
		t.Fatalf("first = %+v, %v", a1, err)
	}
	a2, err := c.AskDecisionKeyed("plan-e2e-key", "t", "q", nil, 0, "key-a", "job-x")
	if err != nil || a2.ID != a1.ID || a2.RepeatCount != 2 {
		t.Fatalf("repeat = %+v, %v", a2, err)
	}
	b1, err := c.AskDecisionKeyed("plan-e2e-key", "t", "q", nil, 0, "key-b", "job-x")
	if err != nil || b1.ID == a1.ID || b1.RepeatCount != 1 {
		t.Fatalf("other key = %+v, %v", b1, err)
	}
	if list, err := c.ListDecisions("OPEN", "plan-e2e-key"); err != nil || len(list) != 2 {
		t.Fatalf("open list = %d, %v; want 2 cards", len(list), err)
	}
}
