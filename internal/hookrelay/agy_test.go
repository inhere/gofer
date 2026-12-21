package hookrelay

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestParseAgyPayloadEvents(t *testing.T) {
	t.Run("SessionStart falls back to workspacePaths", func(t *testing.T) {
		p, err := ParseAgyPayload(strings.NewReader(`{"conversationId":"cid-1","workspacePaths":["/repo/a"],"transcriptPath":"/tmp/t.jsonl","hookEventName":"SessionStart"}`))
		if err != nil {
			t.Fatalf("ParseAgyPayload: %v", err)
		}
		if p.Agent != AgentAgy || p.Dialect != AgentAgy || p.Event != "SessionStart" || p.RawEvent != "SessionStart" || p.Source != "startup" || p.Cwd != "/repo/a" || p.SessionID != "cid-1" {
			t.Fatalf("payload = %+v", p)
		}
	})

	t.Run("PreInvocation invocationNum gating", func(t *testing.T) {
		p0, err := ParseAgyPayload(strings.NewReader(`{"conversationId":"cid-1","cwd":"/repo","lastUserInput":"fix bug","hookEventName":"PreInvocation","invocationNum":0}`))
		if err != nil {
			t.Fatalf("invocation 0: %v", err)
		}
		if p0.Event != "UserPromptSubmit" || p0.RawEvent != "PreInvocation" || p0.Prompt != "fix bug" {
			t.Fatalf("p0 = %+v", p0)
		}
		p1, err := ParseAgyPayload(strings.NewReader(`{"conversationId":"cid-1","cwd":"/repo","lastUserInput":"fix bug","hookEventName":"PreInvocation","invocationNum":1}`))
		if err != nil {
			t.Fatalf("invocation 1: %v", err)
		}
		if p1.Event != "" || p1.RawEvent != "PreInvocation" {
			t.Fatalf("p1 = %+v, want empty Event for invocationNum>0", p1)
		}
	})

	t.Run("PostToolUse extracts run_command CommandLine", func(t *testing.T) {
		p, err := ParseAgyPayload(strings.NewReader(`{"conversationId":"cid-1","cwd":"/repo","hookEventName":"PostToolUse","toolCall":{"id":"tc1","name":"run_command","args":{"CommandLine":"go test ./..."}}}`))
		if err != nil {
			t.Fatalf("PostToolUse: %v", err)
		}
		if p.Event != "PostToolUse" || p.ToolName != "run_command" || p.ToolCommand != "go test ./..." {
			t.Fatalf("p = %+v", p)
		}
	})

	t.Run("Stop terminationReason mapping", func(t *testing.T) {
		pNorm, err := ParseAgyPayload(strings.NewReader(`{"conversationId":"cid-1","cwd":"/repo","hookEventName":"Stop","terminationReason":"NO_TOOL_CALL","continuationActive":true}`))
		if err != nil || pNorm.Event != "Stop" || !pNorm.StopHookActive {
			t.Fatalf("NO_TOOL_CALL: p=%+v err=%v", pNorm, err)
		}
		pCancel, err := ParseAgyPayload(strings.NewReader(`{"conversationId":"cid-1","cwd":"/repo","hookEventName":"Stop","terminationReason":"USER_CANCELED"}`))
		if err != nil || pCancel.Event != "Interrupt" {
			t.Fatalf("USER_CANCELED: p=%+v err=%v", pCancel, err)
		}
		pErr, err := ParseAgyPayload(strings.NewReader(`{"conversationId":"cid-1","cwd":"/repo","hookEventName":"Stop","terminationReason":"ERROR"}`))
		if err != nil || pErr.Event != "" || pErr.RawEvent != "Stop" {
			t.Fatalf("ERROR: p=%+v err=%v", pErr, err)
		}
	})

	t.Run("PreToolUse is no-op", func(t *testing.T) {
		p, err := ParseAgyPayload(strings.NewReader(`{"conversationId":"cid-1","cwd":"/repo","hookEventName":"PreToolUse"}`))
		if err != nil || p.Event != "" || p.RawEvent != "PreToolUse" {
			t.Fatalf("PreToolUse: p=%+v err=%v", p, err)
		}
	})
}

func TestAgyHookProtoJSONEncoders(t *testing.T) {
	if got := string(AgyInjectJSON("")); got != "{}" {
		t.Errorf("empty inject = %s, want {}", got)
	}
	var inj map[string]any
	if err := json.Unmarshal(AgyInjectJSON("hello"), &inj); err != nil {
		t.Fatalf("unmarshal inject: %v", err)
	}
	if len(inj) != 1 || inj["injectSteps"] == nil {
		t.Fatalf("inject JSON has unexpected keys: %v", inj)
	}

	var stopCont map[string]any
	if err := json.Unmarshal(AgyStopJSON(true, "keep going"), &stopCont); err != nil {
		t.Fatalf("unmarshal stop continue: %v", err)
	}
	if len(stopCont) != 2 || stopCont["decision"] != "continue" || stopCont["reason"] != "keep going" {
		t.Fatalf("stop continue JSON = %v", stopCont)
	}

	var stopAllow map[string]any
	if err := json.Unmarshal(AgyStopJSON(false, ""), &stopAllow); err != nil {
		t.Fatalf("unmarshal stop allow: %v", err)
	}
	if len(stopAllow) != 1 || stopAllow["decision"] != "" {
		t.Fatalf("stop allow JSON = %v", stopAllow)
	}

	if got := string(AgyPreToolJSON()); got != `{"decision":"allow"}` {
		t.Errorf("pretool = %s", got)
	}
	if !CatchUpAgent(AgentAgy) {
		t.Error("CatchUpAgent(AgentAgy) must be true")
	}
}
