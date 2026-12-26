package review

import (
	"strings"
	"testing"
)

// TestParseBlock: the last block wins, the format described in prose is not a block, and
// a broken block is an error rather than an empty result.
func TestParseBlock(t *testing.T) {
	// How a report really looks: the format is described with backticks in prose, then
	// the block comes last.
	report := "## Findings\n\nWrite the result as a `gofer-review` fenced JSON block, e.g.\n\n" +
		"```gofer-review\n{\"coverage\": [{\"path\": \"a.go\", \"status\": \"reviewed\"}], \"findings\": []}\n```\n\n" +
		"Everything reviewed.\n\n" +
		"```gofer-review\n" +
		`{"coverage": [{"path": "./a.go", "status": "reviewed"}, {"path": "b\\c.go", "status": "skipped", "reason": "lock"}]}` + "\n" +
		"```\n"
	block, err := ParseBlock(report)
	if err != nil {
		t.Fatalf("ParseBlock: %v", err)
	}
	if len(block.Coverage) != 2 || block.Coverage[0].Path != "a.go" || block.Coverage[0].Status != StatusReviewed {
		t.Errorf("coverage = %+v", block.Coverage)
	}
	if block.Coverage[1].Path != "b/c.go" || block.Coverage[1].Status != StatusSkipped || block.Coverage[1].Reason != "lock" {
		t.Errorf("second coverage = %+v", block.Coverage[1])
	}

	body := "no block here, just prose\n"
	if _, err := ParseBlock(body); err == nil || !strings.Contains(err.Error(), "gofer-review") {
		t.Errorf("missing block error = %v", err)
	}

	if _, err := ParseBlock("```gofer-review\n{not json}\n```\n"); err == nil {
		t.Error("broken JSON should be an error")
	}

	badStatus := "```gofer-review\n{\"coverage\": [{\"path\": \"a.go\", \"status\": \"looked\"}]}\n```\n"
	if _, err := ParseBlock(badStatus); err == nil || !strings.Contains(err.Error(), "unknown status") {
		t.Errorf("unknown status error = %v", err)
	}

	findings := "```gofer-review\n" + `{"coverage": [], "findings": [{"path": "a.go", "existing_code": "x := 1", "line": 7, "severity": "high", "category": "correctness", "title": "leak", "detail": "why", "verdict": "confirmed"}]}` + "\n```\n"
	block, err = ParseBlock(findings)
	if err != nil {
		t.Fatalf("ParseBlock findings: %v", err)
	}
	if len(block.Findings) != 1 || block.Findings[0].Line != 7 || block.Findings[0].Severity != SeverityHigh || block.Findings[0].Verdict != VerdictConfirmed {
		t.Errorf("findings = %+v", block.Findings)
	}
}
