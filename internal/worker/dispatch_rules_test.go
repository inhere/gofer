package worker

import (
	"context"
	"testing"
	"time"

	"github.com/inhere/gofer/internal/job"
	"github.com/inhere/gofer/internal/wsproto"
)

// TestHandleDispatchProjectsPendingRules (gofer-n6qr): a v35 dispatch carrying the
// hub's library-rule refs + cap reaches this machine's local Submit with
// RulesProjectPending / RulesBase / RulesMaxBytes set, so its own job.Service reads the
// WORKER checkout's .gofer/RULES.md and tracker prime.
func TestHandleDispatchProjectsPendingRules(t *testing.T) {
	jobs := &stubJobs{
		submitID: "local-1", getResult: job.JobResult{Status: job.StatusDone}, getOK: true,
		waitResult: job.JobResult{Status: job.StatusDone}, waitOK: true,
	}
	cl, frames, url := dialLiveClient(t, jobs)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	cl.handleDispatch(ctx, url, wsproto.Dispatch{
		JobID: "d1", ProjectKey: "alpha", Agent: "exec",
		RulesProjectPending: true,
		RulesMaxBytes:       4096,
		Rules: []wsproto.RuleRef{
			{Name: "house-rules", SHA256: "abc", Bytes: 12},
			{Name: "gofer-repo", SHA256: "def", Bytes: 7},
		},
	})
	waitForResult(t, frames, "d1")
	jobs.mu.Lock()
	pending, base, max := jobs.gotRulesPending, jobs.gotRulesBase, jobs.gotRulesMaxBytes
	jobs.mu.Unlock()
	if !pending {
		t.Fatal("local Submit RulesProjectPending = false, want the dispatch's pending marker")
	}
	if max != 4096 {
		t.Fatalf("local Submit RulesMaxBytes = %d, want 4096", max)
	}
	if len(base) != 2 || base[0].Name != "house-rules" || base[0].SHA256 != "abc" || base[0].Bytes != 12 ||
		base[1].Name != "gofer-repo" || base[1].Bytes != 7 {
		t.Fatalf("local Submit RulesBase = %+v, want the wire library refs", base)
	}
}

// TestDispatchWithoutPendingRulesLeavesLocalSubmitUntouched: an old hub / plain dispatch
// carries none of the v35 fields, so the worker's local Submit behaves exactly as before
// (RulesResolved still true, no pending branch).
func TestDispatchWithoutPendingRulesLeavesLocalSubmitUntouched(t *testing.T) {
	jobs := &stubJobs{
		submitID: "local-1", getResult: job.JobResult{Status: job.StatusDone}, getOK: true,
		waitResult: job.JobResult{Status: job.StatusDone}, waitOK: true,
	}
	cl, frames, url := dialLiveClient(t, jobs)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	cl.handleDispatch(ctx, url, wsproto.Dispatch{JobID: "d1", ProjectKey: "alpha", Agent: "exec"})
	waitForResult(t, frames, "d1")
	jobs.mu.Lock()
	pending, base, max := jobs.gotRulesPending, jobs.gotRulesBase, jobs.gotRulesMaxBytes
	jobs.mu.Unlock()
	if pending || len(base) != 0 || max != 0 {
		t.Fatalf("plain dispatch projected pending=%v base=%v max=%d, want all zero", pending, base, max)
	}
}

// TestOutcomeFrameCarriesInjectedRules (gofer-n6qr): the worker reports the full rule
// list it actually injected on the Outcome frame, and rules alone justify sending it.
func TestOutcomeFrameCarriesInjectedRules(t *testing.T) {
	final := job.JobResult{Rules: []job.RuleRef{
		{Name: "house-rules", SHA256: "abc"},
		{Name: "project:alpha", SHA256: "def"},
		{Name: "tracker-prime", SHA256: "ghi"},
	}}
	o, send := outcomeFrame("hub-1", final)
	if !send {
		t.Fatal("a rules-only result must still send an outcome frame")
	}
	if len(o.Rules) != 3 || o.Rules[0].Name != "house-rules" || o.Rules[1].Name != "project:alpha" || o.Rules[2].Name != "tracker-prime" {
		t.Fatalf("outcome rules = %+v, want the injected list", o.Rules)
	}
	if _, send := outcomeFrame("hub-2", job.JobResult{}); send {
		t.Fatal("an empty result must not produce a frame")
	}
}
