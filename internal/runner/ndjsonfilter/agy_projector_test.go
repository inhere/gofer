package ndjsonfilter

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/runner"
)

func TestAgyProjectorStreamAndBudget(t *testing.T) {
	var stdout, events bytes.Buffer
	var liveSessions []string
	meter := runner.NewBudgetMeter(&config.Budget{MaxTokens: 100000}, nil)

	f := New(&stdout, &events, Options{
		Projector: ProjectorAgy,
		Meter:     meter,
		OnSession: func(id string) { liveSessions = append(liveSessions, id) },
	})

	lines := []string{
		`{"event":"init","conversation_id":"9abde357-789b-4f7e-9034-102ef6c77468","init":{"cwd":"/proj","tools":["read_file","run_command"],"permission_mode":"bypass"}}`,
		`{"event":"step_update","step_update":{"conversation_id":"9abde357-789b-4f7e-9034-102ef6c77468","step_index":0,"state":"DONE","step_type":"user_input"}}`,
		`{"event":"step_update","step_update":{"conversation_id":"9abde357-789b-4f7e-9034-102ef6c77468","step_index":1,"state":"ACTIVE","step_type":"agent_response","text_delta":"Hel"}}`,
		`{"event":"step_update","step_update":{"conversation_id":"9abde357-789b-4f7e-9034-102ef6c77468","step_index":1,"state":"ACTIVE","step_type":"agent_response","text_delta":"lo"}}`,
		`{"event":"step_update","step_update":{"conversation_id":"9abde357-789b-4f7e-9034-102ef6c77468","step_index":1,"state":"DONE","step_type":"agent_response","text_delta":"\n","duration_seconds":2.1,"usage":{"input_tokens":1000,"output_tokens":50,"cache_read_tokens":200,"total_tokens":1250}}}`,
		`{"event":"future_custom","foo":"bar"}`,
		`{"event":"result","result":{"conversation_id":"9abde357-789b-4f7e-9034-102ef6c77468","status":"SUCCESS","response":"Final OK\n","duration_seconds":2.5,"num_turns":1,"usage":{"input_tokens":18345,"output_tokens":159,"thinking_tokens":157,"cache_read_tokens":500,"total_tokens":19004}}}`,
	}
	for _, ln := range lines {
		if _, err := f.Write([]byte(ln + "\n")); err != nil {
			t.Fatalf("Write: %v", err)
		}
	}
	if err := f.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	if got := stdout.String(); got != "Final OK\n" {
		t.Fatalf("stdout = %q, want %q", got, "Final OK\n")
	}
	if f.SessionID() != "9abde357-789b-4f7e-9034-102ef6c77468" {
		t.Fatalf("SessionID = %q", f.SessionID())
	}
	if len(liveSessions) != 1 || liveSessions[0] != "9abde357-789b-4f7e-9034-102ef6c77468" {
		t.Fatalf("OnSession = %v, want immediate callback on init", liveSessions)
	}
	u := f.Usage()
	if u == nil || u.Source != "ndjson:agy" || u.InputTokens != 18345 || u.OutputTokens != 159 || u.CacheReadTokens != 500 || u.TotalTokens != 19004 {
		t.Fatalf("Usage = %+v", u)
	}

	// ACTIVE step_update lines (2) are dropped; init + 2 DONE step_updates + future_custom + result (5) are kept.
	kept, dropped := f.Counts()
	if kept != 5 || dropped != 2 {
		t.Fatalf("Counts = (%d, %d), want (5, 2)", kept, dropped)
	}
	evLines := strings.Split(strings.TrimSpace(events.String()), "\n")
	if len(evLines) != 5 {
		t.Fatalf("event lines = %d (%s), want 5", len(evLines), events.String())
	}
	if strings.Contains(events.String(), `"ACTIVE"`) {
		t.Fatalf("ACTIVE per-token delta leaked into event stream: %s", events.String())
	}
	if !strings.Contains(events.String(), `"future_custom"`) {
		t.Fatalf("unknown event was not passed through verbatim: %s", events.String())
	}
	var initEv map[string]any
	if err := json.Unmarshal([]byte(evLines[0]), &initEv); err != nil || initEv["type"] != "init" || initEv["tool_count"] != float64(2) {
		t.Fatalf("init compact event = %s (err=%v)", evLines[0], err)
	}
	if tok, _, turns := meter.Spent(); turns != 1 || tok != 19004 {
		t.Fatalf("meter spent = %d tokens / %d turns, want 19004 / 1", tok, turns)
	}
}

func TestAgyProjectorFallbackOnInterruptedRun(t *testing.T) {
	var stdout, events bytes.Buffer
	f := New(&stdout, &events, Options{Projector: ProjectorAgy})
	for _, ln := range []string{
		`{"event":"init","conversation_id":"11111111-2222-4333-8444-555555555555","init":{"cwd":"/proj"}}`,
		`{"event":"step_update","step_update":{"step_index":1,"state":"ACTIVE","step_type":"agent_response","text_delta":"Partial "}}`,
		`{"event":"step_update","step_update":{"step_index":1,"state":"ACTIVE","step_type":"agent_response","text_delta":"answer"}}`,
	} {
		_, _ = f.Write([]byte(ln + "\n"))
	}
	if err := f.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if got := stdout.String(); got != "Partial answer\n" {
		t.Fatalf("fallback stdout = %q, want %q", got, "Partial answer\n")
	}
	if f.SessionID() != "11111111-2222-4333-8444-555555555555" {
		t.Fatalf("SessionID = %q", f.SessionID())
	}
}
