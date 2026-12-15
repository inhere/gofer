package worker

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/inhere/gofer/internal/runner"
	"github.com/inhere/gofer/internal/testutil/wait"
	"github.com/inhere/gofer/internal/wsproto"
)

// TestDispatchRulesProjectProtocolGate (gofer-n6qr): the hub asks a v35 worker to read
// its own project rules / tracker prime (dispatch fields carried), while a worker below
// the floor is NOT refused — it gets none of the fields, runs with the hub-rendered
// library rules alone, and the omission is recorded as job.rules_skipped
// {reason:"worker_protocol"}.
func TestDispatchRulesProjectProtocolGate(t *testing.T) {
	for _, tc := range []struct {
		name    string
		proto   int
		carried bool
		skipped int
	}{
		{"old worker", wsproto.RulesProjectMinProtocolVersion - 1, false, 1},
		{"current worker", wsproto.RulesProjectMinProtocolVersion, true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := &fakeHub{instanceID: "inst-1", workerProto: tc.proto}
			r := newRunnerWithHub(h)
			type jobEvent struct {
				typ    string
				detail map[string]any
			}
			var (
				mu     sync.Mutex
				events []jobEvent
			)
			done := make(chan runner.Result, 1)
			go func() {
				done <- r.Run(context.Background(), runner.Request{
					JobID: "j1",
					Forward: &runner.Forward{
						WorkerID:            "w1",
						Prompt:              "PROMPT-WITH-LIBRARY-RULES",
						RulesProjectPending: true,
						RulesMaxBytes:       8192,
						Rules:               []wsproto.RuleRef{{Name: "house-rules", SHA256: "sha", Bytes: 5}},
					},
					OnJobEvent: func(eventType string, detail map[string]any) {
						mu.Lock()
						defer mu.Unlock()
						events = append(events, jobEvent{eventType, detail})
					},
				})
			}()
			wait.For(t, 5*time.Second, "the job registers its sink", func() (bool, any) { return h.getSink() != nil, nil })
			h.getSink().Finish(wsproto.Result{JobID: "j1", Status: "done", ExitCode: 0})
			select {
			case <-done:
			case <-time.After(wait.Timeout(t, 5*time.Second)):
				t.Fatal("Run did not return after Finish")
			}

			d := h.dispatchedFrame()
			if d.RulesProjectPending != tc.carried {
				t.Fatalf("Dispatch.RulesProjectPending = %v, want %v", d.RulesProjectPending, tc.carried)
			}
			if !tc.carried {
				if d.RulesMaxBytes != 0 || len(d.Rules) != 0 {
					t.Fatalf("old worker frame carries v35 rule fields: max=%d rules=%+v", d.RulesMaxBytes, d.Rules)
				}
			} else {
				if d.RulesMaxBytes != 8192 || len(d.Rules) != 1 || d.Rules[0].Name != "house-rules" || d.Rules[0].Bytes != 5 {
					t.Fatalf("v35 frame rule fields = max:%d rules:%+v", d.RulesMaxBytes, d.Rules)
				}
			}

			mu.Lock()
			defer mu.Unlock()
			skips := 0
			for _, ev := range events {
				if ev.typ != runner.EventRulesSkipped {
					continue
				}
				skips++
				if ev.detail["reason"] != "worker_protocol" {
					t.Fatalf("skip event detail = %+v, want reason worker_protocol", ev.detail)
				}
			}
			if skips != tc.skipped {
				t.Fatalf("rules_skipped events = %d, want %d (events=%+v)", skips, tc.skipped, events)
			}
		})
	}
}

// TestOutcomeFromCarriesRules: the worker-reported injected rule list passes through
// OutcomeFrom onto the runner outcome the host applies to the job row.
func TestOutcomeFromCarriesRules(t *testing.T) {
	got := OutcomeFrom(&wsproto.Outcome{
		JobID: "j1",
		Rules: []wsproto.RuleRef{{Name: "house-rules", SHA256: "a"}, {Name: "project:p", SHA256: "b"}},
	}, "w1")
	if got == nil || len(got.Rules) != 2 || got.Rules[1].Name != "project:p" || got.Rules[1].SHA256 != "b" {
		t.Fatalf("OutcomeFrom rules = %+v, want both refs", got)
	}
}
