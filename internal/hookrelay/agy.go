package hookrelay

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

type rawAgyToolCall struct {
	ID   string          `json:"id"`
	Name string          `json:"name"`
	Args json.RawMessage `json:"args"`
}

type rawAgyPayload struct {
	ConversationID     string          `json:"conversationId"`
	WorkspacePaths     []string        `json:"workspacePaths"`
	TranscriptPath     string          `json:"transcriptPath"`
	ModelName          string          `json:"modelName"`
	LastUserInput      string          `json:"lastUserInput"`
	HookEventName      string          `json:"hookEventName"`
	Cwd                string          `json:"cwd"`
	InvocationNum      int             `json:"invocationNum"`
	InitialNumSteps    int             `json:"initialNumSteps"`
	ToolCall           *rawAgyToolCall `json:"toolCall"`
	StepIdx            int             `json:"stepIdx"`
	Error              string          `json:"error"`
	ExecutionNum       int             `json:"executionNum"`
	TerminationReason  string          `json:"terminationReason"`
	FullyIdle          bool            `json:"fullyIdle"`
	ContinuationActive bool            `json:"continuationActive"`
}

// ParseAgyPayload decodes Antigravity CLI's camelCase protojson hook stdin into
// gofer's agent-neutral Payload. Events that require no hub interaction (e.g.
// PreInvocation with invocationNum > 0, PreToolUse, or Stop with a non-normal
// terminationReason) return Payload{Event: "", RawEvent: ...} so the caller can
// still emit the strict protojson no-op response for that event.
func ParseAgyPayload(r io.Reader) (Payload, error) {
	data, err := io.ReadAll(io.LimitReader(r, maxStdin))
	if err != nil {
		return Payload{}, fmt.Errorf("hookrelay: read stdin: %w", err)
	}
	if strings.TrimSpace(string(data)) == "" {
		return Payload{}, fmt.Errorf("hookrelay: empty stdin (run only as an agy hook)")
	}
	var raw rawAgyPayload
	if err := json.Unmarshal(data, &raw); err != nil {
		return Payload{}, fmt.Errorf("hookrelay: decode agy stdin: %w", err)
	}
	sid := strings.TrimSpace(raw.ConversationID)
	if sid == "" {
		return Payload{}, fmt.Errorf("hookrelay: agy stdin has no conversationId")
	}
	rawEvent := strings.TrimSpace(raw.HookEventName)
	if rawEvent == "" {
		return Payload{}, fmt.Errorf("hookrelay: agy stdin has no hookEventName")
	}
	cwd := strings.TrimSpace(raw.Cwd)
	if cwd == "" {
		for _, wp := range raw.WorkspacePaths {
			if s := strings.TrimSpace(wp); s != "" {
				cwd = s
				break
			}
		}
	}
	p := Payload{
		Agent:          AgentAgy,
		Dialect:        AgentAgy,
		RawEvent:       rawEvent,
		SessionID:      sid,
		Cwd:            cwd,
		TranscriptPath: strings.TrimSpace(raw.TranscriptPath),
	}
	switch rawEvent {
	case "SessionStart":
		p.Event = "SessionStart"
		p.Source = "startup"
	case "PreInvocation":
		// PreInvocation fires before every model call in a turn; only the first
		// invocation (invocationNum == 0) represents the user's prompt submission.
		if raw.InvocationNum == 0 {
			p.Event = "UserPromptSubmit"
			p.Prompt = raw.LastUserInput
		}
	case "PostToolUse":
		p.Event = "PostToolUse"
		if raw.ToolCall != nil {
			p.ToolName = strings.TrimSpace(raw.ToolCall.Name)
			p.ToolInput = raw.ToolCall.Args
			p.ToolCommand = extractAgyCommandLine(raw.ToolCall.Args)
		}
	case "PreToolUse":
		// Antigravity PreToolUse does not accept injectSteps / additionalContext.
		p.Event = ""
	case "Stop":
		switch strings.TrimSpace(raw.TerminationReason) {
		case "USER_CANCELED":
			p.Event = "Interrupt"
		case "", "NO_TOOL_CALL":
			p.Event = "Stop"
			p.StopHookActive = raw.ContinuationActive
		default:
			// ERROR / MAX_INVOCATIONS / TERMINAL_CUSTOM_HOOK etc.: release without blocking.
			p.Event = ""
		}
	default:
		p.Event = ""
	}
	return p, nil
}

func extractAgyCommandLine(args json.RawMessage) string {
	if len(args) == 0 {
		return ""
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(args, &fields) != nil {
		return ""
	}
	for _, key := range []string{"CommandLine", "commandLine", "command", "cmd"} {
		v, ok := fields[key]
		if !ok {
			continue
		}
		var s string
		if json.Unmarshal(v, &s) == nil && strings.TrimSpace(s) != "" {
			return s
		}
	}
	return ""
}

// AgyInjectJSON encodes a strict protojson SessionStart / PreInvocation result.
// An empty context produces `{}`.
func AgyInjectJSON(ctx string) []byte {
	if strings.TrimSpace(ctx) == "" {
		return []byte("{}")
	}
	b, _ := json.Marshal(struct {
		InjectSteps []struct {
			SystemMessage struct {
				SystemMessage string `json:"systemMessage"`
			} `json:"systemMessage"`
		} `json:"injectSteps"`
	}{
		InjectSteps: []struct {
			SystemMessage struct {
				SystemMessage string `json:"systemMessage"`
			} `json:"systemMessage"`
		}{
			{
				SystemMessage: struct {
					SystemMessage string `json:"systemMessage"`
				}{SystemMessage: ctx},
			},
		},
	})
	return b
}

// AgyStopJSON encodes a strict protojson Stop result: "continue" with reason to
// re-enter the loop, or empty decision to allow stopping.
func AgyStopJSON(blocked bool, reason string) []byte {
	if blocked && strings.TrimSpace(reason) != "" {
		b, _ := json.Marshal(struct {
			Decision string `json:"decision"`
			Reason   string `json:"reason"`
		}{Decision: "continue", Reason: reason})
		return b
	}
	return []byte(`{"decision":""}`)
}

// AgyPreToolJSON encodes a strict protojson PreToolUse allow verdict.
func AgyPreToolJSON() []byte {
	return []byte(`{"decision":"allow"}`)
}

// AgyEmptyJSON returns the valid strict protojson no-op response for rawEvent.
func AgyEmptyJSON(rawEvent string) []byte {
	switch rawEvent {
	case "Stop":
		return []byte(`{"decision":""}`)
	case "PreToolUse":
		return AgyPreToolJSON()
	default:
		return []byte("{}")
	}
}

// AgyResultJSON encodes a hookrelay.Run Result into Antigravity's strict
// protojson response for rawEvent.
func AgyResultJSON(rawEvent string, res Result) []byte {
	switch rawEvent {
	case "Stop":
		return AgyStopJSON(res.Blocked, res.Reason)
	case "SessionStart", "PreInvocation":
		return AgyInjectJSON(res.Context)
	case "PreToolUse":
		return AgyPreToolJSON()
	default:
		return []byte("{}")
	}
}
