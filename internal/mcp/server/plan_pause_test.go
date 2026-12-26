package mcpserver

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/inhere/gofer/internal/jobstore"
)

// TestPlanPauseToolWatch: `gofer_plan_pause` with until / reason records the watch period
// (the plan JSON carries paused_reason / paused_until); a bad or past date is refused and
// leaves the plan untouched; a plain pause still works.
func TestPlanPauseToolWatch(t *testing.T) {
	jobs, projects, agents := dispatchCore(t)
	session := connectTo(t, NewLocal(jobs, projects, agents))
	for _, id := range []string{"plan-pw-a", "plan-pw-b"} {
		if err := jobs.Meta().InsertPlan(jobstore.Plan{
			PlanID: id, Title: "watch", Status: jobstore.PlanOpen,
			ProjectKey: "self", CreatedAt: 1, UpdatedAt: 1,
		}); err != nil {
			t.Fatalf("insert plan: %v", err)
		}
	}
	call := func(args map[string]any) *mcp.CallToolResult {
		t.Helper()
		res, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "gofer_plan_pause", Arguments: args})
		if err != nil {
			t.Fatalf("CallTool: %v", err)
		}
		return res
	}

	before := time.Now()
	var pv planView
	structured(t, call(map[string]any{"plan_id": "plan-pw-a", "until": "3d", "reason": "watch prod"}), &pv)
	if !pv.Paused || pv.PausedReason != "watch prod" {
		t.Fatalf("plan view = %+v, want paused with the reason", pv)
	}
	if lo, hi := before.AddDate(0, 0, 3).Unix()-5, time.Now().AddDate(0, 0, 3).Unix()+5; pv.PausedUntil < lo || pv.PausedUntil > hi {
		t.Fatalf("paused_until = %d, want about 3 days out (%d..%d)", pv.PausedUntil, lo, hi)
	}
	if p, _, _ := jobs.Meta().GetPlan("plan-pw-a"); !p.Paused || p.PausedReason != "watch prod" || p.PausedUntil != pv.PausedUntil {
		t.Fatalf("stored plan = %+v, want it to match the response", p)
	}

	for _, bad := range []string{"someday", "0d", "2001-01-01"} {
		res := call(map[string]any{"plan_id": "plan-pw-b", "until": bad})
		if !res.IsError {
			t.Fatalf("until %q was accepted", bad)
		}
		if p, _, _ := jobs.Meta().GetPlan("plan-pw-b"); p.Paused {
			t.Fatalf("until %q left the plan paused", bad)
		}
	}
	if res := call(map[string]any{"plan_id": "plan-pw-b", "until": "someday"}); !strings.Contains(textOf(res), "until") {
		t.Fatalf("error text = %q, want it to name until", textOf(res))
	}

	var plain planView
	structured(t, call(map[string]any{"plan_id": "plan-pw-b"}), &plain)
	if !plain.Paused || plain.PausedReason != "" || plain.PausedUntil != 0 {
		t.Fatalf("plain pause = %+v, want paused with no watch note", plain)
	}
}

func textOf(res *mcp.CallToolResult) string {
	var sb strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			sb.WriteString(tc.Text)
		}
	}
	return sb.String()
}
