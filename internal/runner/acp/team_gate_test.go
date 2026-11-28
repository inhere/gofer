package acp

import (
	"testing"

	"github.com/inhere/gofer/internal/acp"
	"github.com/inhere/gofer/internal/config"
)

// The two team-scoped gofer tools are the whole of what a seated session needs to run its team,
// so under mode=ask they run without a human (the server scopes them to the caller's team).
func TestGoferTeamToolsAreAutoAllowedUnderAsk(t *testing.T) {
	for _, title := range []string{"gofer_team_send", "mcp__gofer__gofer_team_eval"} {
		t.Run(title, func(t *testing.T) {
			sink := &recordingSink{}
			h, _ := gateHandler(t, config.ApprovalAsk, sink)
			out := h.RequestPermission(permissionRequest(title, acp.ToolKindOther))
			if out.Outcome != acp.OutcomeSelected || out.OptionID != "allow" {
				t.Fatalf("outcome = %+v, want selected allow", out)
			}
			if len(sink.asked) != 0 {
				t.Fatalf("a human was asked %d time(s) for a team-scoped gofer tool", len(sink.asked))
			}
			if got := h.autoAllowToolReason(permissionRequest(title, acp.ToolKindOther).ToolCall); got != autoReasonGoferTeamTool {
				t.Fatalf("auto-allow reason = %q, want %q", got, autoReasonGoferTeamTool)
			}
		})
	}
}

// Nothing else widens: shell stays asked, strict asks for the team tools too, a look-alike from
// another MCP server and a team tool reported as a mutating kind stay gated, and so does a
// session that was never given gofer's own MCP.
func TestGoferTeamToolsDoNotWidenTheGate(t *testing.T) {
	cases := []struct {
		name  string
		mode  string
		title string
		kind  string
		bare  bool // the session has no gofer MCP advertised
	}{
		{"shell exec", config.ApprovalAsk, "shell_exec", acp.ToolKindExecute, false},
		{"gofer CLI through shell", config.ApprovalAsk, "gofer session mail send seat:x hi", acp.ToolKindExecute, false},
		{"strict asks for team_send", config.ApprovalStrict, "gofer_team_send", acp.ToolKindOther, false},
		{"strict asks for team_eval", config.ApprovalStrict, "gofer_team_eval", acp.ToolKindOther, false},
		{"other server's look-alike", config.ApprovalAsk, "mcp__other__gofer_team_send", acp.ToolKindOther, false},
		{"team tool reported as execute", config.ApprovalAsk, "gofer_team_send", acp.ToolKindExecute, false},
		{"no gofer MCP advertised", config.ApprovalAsk, "gofer_team_send", acp.ToolKindOther, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sink := &recordingSink{}
			h, _ := gateHandler(t, tc.mode, sink)
			if tc.bare {
				h.goferMCPServers = nil
			}
			h.RequestPermission(permissionRequest(tc.title, tc.kind))
			if len(sink.asked) != 1 {
				t.Fatalf("asked a human %d time(s), want exactly 1", len(sink.asked))
			}
		})
	}
}
