package mcpserver

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/inhere/gofer/internal/job"
)

// gofer_plan_pause is the MCP twin of `gofer plan pause` (PLAN-03): it holds a plan's
// automatic chain advance and, with until / reason, records the watch period — why the
// plan is held and when to look at it again. The rules are the CLI's: no separate logic
// here, the deadline goes through job.ParseWatchUntil and the write through the
// backend's POST /v1/plans/{id}/pause. A client of the central server keeps the
// server's own requirement (a deadline must still be in the future).

type planPauseToolInput struct {
	PlanID string `json:"plan_id"`
	// Until is when to look at the plan again: YYYY-MM-DD (that day at 09:00, local
	// time) or Nd (N days from now). Empty = no deadline.
	Until string `json:"until,omitempty"`
	// Reason is why the plan is held. Empty keeps the reason a paused plan carries.
	Reason string `json:"reason,omitempty"`
}

// registerPlanPauseTool adds the tool; its description is catalogued because it names
// the watch state in the deployment's words.
func registerPlanPauseTool(s *mcp.Server, b Backend) {
	addGoferTool(s, &mcp.Tool{
		Name:        "gofer_plan_pause",
		Description: text(b, "mcp.desc.plan_pause"),
	}, planPauseHandler(b))
}

// planPauseHandler validates the deadline (a bad one is refused before any write) and
// forwards the pause to the backend.
func planPauseHandler(b Backend) mcp.ToolHandlerFor[planPauseToolInput, planView] {
	return func(_ context.Context, _ *mcp.CallToolRequest, in planPauseToolInput) (*mcp.CallToolResult, planView, error) {
		planID := strings.TrimSpace(in.PlanID)
		if planID == "" {
			return nil, planView{}, fmt.Errorf("plan_id is required")
		}
		until, err := job.ParseWatchUntil("until", in.Until, time.Now(), time.Local)
		if err != nil {
			return nil, planView{}, err
		}
		pv, err := b.PausePlan(planID, strings.TrimSpace(in.Reason), until)
		if err != nil {
			return nil, planView{}, err
		}
		return nil, pv, nil
	}
}
