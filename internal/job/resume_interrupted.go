package job

// resume_interrupted.go is the 「中断现场」 line of a continuation's task book (design
// 2026-12-04-handoff-reliability-design.md §R4): which tool call the previous run was in
// the middle of when it was cut short.
//
// A continuation used to say only WHICH error interrupted the run (NameAutoResume's
// hit), so an agent could repeat a write that had already taken effect — a file edit,
// a push, a message sent. The ACP structured record (artifacts/acp.jsonl, written by
// internal/runner/acp) keeps every tool call with its id and status, so the last call
// that STARTED and never reported a result is the one the run stopped inside.
//
// The read is best-effort by design (§R4.3: 只读已有记录，不挡住续跑): no result dir, no
// structured record (an exec / plain-CLI agent has none), an unreadable file or a
// non-ACP job all mean "nothing to say", never a failed continuation. What the line
// carries is bounded and scrubbed — the tool's own parameters are upstream data and may
// hold a credential (HR-06).

import (
	"bufio"
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/i18n/prompts"
	"github.com/inhere/gofer/internal/secret"
)

const (
	// interruptedScanBytes bounds how much of the structured record is read: only the END
	// matters (the call the run stopped in is the last one), and a long session's record
	// runs to megabytes.
	interruptedScanBytes = 1 << 20
	// interruptedArgsRunes caps the parameter summary inside the task book (§R4.2: 单行,
	// 限 200 字). A summary, not the arguments: the agent re-reads the real state anyway.
	interruptedArgsRunes = 200
	// interruptedToolRunes caps the tool name; an agent's own title can be a whole line of
	// prose, and the name is what the agent needs to recognise the call.
	interruptedToolRunes = 80
	// interruptedAcpFile is the ACP structured record under the job's result dir — the
	// file the acp runner writes (internal/runner/acp: ACPFileName) and the workbench /
	// 「消息」 list read (internal/streaming).
	interruptedAcpFile = "acp.jsonl"
	// acpToolCallRecord is the record type of a tool call / tool call refresh: one record
	// per changed snapshot, all of them sharing the ACP toolCallId.
	acpToolCallRecord = "tool_call"
)

// interruptedCall is a tool call a run did not finish: the tool's name and a one-line
// summary of its parameters, both already folded and scrubbed.
type interruptedCall struct {
	Tool string
	Args string
}

// lastInterruptedToolCall returns the last tool call of res's ACP record that started and
// never reported a result, pairing the records by tool call id. ok=false when the record
// has none — every call finished, or there is no record to read at all.
//
// A call is finished when its LAST status is a terminal one (ACP: completed / failed). A
// call whose records carry no status yet, or only pending / in_progress, is the shape of
// a run that died inside it.
func lastInterruptedToolCall(res JobResult) (interruptedCall, bool) {
	if strings.TrimSpace(res.ResultDir) == "" {
		return interruptedCall{}, false
	}
	raw, err := readFileTail(filepath.Join(res.ResultDir, "artifacts", interruptedAcpFile), interruptedScanBytes)
	if err != nil || len(raw) == 0 {
		return interruptedCall{}, false
	}

	type call struct {
		tool   string
		args   string
		status string
	}
	calls := make(map[string]*call)
	var order []string
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	scanner.Buffer(make([]byte, 0, 64<<10), interruptedScanBytes)
	for scanner.Scan() {
		var rec struct {
			T          string `json:"t"`
			ToolCallID string `json:"tool_call_id"`
			Title      string `json:"title"`
			Kind       string `json:"kind"`
			Status     string `json:"status"`
			RawInput   string `json:"raw_input"`
		}
		// The first line of a tail read may be cut in half, and the record holds many
		// other kinds: both simply fail to decode / to match and are skipped.
		if json.Unmarshal(scanner.Bytes(), &rec) != nil || rec.T != acpToolCallRecord || rec.ToolCallID == "" {
			continue
		}
		known, seen := calls[rec.ToolCallID]
		if !seen {
			known = &call{}
			calls[rec.ToolCallID] = known
			order = append(order, rec.ToolCallID)
		}
		// A refresh record carries only what changed: the name and the input come from the
		// first record that had them, the status from the last one that named a status.
		if known.tool == "" && rec.Title != "" {
			known.tool = rec.Title
		}
		if known.tool == "" && rec.Kind != "" {
			known.tool = rec.Kind
		}
		if known.args == "" && rec.RawInput != "" {
			known.args = rec.RawInput
		}
		if rec.Status != "" {
			known.status = rec.Status
		}
	}
	for i := len(order) - 1; i >= 0; i-- {
		known := calls[order[i]]
		if toolCallFinished(known.status) {
			continue
		}
		return interruptedCall{
			Tool: promptLine(known.tool, interruptedToolRunes),
			Args: promptLine(known.args, interruptedArgsRunes),
		}, true
	}
	return interruptedCall{}, false
}

// toolCallFinished reports whether status is a terminal ACP tool call status. Anything
// else — an empty status, pending, in_progress, or a status this build does not know —
// counts as unfinished: the line only asks the agent to CHECK, so a false positive costs
// one look at the file.
func toolCallFinished(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "completed", "failed":
		return true
	}
	return false
}

// promptLine folds text onto one bounded line of a task book: control characters and
// runs of whitespace become one space (an embedded newline must not write lines of its
// own into the prompt), backticks become quotes (the line shows the call as an inline
// code span), credential-looking assignments are redacted (HR-06), and the result is cut
// to maxRunes runes with an ellipsis. Redaction happens BEFORE the cut, the way the acp
// runner masks before it truncates: a secret straddling the cut would otherwise leave
// its prefix behind.
func promptLine(text string, maxRunes int) string {
	var b strings.Builder
	gap := false
	for _, r := range text {
		if r == '`' {
			r = '\''
		}
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			gap = b.Len() > 0
			continue
		}
		if gap {
			b.WriteByte(' ')
			gap = false
		}
		b.WriteRune(r)
	}
	out := strings.TrimSpace(b.String())
	out, _ = secret.RedactString(out)
	if maxRunes <= 0 {
		return out
	}
	runes := []rune(out)
	if len(runes) <= maxRunes {
		return out
	}
	return string(runes[:maxRunes-1]) + "…"
}

// interruptedNote renders the §R4 line for a continuation of src, or "" when the run left
// nothing to check: no unfinished tool call, no readable record, or a job with no
// structured record at all.
func interruptedNote(lang i18n.Lang, src JobResult) string {
	call, ok := lastInterruptedToolCall(src)
	if !ok {
		return ""
	}
	return prompts.MustRender(lang, prompts.NameResumeInterrupted,
		prompts.ResumeInterruptedData{Tool: call.Tool, Args: call.Args})
}

// appendInterruptedNote adds that line to the end of a continuation's task book text —
// the closing paragraph a taking-over agent reads right before it starts — and returns
// text unchanged when there is nothing to report. Appending (rather than prefixing) keeps
// every existing prompt byte-identical for a run without an interrupted call.
func appendInterruptedNote(lang i18n.Lang, text string, src JobResult) string {
	note := interruptedNote(lang, src)
	if note == "" {
		return text
	}
	if strings.TrimSpace(text) == "" {
		return note
	}
	return text + "\n\n" + note
}
