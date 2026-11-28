package mcpserver

import (
	"context"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/inhere/gofer/internal/client"
)

// The scoped team tools (the ACP spelling of `gofer session mail send seat:<x>` and
// `gofer team eval`). They exist so a seated session can run its team without a shell call
// that needs a human; the server, not this process, decides whether the calling job may: it
// reads the seat table at the moment of the call (a seat may be bound after the session
// started), so the tools are registered for every resident session and a session outside a
// team gets a 403 with the reason.

type teamSendInput struct {
	// Recipient is "leader", "team" (every member's way to the leader through the team address)
	// or the seat name of a member of the caller's own team.
	Recipient string `json:"recipient"`
	Text      string `json:"text"`
	Urgent    bool   `json:"urgent,omitempty"`
}

type teamEvalInput struct {
	Outcome string `json:"outcome"`
	Reason  string `json:"reason,omitempty"`
}

func registerTeamTools(s *mcp.Server, b Backend) {
	addGoferTool(s, &mcp.Tool{
		Name: "gofer_team_send",
		Description: "Write to your own team. recipient: \"leader\" (a member reports to or asks the leader), \"team\" (a member's letter through the team address, which reaches the leader), or a member's seat name (the leader dispatches to it; a member may also write a peer, which the relay rules may hand to the leader). " +
			"Only works while your session sits in a seat of a team and the recipient belongs to that same team; otherwise it is refused with 403. The letter goes through normal team routing (hop, source tag, relay loop guard). Needs a running gofer server.",
	}, teamSendHandler(b))
	addGoferTool(s, &mcp.Tool{
		Name: "gofer_team_eval",
		Description: "Leader only: record how your current turn went. outcome: dispatched (you handed work out), idle (nothing to do; no team letter may follow in this turn) or failed; reason is a short note. " +
			"Refused with 403 unless your session sits in the leader seat of a team. Needs a running gofer server.",
	}, teamEvalHandler(b))
}

func teamSendHandler(b Backend) mcp.ToolHandlerFor[teamSendInput, client.MailSent] {
	return func(_ context.Context, _ *mcp.CallToolRequest, in teamSendInput) (*mcp.CallToolResult, client.MailSent, error) {
		if strings.TrimSpace(in.Recipient) == "" {
			return nil, client.MailSent{}, fmt.Errorf("recipient is required (leader, team or a member seat name)")
		}
		if strings.TrimSpace(in.Text) == "" {
			return nil, client.MailSent{}, fmt.Errorf("text is required")
		}
		r, err := b.TeamSend(client.TeamSendRequest{Recipient: in.Recipient, Text: in.Text, Urgent: in.Urgent})
		return nil, r, err
	}
}

func teamEvalHandler(b Backend) mcp.ToolHandlerFor[teamEvalInput, client.TeamEval] {
	return func(_ context.Context, _ *mcp.CallToolRequest, in teamEvalInput) (*mcp.CallToolResult, client.TeamEval, error) {
		if strings.TrimSpace(in.Outcome) == "" {
			return nil, client.TeamEval{}, fmt.Errorf("outcome is required (dispatched, idle or failed)")
		}
		r, err := b.TeamEval(client.TeamEvalRecord{Outcome: in.Outcome, Reason: in.Reason})
		return nil, r, err
	}
}
