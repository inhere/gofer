package httpapi

import (
	"encoding/json"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/inhere/gofer/internal/delivery"
	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/today"
)

// TestSeatScheduleViewCarriesDeliveryState: a seat schedule's last delivery is projected in
// the shared vocabulary. A run that found nobody is queued, one that went out is sent — the
// difference the design (§R2) is about (HR-03: queued must not read as delivered).
func TestSeatScheduleViewCarriesDeliveryState(t *testing.T) {
	t.Parallel()
	s := newCeilingServer(t)
	grantAll(s)
	x := seatJSON(t, s, ceilTokPlain, "", "POST", "/v1/seats", map[string]any{"project_key": "p1", "name": "desk"}, 200)
	_, resp := seatReq(t, s, ceilTokPlain, "", "POST", "/v1/schedules", seatScheduleBody("seat:"+x.ID, "p1"))
	var v scheduleView
	if err := json.Unmarshal([]byte(resp), &v); err != nil {
		t.Fatal(err)
	}
	// Never delivered: no state at all (not even queued).
	if v.DeliveryState != "" {
		t.Fatalf("fresh seat schedule delivery_state = %q, want empty", v.DeliveryState)
	}
	// Nobody could take the text: it waits in the seat queue.
	if err := s.jobs.Meta().SetScheduleResult(v.ID, jobstore.ScheduleResultOffline); err != nil {
		t.Fatal(err)
	}
	if got := getSchedule(t, s, v.ID).DeliveryState; got != delivery.Queued {
		t.Fatalf("offline delivery_state = %q, want %q", got, delivery.Queued)
	}
	// Handed to the sitting session: sent, never 「已送达对方」 (there is no proof it started).
	if err := s.jobs.Meta().SetScheduleResult(v.ID, jobstore.ScheduleResultDelivered); err != nil {
		t.Fatal(err)
	}
	if got := getSchedule(t, s, v.ID).DeliveryState; got != delivery.Sent {
		t.Fatalf("delivered delivery_state = %q, want %q", got, delivery.Sent)
	}
	if err := s.jobs.Meta().SetScheduleResult(v.ID, jobstore.ScheduleResultFailed+":no session"); err != nil {
		t.Fatal(err)
	}
	if got := getSchedule(t, s, v.ID).DeliveryState; got != delivery.Failed {
		t.Fatalf("failed delivery_state = %q, want %q", got, delivery.Failed)
	}
	// The original field is untouched alongside.
	if got := getSchedule(t, s, v.ID).LastResult; got != jobstore.ScheduleResultFailed+":no session" {
		t.Fatalf("last_result = %q, the legacy field must keep its own word", got)
	}
}

func getSchedule(t *testing.T, s *Server, id string) scheduleView {
	t.Helper()
	status, resp := seatReq(t, s, ceilTokPlain, "", "GET", "/v1/schedules/"+id, nil)
	if status != http.StatusOK {
		t.Fatalf("get schedule = %d %s", status, resp)
	}
	var v scheduleView
	if err := json.Unmarshal([]byte(resp), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

// TestTeamRouteAndTimelineCarryDeliveryState: the routing ledger and the timeline speak the
// shared vocabulary too, while `outcome` / `state` keep their own words.
func TestTeamRouteAndTimelineCarryDeliveryState(t *testing.T) {
	t.Parallel()
	s := newCeilingServer(t)
	grantAll(s)
	for _, n := range []string{"lead", "a"} {
		seatJSON(t, s, ceilTokPlain, "", "POST", "/v1/seats", map[string]any{"project_key": "p1", "name": n}, 200)
	}
	tm := teamJSON(t, s, ceilTokPlain, "POST", "/v1/teams", map[string]any{"project_key": "p1", "name": "core", "leader": "lead", "members": []string{"a"}}, 200)
	st := s.jobs.Meta()
	m, err := st.InsertMail(jobstore.MailInput{FromKind: jobstore.MailKindCaller, FromCaller: "u", ToAddress: "seat:lead", Body: "hello team", TeamID: tm.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AppendTeamRoute(jobstore.TeamRoute{TeamID: tm.ID, MailID: m.ID, Rule: "human_default", Outcome: jobstore.TeamOutcomeQueued, ToSeatIDs: []string{tm.LeaderSeatID}}); err != nil {
		t.Fatal(err)
	}
	routes := getRoutes(t, s, tm.ID)
	if len(routes) != 1 || routes[0].Outcome != jobstore.TeamOutcomeQueued || routes[0].DeliveryState != delivery.Queued {
		t.Fatalf("routes = %+v", routes)
	}
	// A delivery path confirmed the letter: the ledger row settles delivered (mail.go:578),
	// which is still only sent — arriving proves nothing about the agent acting on it.
	if _, ok, err := st.ClaimMail(m.ID, "deliverer", time.Minute); err != nil || !ok {
		t.Fatalf("claim = %v %v", ok, err)
	}
	if _, ok, err := st.ConfirmMail(m.ID); err != nil || !ok {
		t.Fatalf("confirm = %v %v", ok, err)
	}
	routes = getRoutes(t, s, tm.ID)
	if len(routes) != 1 || routes[0].DeliveryState != delivery.Sent {
		t.Fatalf("after confirm: routes = %+v", routes)
	}
	// The timeline's letter entry carries the letter's own state and its mapped delivery.
	items := getTimeline(t, s, tm.ID)
	var letter *teamTimelineItem
	for i := range items {
		if items[i].Kind == "letter" {
			letter = &items[i]
		}
	}
	if letter == nil || letter.State != jobstore.MailDelivered || letter.DeliveryState != delivery.Sent {
		t.Fatalf("timeline letter = %+v", letter)
	}
	// An answered letter is the one case a recipient-side proof exists.
	if _, ok, err := st.MarkMailAnswered(m.ID); err != nil || !ok {
		t.Fatalf("mark answered = %v %v", ok, err)
	}
	if got := getRoutes(t, s, tm.ID)[0].DeliveryState; got != delivery.Sent {
		t.Fatalf("route after answer = %q (the ledger keeps its own word)", got)
	}
	items = getTimeline(t, s, tm.ID)
	for i := range items {
		if items[i].Kind == "letter" && items[i].DeliveryState != delivery.Consumed {
			t.Fatalf("answered letter delivery_state = %q, want %q", items[i].DeliveryState, delivery.Consumed)
		}
	}
}

func getRoutes(t *testing.T, s *Server, teamID string) []teamRouteView {
	t.Helper()
	status, resp := seatReq(t, s, ceilTokPlain, "", "GET", "/v1/teams/"+teamID+"/routes", nil)
	if status != http.StatusOK {
		t.Fatalf("routes = %d %s", status, resp)
	}
	var body struct {
		Routes []teamRouteView `json:"routes"`
	}
	if err := json.Unmarshal([]byte(resp), &body); err != nil {
		t.Fatal(err)
	}
	return body.Routes
}

func getTimeline(t *testing.T, s *Server, teamID string) []teamTimelineItem {
	t.Helper()
	status, resp := seatReq(t, s, ceilTokPlain, "", "GET", "/v1/teams/"+teamID+"/timeline", nil)
	if status != http.StatusOK {
		t.Fatalf("timeline = %d %s", status, resp)
	}
	var body struct {
		Items []teamTimelineItem `json:"items"`
	}
	if err := json.Unmarshal([]byte(resp), &body); err != nil {
		t.Fatal(err)
	}
	return body.Items
}

// TestOutboxMessageCarriesDeliveryState: the session outbox maps its own statuses onto the
// shared vocabulary and only the answered own turn reaches consumed.
func TestOutboxMessageCarriesDeliveryState(t *testing.T) {
	t.Parallel()
	s := newTestServer(t, testToken, false)
	s.relay.SetMessenger(&y6Messenger{})
	resp := do(t, s, http.MethodPost, "/v1/sessions", testToken, map[string]any{
		"session_id": "msg-delivery", "agent": "claude", "runner": "server", "project_key": "self", "event": "SessionStart",
		"peer_name": "inspect-22", "peer_status": "idle", "peer_messaging": true,
	})
	resp.Body.Close()
	resp = do(t, s, http.MethodPost, "/v1/sessions/msg-delivery/messages", testToken, map[string]any{"message": "go"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("message = %d", resp.StatusCode)
	}
	resp.Body.Close()
	// The read path is the outbox: its message carries both its own status and the shared state.
	resp = do(t, s, http.MethodGet, "/v1/sessions/msg-delivery/outbox", testToken, nil)
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	var body struct {
		Messages []sessionMessageView `json:"messages"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	if len(body.Messages) != 1 || body.Messages[0].Status != jobstore.SessionMessageDelivered ||
		body.Messages[0].DeliveryState != delivery.Sent {
		t.Fatalf("outbox = %+v", body.Messages)
	}
}

// TestInboxItemCarriesDeliveryState: a 「等我」 card about a text that did not reach its
// recipient says so in the shared vocabulary; every other card leaves the field out.
func TestInboxItemCarriesDeliveryState(t *testing.T) {
	t.Parallel()
	s := inboxTestServer(t, nil)
	seedInboxJob(t, s, jobstore.JobRecord{ID: "j-fail", Status: "failed", ExitCode: 1, Error: "boom"})
	body := getInbox(t, s, "tok-alice", "")
	item, ok := body.find("job.terminal:j-fail")
	if !ok {
		t.Fatalf("inbox = %+v", body.Columns)
	}
	if item.DeliveryState != "" {
		t.Fatalf("job.failed delivery_state = %q, want empty", item.DeliveryState)
	}

	// A held letter: provably nobody got it.
	if _, err := s.jobs.Meta().InsertMail(jobstore.MailInput{FromKind: jobstore.MailKindCaller, FromCaller: "alice", ToAddress: "nobody", Body: "hi"}); err != nil {
		t.Fatal(err)
	}
	held, err := s.jobs.Meta().ListMail(jobstore.ListMailOpts{Limit: 10})
	if err != nil || len(held) != 1 {
		t.Fatalf("letters = %v %v", held, err)
	}
	if _, ok, err := s.jobs.Meta().HoldMail(held[0].ID, "no address"); err != nil || !ok {
		t.Fatalf("hold = %v %v", ok, err)
	}
	body = getInbox(t, s, "tok-alice", "")
	item, ok = body.find(today.MailHeldCardKey)
	if !ok {
		t.Fatalf("held letter card missing: %+v", body.Columns)
	}
	if item.DeliveryState != delivery.Failed {
		t.Fatalf("mail_held delivery_state = %q, want %q", item.DeliveryState, delivery.Failed)
	}
}
