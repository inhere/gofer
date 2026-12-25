package httpapi

import (
	"net/http"
	"testing"
	"time"

	"github.com/inhere/gofer/internal/jobstore"
)

// TestSessionFocusListsOwnWork is the compact / resume re-injection source: one call
// answers what this session supervises.
func TestSessionFocusListsOwnWork(t *testing.T) {
	t.Parallel()
	s := topicServer(t)
	seedTopicSession(t, s, jobstore.AgentSession{SessionID: "sess-a", CallerID: "alice"})

	meta := s.jobs.Meta()
	if err := meta.InsertPlan(jobstore.Plan{PlanID: "p-1", Title: "会话收尾", Status: jobstore.PlanOpen, SupervisorSessionID: "sess-a"}); err != nil {
		t.Fatal(err)
	}
	for _, todo := range []jobstore.PlanTodo{
		{TodoID: "t-1", PlanID: "p-1", Title: "写测试", Done: true},
		{TodoID: "t-2", PlanID: "p-1", Title: "写文档"},
	} {
		if err := meta.InsertTodo(todo); err != nil {
			t.Fatal(err)
		}
	}
	// A plan supervised by another session must not show up.
	if err := meta.InsertPlan(jobstore.Plan{PlanID: "p-other", Title: "别人的 plan", Status: jobstore.PlanOpen, SupervisorSessionID: "sess-other"}); err != nil {
		t.Fatal(err)
	}
	letter, err := meta.InsertMail(jobstore.MailInput{
		FromKind: jobstore.MailKindCaller, FromCaller: "bob", ToKind: jobstore.MailKindSession, ToID: "sess-a", Body: "先看这个\n第二行",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := meta.ClaimSessionMail("sess-a", jobstore.TakeMailOpts{}); err != nil {
		t.Fatal(err)
	}
	if _, err := meta.ConfirmSessionMail("sess-a", []int64{letter.ID}); err != nil {
		t.Fatal(err)
	}

	resp := do(t, s, http.MethodGet, "/v1/sessions/sess-a/focus", "tok-alice", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	var view sessionFocusView
	decode(t, resp, &view)
	if view.Caller != "alice" || view.StartedAt == 0 || view.Agent != "claude" {
		t.Fatalf("session fields missing: %+v", view)
	}
	if len(view.Plans) != 1 || view.Plans[0].PlanID != "p-1" {
		t.Fatalf("plans = %+v, want only p-1", view.Plans)
	}
	if view.Plans[0].Total != 2 || view.Plans[0].Progress != 1 || view.Plans[0].Next != "写文档" {
		t.Fatalf("plan progress = %+v", view.Plans[0])
	}
	if len(view.Mail) != 1 || view.Mail[0].ID != letter.ID || view.Mail[0].Subject != "先看这个" {
		t.Fatalf("mail = %+v", view.Mail)
	}
	if view.Mail[0].From == "" {
		t.Fatalf("mail sender display missing: %+v", view.Mail[0])
	}
}

// A session that is not the caller's needs session.read.others, like every other
// session read.
func TestSessionFocusOtherSessionDenied(t *testing.T) {
	t.Parallel()
	s := topicServer(t)
	seedTopicSession(t, s, jobstore.AgentSession{SessionID: "sess-a", CallerID: "alice"})

	resp := do(t, s, http.MethodGet, "/v1/sessions/sess-a/focus", "tok-bob", nil)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("status = %d, want 403 for another caller's session", resp.StatusCode)
	}
}

// TestSessionFocusPlanWatch: a plan in its watch period reports the watch period and no
// next item (the opening focus's口径), an expired one is marked due, and a plain plan
// keeps listing the item to pick up.
func TestSessionFocusPlanWatch(t *testing.T) {
	t.Parallel()
	s := topicServer(t)
	seedTopicSession(t, s, jobstore.AgentSession{SessionID: "sess-a", CallerID: "alice"})
	meta := s.jobs.Meta()
	day := 24 * time.Hour
	for _, plan := range []jobstore.Plan{
		{PlanID: "p-watching", Title: "观察中", Status: jobstore.PlanOpen, SupervisorSessionID: "sess-a"},
		{PlanID: "p-due", Title: "到期", Status: jobstore.PlanOpen, SupervisorSessionID: "sess-a"},
		{PlanID: "p-plain", Title: "普通", Status: jobstore.PlanOpen, SupervisorSessionID: "sess-a"},
	} {
		if err := meta.InsertPlan(plan); err != nil {
			t.Fatal(err)
		}
		if err := meta.InsertTodo(jobstore.PlanTodo{TodoID: "t-" + plan.PlanID, PlanID: plan.PlanID, Title: "写测试 " + plan.PlanID}); err != nil {
			t.Fatal(err)
		}
	}
	until := time.Now().Add(3 * day).Unix()
	if err := meta.SetPlanWatch("p-watching", "看线上", until); err != nil {
		t.Fatal(err)
	}
	if err := meta.SetPlanWatch("p-due", "看线上", time.Now().Add(-day).Unix()); err != nil {
		t.Fatal(err)
	}

	resp := do(t, s, http.MethodGet, "/v1/sessions/sess-a/focus", "tok-alice", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	var view sessionFocusView
	decode(t, resp, &view)
	byID := make(map[string]sessionFocusPlan, len(view.Plans))
	for _, p := range view.Plans {
		byID[p.PlanID] = p
	}

	watched := byID["p-watching"]
	if watched.Watch == nil || watched.Watch.Reason != "看线上" || watched.Watch.Until != until || watched.Watch.Due {
		t.Fatalf("watching plan = %+v, want the watch note and no deadline passed", watched)
	}
	if watched.Next != "" {
		t.Fatalf("watching plan lists a next item (%q): a watch must not hand out work", watched.Next)
	}

	due := byID["p-due"]
	if due.Watch == nil || !due.Watch.Due || due.Next != "" {
		t.Fatalf("due plan = %+v, want watch due and no next item", due)
	}

	plain := byID["p-plain"]
	if plain.Watch != nil || plain.Next != "写测试 p-plain" {
		t.Fatalf("plain plan = %+v, want the next item and no watch", plain)
	}
}
