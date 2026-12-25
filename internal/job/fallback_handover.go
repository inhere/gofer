package job

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/inhere/gofer/internal/i18n"
)

const (
	fallbackHandoverMaxCommits     = 8
	fallbackHandoverMaxFiles       = 15
	fallbackHandoverCommitRunes    = 100
	fallbackHandoverDiffRunes      = 320
	fallbackHandoverReportRunes    = 400
)

// fallbackHandoverNote builds a deterministic, strictly bounded handover block from
// structured facts captured on the failed run (commits, uncommitted files / diff stat,
// self-reported reason or result.json summary). Every text snippet is folded and redacted
// through promptLine so secrets and embedded newlines never leak into the prompt.
// Returns "" when snap has no recorded progress, leaving the prompt unchanged.
func fallbackHandoverNote(lang i18n.Lang, snap JobResult) string {
	var lines []string

	if len(snap.Commits) > 0 {
		limit := min(len(snap.Commits), fallbackHandoverMaxCommits)
		items := make([]string, 0, limit)
		for i := 0; i < limit; i++ {
			c := snap.Commits[i]
			sha := strings.TrimSpace(c.SHA)
			if len(sha) > 8 {
				sha = sha[:8]
			}
			subj := promptLine(c.Subject, fallbackHandoverCommitRunes)
			if sha != "" && subj != "" {
				items = append(items, sha+" "+subj)
			} else if sha != "" {
				items = append(items, sha)
			} else if subj != "" {
				items = append(items, subj)
			}
		}
		if len(items) > 0 {
			joined := strings.Join(items, "; ")
			if extra := len(snap.Commits) - limit; extra > 0 {
				joined += fmt.Sprintf(" (+%d)", extra)
			}
			lines = append(lines, "- "+i18n.T(lang, "job.fallback.handover_commits", "n", strconv.Itoa(len(snap.Commits)), "items", joined))
		}
	}

	if len(snap.UncommittedFiles) > 0 {
		total := snap.UncommittedCount
		if total < len(snap.UncommittedFiles) {
			total = len(snap.UncommittedFiles)
		}
		limit := min(len(snap.UncommittedFiles), fallbackHandoverMaxFiles)
		files := make([]string, 0, limit)
		for i := 0; i < limit; i++ {
			if p := promptLine(snap.UncommittedFiles[i], 120); p != "" {
				files = append(files, p)
			}
		}
		if len(files) > 0 {
			joined := strings.Join(files, ", ")
			if extra := total - len(files); extra > 0 {
				joined += fmt.Sprintf(" (+%d)", extra)
			}
			lines = append(lines, "- "+i18n.T(lang, "job.fallback.handover_uncommitted", "n", strconv.Itoa(total), "items", joined))
		}
	} else if stat := promptLine(snap.DiffSummary, fallbackHandoverDiffRunes); stat != "" {
		lines = append(lines, "- "+i18n.T(lang, "job.fallback.handover_diff", "stat", stat))
	}

	if report := fallbackReportExcerpt(snap); report != "" {
		lines = append(lines, "- "+i18n.T(lang, "job.fallback.handover_report", "text", report))
	}

	if len(lines) == 0 {
		return ""
	}
	header := i18n.T(lang, "job.fallback.handover_header", "job", snap.ID)
	return header + "\n" + strings.Join(lines, "\n")
}

func fallbackReportExcerpt(snap JobResult) string {
	if s := promptLine(snap.ResultReason, fallbackHandoverReportRunes); s != "" {
		return s
	}
	if strings.TrimSpace(snap.ResultJSON) == "" {
		return ""
	}
	var payload struct {
		Summary string `json:"summary"`
		Message string `json:"message"`
	}
	if json.Unmarshal([]byte(snap.ResultJSON), &payload) != nil {
		return ""
	}
	if s := promptLine(payload.Summary, fallbackHandoverReportRunes); s != "" {
		return s
	}
	return promptLine(payload.Message, fallbackHandoverReportRunes)
}

func appendFallbackHandover(lang i18n.Lang, text string, snap JobResult) string {
	note := fallbackHandoverNote(lang, snap)
	if note == "" {
		return text
	}
	if strings.TrimSpace(text) == "" {
		return note
	}
	return text + "\n\n" + note
}
