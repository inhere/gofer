package review

import (
	"encoding/json"
	"fmt"
	"strings"
)

// BlockFence is the info string of the fenced JSON block a review report ends with, the
// same convention as the gofer-todos block a plan ends with.
const BlockFence = "gofer-review"

// Coverage statuses of one manifest file for one reviewer.
const (
	StatusReviewed = "reviewed"
	StatusSkipped  = "skipped"
	StatusMissing  = "missing" // derived by Check: the reviewer said nothing about the file
)

// Severities and verdicts of a finding (design §总体方案 3, 「评审块字段」).
const (
	SeverityHigh      = "high"
	SeverityMedium    = "medium"
	SeverityLow       = "low"
	VerdictConfirmed  = "confirmed"
	VerdictUnverified = "unverified"
)

// Block is the gofer-review block of one report: what its author covered and what it
// found.
type Block struct {
	Coverage []CoverageItem `json:"coverage"`
	Findings []Finding      `json:"findings"`
}

// CoverageItem is one manifest file as the report's author left it.
type CoverageItem struct {
	Path   string `json:"path"`
	Status string `json:"status"`
	Reason string `json:"reason,omitempty"`
}

// Finding is one problem a report lists. Path, ExistingCode and the judgement fields come
// from the agent; LineStart / LineEnd / Unlocated are filled by Locate.
type Finding struct {
	Path         string `json:"path"`
	ExistingCode string `json:"existing_code"`
	// Line is the line the agent believes the problem is on: a hint, not evidence.
	Line       int    `json:"line,omitempty"`
	Severity   string `json:"severity"`
	Category   string `json:"category"`
	Title      string `json:"title"`
	Detail     string `json:"detail"`
	Suggestion string `json:"suggestion,omitempty"`
	// Verdict is filled by the verifier only: confirmed / unverified.
	Verdict string `json:"verdict,omitempty"`
}

// ParseBlock returns the LAST gofer-review block of report. It reads the block the report
// actually ends with, so an agent quoting the format earlier in its text (or the prompt's
// own example) can not be mistaken for the result.
func ParseBlock(report string) (Block, error) {
	body, ok := lastBlock(report)
	if !ok {
		return Block{}, fmt.Errorf("no %s block", BlockFence)
	}
	var block Block
	if err := json.Unmarshal([]byte(body), &block); err != nil {
		return Block{}, fmt.Errorf("%s block is not valid JSON: %w", BlockFence, err)
	}
	for i := range block.Coverage {
		item := &block.Coverage[i]
		item.Path = normalizeReportPath(item.Path)
		item.Status = strings.ToLower(strings.TrimSpace(item.Status))
		switch item.Status {
		case StatusReviewed, StatusSkipped:
		default:
			return Block{}, fmt.Errorf("%s coverage entry %d: unknown status %q (want %s / %s)",
				BlockFence, i+1, item.Status, StatusReviewed, StatusSkipped)
		}
	}
	for i := range block.Findings {
		block.Findings[i].Path = normalizeReportPath(block.Findings[i].Path)
	}
	return block, nil
}

// normalizeReportPath accepts `./a/b.go` and `a\b.go` for the same `a/b.go`.
func normalizeReportPath(p string) string {
	p = normalizeSlashes(strings.TrimSpace(p))
	p = strings.TrimPrefix(p, "./")
	return p
}

// lastBlock returns the body of the last ```gofer-review fence in text.
func lastBlock(text string) (string, bool) {
	var (
		body    string
		found   bool
		inBlock bool
		lines   []string
	)
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if !inBlock {
			if info, ok := fenceInfo(trimmed); ok && isBlockFence(info) {
				inBlock = true
				lines = lines[:0]
			}
			continue
		}
		if isClosingFence(trimmed) {
			body, found = strings.Join(lines, "\n"), true
			inBlock = false
			continue
		}
		lines = append(lines, line)
	}
	return body, found
}

// fenceInfo splits an opening fence line into its backtick run and the info string.
func fenceInfo(line string) (string, bool) {
	ticks := len(line) - len(strings.TrimLeft(line, "`"))
	if ticks < 3 {
		return "", false
	}
	return strings.TrimSpace(line[ticks:]), true
}

// isBlockFence reports whether info names the review block (an extra trailing text after
// the name is tolerated, as in ```gofer-review json).
func isBlockFence(info string) bool {
	if info == "" {
		return false
	}
	name, _, _ := strings.Cut(info, " ")
	return strings.EqualFold(name, BlockFence)
}

// isClosingFence reports whether line closes a fence: nothing but backticks, at least
// three of them.
func isClosingFence(line string) bool {
	if len(line) < 3 {
		return false
	}
	for i := 0; i < len(line); i++ {
		if line[i] != '`' {
			return false
		}
	}
	return true
}
