package hookrelay

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/inhere/gofer/hooks"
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

const agyHookGroup = "gofer"

// agyGroupedEvent reports whether an Antigravity hook event uses the
// `[{"matcher": "...", "hooks": [...]}]` array form rather than flat handlers.
func agyGroupedEvent(event string) bool {
	return event == "PreToolUse" || event == "PostToolUse"
}

func stripOurAgyEntries(event string, entries []any) (kept []any, dropped int) {
	if agyGroupedEvent(event) {
		return stripOurs(entries)
	}
	for _, e := range entries {
		m, ok := e.(map[string]any)
		if ok && isOurCommand(m["command"]) {
			dropped++
			continue
		}
		kept = append(kept, e)
	}
	return kept, dropped
}

// installAgy merges gofer's embedded Antigravity hook group under the top-level
// "gofer" key of path, leaving every other named hook group untouched.
func installAgy(path string, remove, force bool) (InstallResult, error) {
	var wantDoc map[string]any
	if err := json.Unmarshal(hooks.AgyHooks, &wantDoc); err != nil {
		return InstallResult{}, fmt.Errorf("hookrelay: embedded template for agy is invalid: %w", err)
	}
	wantGroup, _ := wantDoc[agyHookGroup].(map[string]any)

	res := InstallResult{Path: path}
	doc := map[string]any{}
	raw, err := os.ReadFile(path)
	switch {
	case err == nil:
		if len(bytes.TrimSpace(raw)) > 0 {
			if uerr := json.Unmarshal(raw, &doc); uerr != nil {
				if !force {
					return res, fmt.Errorf("%s is not valid JSON (%v); fix it or pass --force to replace it", path, uerr)
				}
				res.Notes = append(res.Notes, "existing file was not valid JSON and has been replaced (--force)")
				doc = map[string]any{}
			}
		}
	case errors.Is(err, os.ErrNotExist):
		if remove {
			res.Notes = append(res.Notes, "nothing to remove: file does not exist")
			return res, nil
		}
		res.Created = true
	default:
		return res, fmt.Errorf("read %s: %w", path, err)
	}

	group, _ := doc[agyHookGroup].(map[string]any)
	if group == nil {
		group = map[string]any{}
	}
	for event, wantEntries := range wantGroup {
		existing, _ := group[event].([]any)
		kept, dropped := stripOurAgyEntries(event, existing)
		if remove {
			res.Removed += dropped
		} else {
			res.Replaced += dropped
			wl, _ := wantEntries.([]any)
			kept = append(kept, wl...)
			res.Added += len(wl)
		}
		if len(kept) == 0 {
			delete(group, event)
		} else {
			group[event] = kept
		}
	}
	for event, entries := range group {
		if _, inTemplate := wantGroup[event]; inTemplate {
			continue
		}
		list, ok := entries.([]any)
		if !ok {
			continue
		}
		kept, dropped := stripOurAgyEntries(event, list)
		if dropped > 0 {
			res.Removed += dropped
			if len(kept) == 0 {
				delete(group, event)
			} else {
				group[event] = kept
			}
		}
	}
	if len(group) == 0 {
		delete(doc, agyHookGroup)
	} else {
		doc[agyHookGroup] = group
	}
	if remove && len(doc) == 0 && !res.Created {
		doc = map[string]any{}
	}
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return res, fmt.Errorf("encode %s: %w", path, err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return res, fmt.Errorf("mkdir for %s: %w", path, err)
	}
	if err := os.WriteFile(path, append(out, '\n'), 0o644); err != nil {
		return res, fmt.Errorf("write %s: %w", path, err)
	}
	return res, nil
}

func hasAgyRelayHooksAt(path string) bool {
	raw, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	var doc map[string]any
	if json.Unmarshal(raw, &doc) != nil {
		return false
	}
	group, _ := doc[agyHookGroup].(map[string]any)
	for event, entries := range group {
		list, ok := entries.([]any)
		if !ok {
			continue
		}
		if _, dropped := stripOurAgyEntries(event, list); dropped > 0 {
			return true
		}
	}
	return false
}

func installAgyTrackerPrime(path string) (bool, error) {
	doc, err := readHookDoc(path)
	if err != nil {
		return false, err
	}
	group, _ := doc[agyHookGroup].(map[string]any)
	if group == nil {
		group = map[string]any{}
	}
	entries, _ := group["SessionStart"].([]any)
	wantCmd := trackerPrimeCommandFor(AgentAgy)
	for _, entry := range entries {
		item, _ := entry.(map[string]any)
		if cmd, _ := item["command"].(string); cmd == wantCmd {
			return false, nil
		}
	}
	primeEntry := map[string]any{
		"type":    "command",
		"command": wantCmd,
		"timeout": 10,
	}
	// Prepend so tracker prime runs before `gofer hook agy` on SessionStart.
	group["SessionStart"] = append([]any{primeEntry}, entries...)
	doc[agyHookGroup] = group
	return true, writeHookDoc(path, doc)
}

func removeAgyTrackerPrime(path string) (bool, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	doc := map[string]any{}
	if len(bytes.TrimSpace(raw)) != 0 {
		if err := json.Unmarshal(raw, &doc); err != nil {
			return false, fmt.Errorf("invalid hook JSON %s: %w", path, err)
		}
	}
	group, _ := doc[agyHookGroup].(map[string]any)
	entries, _ := group["SessionStart"].([]any)
	wantCmd := trackerPrimeCommandFor(AgentAgy)
	kept := make([]any, 0, len(entries))
	removed := false
	for _, entry := range entries {
		item, _ := entry.(map[string]any)
		if cmd, _ := item["command"].(string); cmd == wantCmd || cmd == trackerPrimePrefix {
			removed = true
			continue
		}
		kept = append(kept, entry)
	}
	if !removed {
		return false, nil
	}
	if len(kept) == 0 {
		delete(group, "SessionStart")
	} else {
		group["SessionStart"] = kept
	}
	if len(group) == 0 {
		delete(doc, agyHookGroup)
	} else {
		doc[agyHookGroup] = group
	}
	return true, writeHookDoc(path, doc)
}

func hasAgyTrackerPrime(path string) bool {
	raw, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	var doc map[string]any
	if json.Unmarshal(raw, &doc) != nil {
		return false
	}
	group, _ := doc[agyHookGroup].(map[string]any)
	entries, _ := group["SessionStart"].([]any)
	wantCmd := trackerPrimeCommandFor(AgentAgy)
	for _, entry := range entries {
		item, _ := entry.(map[string]any)
		if cmd, _ := item["command"].(string); cmd == wantCmd {
			return true
		}
	}
	return false
}
