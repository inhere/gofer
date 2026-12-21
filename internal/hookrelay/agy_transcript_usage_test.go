package hookrelay

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inhere/gofer/internal/i18n"
)

func TestAgyTranscriptLastAssistantText(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "transcript.jsonl")
	lines := []string{
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","content":"hi"}`,
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","content":"First reply"}`,
		`{"step_index":2,"source":"MODEL","type":"PLANNER_RESPONSE","content":"Latest reply"}`,
		// A trailing tool-only PLANNER_RESPONSE (no content) and GENERIC row must be skipped.
		`{"step_index":3,"source":"MODEL","type":"PLANNER_RESPONSE","tool_calls":[{"name":"read_file"}]}`,
		`{"step_index":4,"source":"MODEL","type":"GENERIC","content":"file body"}`,
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := LastAssistantTextForDialectIn(i18n.Default, AgentAgy, path, 0)
	if err != nil {
		t.Fatalf("LastAssistantTextForDialectIn: %v", err)
	}
	if got != "Latest reply" {
		t.Fatalf("got = %q, want %q", got, "Latest reply")
	}
}

func TestAgyUsageCollectorIncrementalAndDedup(t *testing.T) {
	dir := t.TempDir()
	stateDir := filepath.Join(dir, "usage-state")
	trPath := filepath.Join(dir, "transcript.jsonl")

	batch1 := strings.Join([]string{
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","content":"hi"}`,
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","model":"model-a","input_tokens":1000,"cache_read_tokens":200,"output_tokens":50}`,
		`{"step_index":2,"source":"MODEL","type":"GENERIC","content":"tool output"}`,
		// Repeated step_index 1 with larger output_tokens: only the growth (30) counts.
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","model":"model-a","input_tokens":1000,"cache_read_tokens":200,"output_tokens":80}`,
	}, "\n") + "\n"
	if err := os.WriteFile(trPath, []byte(batch1), 0o644); err != nil {
		t.Fatal(err)
	}

	c1 := &usageCollector{dir: stateDir, sid: "agy-sess-1", path: trPath, dialect: AgentAgy, budget: usageReadBudget, log: func(string, ...any) {}}
	d1, commit1, err := c1.collect()
	if err != nil || d1 == nil {
		t.Fatalf("collect1: delta=%+v err=%v", d1, err)
	}
	commit1(true)
	if d1.Main.Source != "transcript:agy" || d1.Main.InputTokens != 1000 || d1.Main.CacheReadTokens != 200 || d1.Main.OutputTokens != 80 || d1.Main.TotalTokens != 1280 {
		t.Fatalf("delta1.Main = %+v", d1.Main)
	}
	if m := d1.ByModel["model-a"]; m.TotalTokens != 1280 {
		t.Fatalf("delta1.ByModel = %+v", d1.ByModel)
	}

	// Re-collecting with no new lines yields nil delta.
	c2 := &usageCollector{dir: stateDir, sid: "agy-sess-1", path: trPath, dialect: AgentAgy, budget: usageReadBudget, log: func(string, ...any) {}}
	d2, commit2, err := c2.collect()
	if err != nil {
		t.Fatalf("collect2 err=%v", err)
	}
	commit2(true)
	if d2 != nil {
		t.Fatalf("expected nil delta on unchanged file, got %+v", d2)
	}

	// Appending a new PLANNER_RESPONSE reports only the new step's tokens.
	f, err := os.OpenFile(trPath, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`{"step_index":3,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","model":"model-b","input_tokens":500,"cache_read_tokens":100,"output_tokens":40,"content":"done"}` + "\n")
	_ = f.Close()

	c3 := &usageCollector{dir: stateDir, sid: "agy-sess-1", path: trPath, dialect: AgentAgy, budget: usageReadBudget, log: func(string, ...any) {}}
	d3, commit3, err := c3.collect()
	if err != nil || d3 == nil {
		t.Fatalf("collect3: delta=%+v err=%v", d3, err)
	}
	commit3(true)
	if d3.Main.InputTokens != 500 || d3.Main.CacheReadTokens != 100 || d3.Main.OutputTokens != 40 || d3.Main.TotalTokens != 640 {
		t.Fatalf("delta3.Main = %+v", d3.Main)
	}
	if m := d3.ByModel["model-b"]; m.TotalTokens != 640 {
		t.Fatalf("delta3.ByModel = %+v", d3.ByModel)
	}
}
