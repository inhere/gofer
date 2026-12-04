package job

// Tests of the 「中断现场」 line (design 2026-12-04-handoff-reliability-design.md §R4):
// which tool call the run a continuation picks up stopped inside, and that the line is
// bounded, single-line and free of credentials (HR-06) before it reaches a task book.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/i18n/prompts"
)

// acpJob writes the given ACP records (maps, encoded as JSON lines) into a fresh result
// dir and returns the job that points at it.
func acpJob(t *testing.T, records ...map[string]any) JobResult {
	t.Helper()
	dir := t.TempDir()
	writeAcpRecords(t, dir, records...)
	return JobResult{ID: "job-src", ResultDir: dir}
}

func writeAcpRecords(t *testing.T, resultDir string, records ...map[string]any) {
	t.Helper()
	dir := filepath.Join(resultDir, "artifacts")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, rec := range records {
		line, err := json.Marshal(rec)
		if err != nil {
			t.Fatal(err)
		}
		b.Write(line)
		b.WriteByte('\n')
	}
	if err := os.WriteFile(filepath.Join(dir, interruptedAcpFile), []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}

// toolCall is one acp.jsonl tool call record as the acp runner writes it.
func toolCall(id, title, status, rawInput string) map[string]any {
	rec := map[string]any{"t": "tool_call", "tool_call_id": id}
	if title != "" {
		rec["title"] = title
	}
	if status != "" {
		rec["status"] = status
	}
	if rawInput != "" {
		rec["raw_input"] = rawInput
	}
	return rec
}

// TestInterruptedToolCallPairing is the table of the record shapes: which call (if any) is
// reported, and how its parameters come out.
func TestInterruptedToolCallPairing(t *testing.T) {
	t.Parallel()
	longInput := `{"content":"` + strings.Repeat("x", 400) + `"}`
	tests := []struct {
		name    string
		result  JobResult
		wantOK  bool
		want    interruptedCall
		notWant string
	}{
		{
			name: "last unfinished call wins",
			result: acpJob(t,
				map[string]any{"t": "prompt", "text": "do the thing"},
				toolCall("c1", "read_file", "completed", `{"path":"a.go"}`),
				toolCall("c2", "write_file", "in_progress", `{"path":"b.go"}`)),
			wantOK: true,
			want:   interruptedCall{Tool: "write_file", Args: `{"path":"b.go"}`},
		},
		{
			name: "every call finished",
			result: acpJob(t,
				toolCall("c1", "read_file", "completed", `{"path":"a.go"}`),
				toolCall("c2", "write_file", "failed", `{"path":"b.go"}`),
				map[string]any{"t": "message", "text": "done"}),
			wantOK: false,
		},
		{
			name:   "no structured record at all",
			result: JobResult{ID: "job-src", ResultDir: t.TempDir()},
			wantOK: false,
		},
		{
			name:   "job without a result dir",
			result: JobResult{ID: "job-src"},
			wantOK: false,
		},
		{
			name: "a refresh record without a status keeps the call open",
			result: acpJob(t,
				toolCall("c1", "Bash", "pending", `{"command":"go test ./..."}`),
				map[string]any{"t": "tool_call", "tool_call_id": "c1", "content": "running"}),
			wantOK: true,
			want:   interruptedCall{Tool: "Bash", Args: `{"command":"go test ./..."}`},
		},
		{
			name: "a call started after the completed one is the interrupted one",
			result: acpJob(t,
				toolCall("c1", "write_file", "pending", `{"path":"a.go"}`),
				toolCall("c2", "write_file", "pending", `{"path":"b.go"}`),
				toolCall("c1", "write_file", "completed", "")),
			wantOK: true,
			want:   interruptedCall{Tool: "write_file", Args: `{"path":"b.go"}`},
		},
		{
			name: "no title falls back to the tool kind",
			result: acpJob(t,
				map[string]any{"t": "tool_call", "tool_call_id": "c1", "kind": "execute", "status": "in_progress"}),
			wantOK: true,
			want:   interruptedCall{Tool: "execute"},
		},
		{
			name: "newlines fold to one line and a credential is redacted",
			result: acpJob(t,
				toolCall("c1", "Bash", "in_progress",
					"{\"command\":\"deploy.sh\n--force --token=abcd1234efgh\"}")),
			wantOK:  true,
			notWant: "abcd1234efgh",
		},
		{
			name: "an overlong parameter summary is cut",
			result: acpJob(t,
				toolCall("c1", "write_file", "in_progress", longInput)),
			wantOK: true,
		},
		{
			name: "a backtick in the arguments cannot break the inline code span",
			result: acpJob(t,
				toolCall("c1", "Bash", "in_progress", `{"command":"echo `+"`date`"+`"}`)),
			wantOK:  true,
			notWant: "`date`",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, ok := lastInterruptedToolCall(tt.result)
			if ok != tt.wantOK {
				t.Fatalf("ok = %v, want %v (call %+v)", ok, tt.wantOK, got)
			}
			if !tt.wantOK {
				return
			}
			if tt.want.Tool != "" && got.Tool != tt.want.Tool {
				t.Errorf("tool = %q, want %q", got.Tool, tt.want.Tool)
			}
			if tt.want.Args != "" && got.Args != tt.want.Args {
				t.Errorf("args = %q, want %q", got.Args, tt.want.Args)
			}
			if strings.ContainsAny(got.Args, "\r\n") || strings.ContainsAny(got.Tool, "\r\n") {
				t.Errorf("summary spans lines: %+v", got)
			}
			if tt.notWant != "" && strings.Contains(got.Tool+" "+got.Args, tt.notWant) {
				t.Errorf("the summary kept %q: %+v", tt.notWant, got)
			}
			if n := len([]rune(got.Args)); n > interruptedArgsRunes {
				t.Errorf("args are %d runes, want at most %d: %q", n, interruptedArgsRunes, got.Args)
			}
			if n := len([]rune(got.Tool)); n > interruptedToolRunes {
				t.Errorf("tool is %d runes, want at most %d: %q", n, interruptedToolRunes, got.Tool)
			}
		})
	}
}

// TestInterruptedToolCallLongSummary pins the cut: the summary keeps the first runes and
// ends with an ellipsis, so the task book line stays one bounded paragraph.
func TestInterruptedToolCallLongSummary(t *testing.T) {
	t.Parallel()
	input := `{"command":"` + strings.Repeat("a", 400) + `"}`
	res := acpJob(t, toolCall("c1", "Bash", "in_progress", input))
	got, ok := lastInterruptedToolCall(res)
	if !ok {
		t.Fatal("no interrupted call found")
	}
	runes := []rune(got.Args)
	if len(runes) != interruptedArgsRunes {
		t.Fatalf("args are %d runes, want exactly %d: %q", len(runes), interruptedArgsRunes, got.Args)
	}
	if !strings.HasSuffix(got.Args, "…") {
		t.Errorf("a cut summary should say so: %q", got.Args)
	}
	if want := string([]rune(input)[:interruptedArgsRunes-1]); got.Args != want+"…" {
		t.Errorf("args = %q, want the first %d runes plus an ellipsis", got.Args, interruptedArgsRunes-1)
	}
}

// TestInterruptedToolCallReadsTheTail: the record of a long session is read from its END
// (at most 1 MiB), and the half line the window starts in does not break the pairing.
func TestInterruptedToolCallReadsTheTail(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "artifacts"), 0o755); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	// A completed call far behind the window, then enough text to push it out of it.
	b.WriteString(`{"t":"tool_call","tool_call_id":"old","title":"read_file","status":"completed"}` + "\n")
	for b.Len() < interruptedScanBytes+1024 {
		b.WriteString(`{"t":"message","text":"` + strings.Repeat("y", 900) + `"}` + "\n")
	}
	last, err := json.Marshal(toolCall("c9", "write_file", "pending", `{"path":"z.go"}`))
	if err != nil {
		t.Fatal(err)
	}
	b.WriteString(string(last) + "\n")
	if err := os.WriteFile(filepath.Join(dir, "artifacts", interruptedAcpFile), []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	got, ok := lastInterruptedToolCall(JobResult{ID: "job-src", ResultDir: dir})
	if !ok {
		t.Fatal("the trailing call was not found in the tail")
	}
	if got.Tool != "write_file" || got.Args != `{"path":"z.go"}` {
		t.Errorf("call = %+v, want write_file z.go", got)
	}
}

// TestResumeInterruptedLineInTaskBook: the line closes the automatic continuation's task
// book, and a run with nothing to report leaves that task book byte-identical.
func TestResumeInterruptedLineInTaskBook(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{Server: config.ServerConfig{Language: "zh-CN"},
		Projects: map[string]config.ProjectConfig{"self": {}}}
	src := acpJob(t, toolCall("c1", "write_file", "in_progress", `{"path":"a.go"}`))
	src.ProjectKey = "self"

	got := autoResumePrompt(cfg, src, "stream ended after retries")
	plain := prompts.MustRender(i18n.ZhCN, prompts.NameAutoResume, prompts.AutoResumeData{Hit: "stream ended after retries"})
	if !strings.HasPrefix(got, plain+"\n\n") {
		t.Fatalf("the interrupted line did not follow the auto-resume text:\n%s", got)
	}
	want := "上一轮在执行 `write_file {\"path\":\"a.go\"}` 时中断，结果未知；先核查它是否已生效，再继续。"
	// The whole task book is logged so a change to the text a model reads is reviewable
	// in `go test -v` without a deployment (the wording is a prompt, not a comment).
	t.Logf("auto-resume task book:\n%s", got)
	if !strings.HasSuffix(got, want) {
		t.Errorf("task book ends with the wrong line:\n got: %s\nwant: %s", got, want)
	}

	// No record (an exec / plain-CLI job), a finished record, an unreadable one: no line.
	for name, clean := range map[string]JobResult{
		"no record":      {ProjectKey: "self"},
		"plain-cli job":  {ProjectKey: "self", ResultDir: t.TempDir()},
		"all completed":  acpJob(t, toolCall("c1", "write_file", "completed", `{"path":"a.go"}`)),
		"missing result": {ProjectKey: "self", ResultDir: filepath.Join(t.TempDir(), "gone")},
	} {
		clean.ProjectKey = "self"
		if text := autoResumePrompt(cfg, clean, "boom"); strings.Contains(text, "上一轮在执行") {
			t.Errorf("%s: an interrupted line appeared without an interrupted call:\n%s", name, text)
		}
	}
}

// TestInterruptedNoteInTakeoverPrompt: the failover task book carries the same line, after
// the hand-over note it belongs to.
func TestInterruptedNoteInTakeoverPrompt(t *testing.T) {
	t.Parallel()
	src := acpJob(t, toolCall("c1", "Bash", "in_progress", `{"command":"git push"}`))
	note := interruptedNote(i18n.EN, src)
	if note == "" {
		t.Fatal("no interrupted note rendered")
	}
	if !strings.Contains(note, "`Bash {\"command\":\"git push\"}`") {
		t.Errorf("the note does not name the call: %s", note)
	}
	if !strings.Contains(note, "result is unknown") {
		t.Errorf("the note does not say the result is unknown: %s", note)
	}
	prompt := fallbackPrompt(i18n.EN, "codex", "at capacity", "do the thing")
	got := appendInterruptedNote(i18n.EN, prompt, src)
	if !strings.HasSuffix(got, prompt+"\n\n"+note) {
		t.Errorf("the note is not the closing paragraph of the takeover task book:\n%s", got)
	}
	// Nothing to report: the text comes back unchanged, byte for byte.
	if same := appendInterruptedNote(i18n.EN, prompt, JobResult{}); same != prompt {
		t.Errorf("an empty note changed the prompt:\n%s", same)
	}
}

// TestPromptLineScrubsBeforeCutting: the secret is redacted BEFORE the summary is cut, so a
// credential straddling the cut cannot leave its prefix in the task book (HR-06).
func TestPromptLineScrubsBeforeCutting(t *testing.T) {
	t.Parallel()
	// The token sits right where the 200-rune cut lands.
	filler := strings.Repeat("a", interruptedArgsRunes-30)
	got := promptLine("token=abcdefghijkl "+filler, interruptedArgsRunes)
	if strings.Contains(got, "abcdef") {
		t.Errorf("the credential survived: %q", got)
	}
	if !strings.Contains(got, "REDACTED") {
		t.Errorf("no redaction marker: %q", got)
	}
}
