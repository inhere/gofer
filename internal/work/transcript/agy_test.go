package transcript

import (
	"strings"
	"testing"
)

func TestAgyDialectResolveAndParse(t *testing.T) {
	if got := Resolve("agy", "custom"); got != DialectAgy {
		t.Fatalf("Resolve(agy) = %q", got)
	}
	if got := DialectFor("agy"); got != DialectAgy {
		t.Fatalf("DialectFor(agy) = %q", got)
	}
	if got := DialectFor("agy-acp"); got != DialectAgy {
		t.Fatalf("DialectFor(agy-acp) = %q", got)
	}

	raw := strings.Join([]string{
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","content":"<USER_REQUEST>\nFix the parser bug\n</USER_REQUEST>\n<ADDITIONAL_METADATA>\ntime: now\n</ADDITIONAL_METADATA>"}`,
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","model":"gemini-test","input_tokens":100,"output_tokens":20,"tool_calls":[{"name":"run_command","args":{"CommandLine":"go test ./..."}}]}`,
		`{"step_index":2,"source":"MODEL","type":"GENERIC","status":"DONE","content":"tool stdout blob"}`,
		`{"step_index":3,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","content":"system notice"}`,
		`{"step_index":4,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","model":"gemini-test","input_tokens":200,"output_tokens":50,"content":"Parser bug is fixed."}`,
	}, "\n")

	// Explicit dialect and auto-sniff must yield identical turns.
	for _, dialect := range []string{DialectAgy, ""} {
		turns := Parse(dialect, []byte(raw))
		if len(turns) != 3 {
			t.Fatalf("dialect=%q: turns = %#v, want 3 (user, tool, assistant)", dialect, turns)
		}
		if turns[0].Role != RoleUser || turns[0].Text != "Fix the parser bug" {
			t.Errorf("dialect=%q: user turn = %+v", dialect, turns[0])
		}
		if turns[1].Role != RoleTool || !strings.Contains(turns[1].Text, "run_command") || !strings.Contains(turns[1].Text, "go test") {
			t.Errorf("dialect=%q: tool turn = %+v", dialect, turns[1])
		}
		if turns[2].Role != RoleAssistant || turns[2].Text != "Parser bug is fixed." {
			t.Errorf("dialect=%q: assistant turn = %+v", dialect, turns[2])
		}
	}
}
