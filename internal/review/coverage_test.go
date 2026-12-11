package review

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

// coverageManifest is the manifest the check tests read: a.go and b.go exist in the
// reviewed version, c.go does not.
func coverageManifest(t *testing.T) (Manifest, string, string) {
	t.Helper()
	dir, base, head := locateRepo(t)
	return Manifest{
		RepoDir: dir, Base: base, Head: head, Kind: KindRange,
		Files: []File{{Path: "a.go"}, {Path: "b.go"}, {Path: "c.go"}},
	}, base, head
}

// TestCheck covers the per-reviewer coverage, the files nobody reviewed, the verifier's
// overstated claims and the located findings.
func TestCheck(t *testing.T) {
	m, _, _ := coverageManifest(t)
	reports := Reports{
		A: "Reviewed what I could.\n```gofer-review\n" +
			`{"coverage": [{"path": "a.go", "status": "reviewed"}, {"path": "b.go", "status": "skipped", "reason": "too large for me"}]}` +
			"\n```\n",
		B: "```gofer-review\n" +
			`{"coverage": [{"path": "a.go", "status": "reviewed"}, {"path": "b.go", "status": "reviewed"}]}` + "\n```\n",
		Summary: "```gofer-review\n" +
			`{"coverage": [{"path": "a.go", "status": "reviewed"}, {"path": "c.go", "status": "reviewed"}],` +
			`"findings": [{"path": "a.go", "existing_code": "x := 1", "line": 4, "severity": "high", "category": "correctness", "title": "wrong value", "detail": "detail", "verdict": "confirmed"}]}` +
			"\n```\n",
	}
	res, err := Check(context.Background(), m, reports)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if len(res.ParseErrors) != 0 {
		t.Errorf("parse errors = %v", res.ParseErrors)
	}
	if got, want := res.CoverageRate, 2.0/3.0; got != want {
		t.Errorf("coverage rate = %v, want %v", got, want)
	}
	if res.CoverageComplete || len(res.Missing) != 1 || res.Missing[0] != "c.go" {
		t.Errorf("missing = %v complete=%v", res.Missing, res.CoverageComplete)
	}
	a := res.PerReviewer[ReviewerA]
	if a.Reviewed != 1 || a.Skipped != 1 || a.Missing != 1 || a.Files["b.go"] != StatusSkipped || a.Files["c.go"] != StatusMissing {
		t.Errorf("reviewer a = %+v", a)
	}
	b := res.PerReviewer[ReviewerB]
	if b.Reviewed != 2 || b.Missing != 1 {
		t.Errorf("reviewer b = %+v", b)
	}
	v := res.PerReviewer[ReviewerVerifier]
	if v.Reviewed != 2 || len(v.Overstated) != 1 || v.Overstated[0] != "c.go" {
		t.Errorf("verifier = %+v, want c.go marked as claimed only", v)
	}
	if len(res.Findings) != 1 {
		t.Fatalf("findings = %+v", res.Findings)
	}
	f := res.Findings[0]
	if f.Path != "a.go" || f.LineStart == 0 || f.LineEnd < f.LineStart || f.Unlocated || f.Verdict != VerdictConfirmed {
		t.Errorf("finding = %+v", f)
	}
	for _, want := range []string{"Review result", "Coverage", "c.go", "Claimed reviewed", "wrong value"} {
		if !strings.Contains(res.SummaryMD, want) {
			t.Errorf("summary_md lacks %q:\n%s", want, res.SummaryMD)
		}
	}
}

// TestCheckEmptyReviewer: a review path that skipped every file (gofer-xnq6) is flagged
// even though the other path covered the manifest, and the reasons its skipped notes give
// reach the top of the summary. CoverageComplete keeps its meaning: every file was reviewed
// by someone.
func TestCheckEmptyReviewer(t *testing.T) {
	m, _, _ := coverageManifest(t)
	reports := Reports{
		A: "```gofer-review\n" +
			`{"coverage": [{"path": "a.go", "status": "reviewed"}, {"path": "b.go", "status": "reviewed"}, {"path": "c.go", "status": "reviewed"}]}` +
			"\n```\n",
		B: "I could not start the review.\n```gofer-review\n" +
			`{"coverage": [{"path": "a.go", "status": "skipped", "reason": "the sandbox refused the cache directory"},` +
			` {"path": "b.go", "status": "skipped", "reason": "the sandbox refused the cache directory"},` +
			` {"path": "c.go", "status": "skipped", "reason": "stopped before it started"}]}` + "\n```\n",
		Summary: "```gofer-review\n" + `{"coverage": [], "findings": []}` + "\n```\n",
	}
	res, err := Check(context.Background(), m, reports)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if !res.CoverageComplete || len(res.Missing) != 0 {
		t.Errorf("coverage = %v missing = %v, want complete", res.CoverageRate, res.Missing)
	}
	if len(res.EmptyReviewers) != 1 {
		t.Fatalf("empty reviewers = %+v, want only b", res.EmptyReviewers)
	}
	e := res.EmptyReviewers[0]
	if e.Reviewer != ReviewerB || e.Skipped != 3 || e.Missing != 0 {
		t.Errorf("empty reviewer = %+v", e)
	}
	if got := strings.Join(e.Reasons, "|"); got != "the sandbox refused the cache directory|stopped before it started" {
		t.Errorf("reasons = %q, want each distinct reason once", got)
	}
	alert := "> **Reviewer b reviewed no file** (3 skipped): this review path is effectively empty; its skipped notes say: `the sandbox refused the cache directory`"
	if !strings.Contains(res.SummaryMD, alert) {
		t.Errorf("summary_md must carry the alert %q:\n%s", alert, res.SummaryMD)
	}
	if strings.Index(res.SummaryMD, "Reviewer b reviewed no file") > strings.Index(res.SummaryMD, "Range:") {
		t.Errorf("the alert must come first:\n%s", res.SummaryMD)
	}
}

// TestCheckEmptyReviewerWithoutBlock: a reviewer whose report carries no block at all
// reviewed nothing either, and is flagged with the files it never mentioned.
func TestCheckEmptyReviewerWithoutBlock(t *testing.T) {
	m, _, _ := coverageManifest(t)
	res, err := Check(context.Background(), m, Reports{Summary: "```gofer-review\n" + `{"coverage": [], "findings": []}` + "\n```\n"})
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if len(res.EmptyReviewers) != 2 {
		t.Fatalf("empty reviewers = %+v, want both", res.EmptyReviewers)
	}
	for _, e := range res.EmptyReviewers {
		if e.Skipped != 0 || e.Missing != 3 || len(e.Reasons) != 0 {
			t.Errorf("empty reviewer = %+v", e)
		}
	}
	if !strings.Contains(res.SummaryMD, "> **Reviewer a reviewed no file** (no manifest file mentioned in its report)") {
		t.Errorf("summary must say the reviewer said nothing:\n%s", res.SummaryMD)
	}
}

// TestCheckEmptyManifest: a range without a file leaves nothing to review, so no review
// path is reported empty.
func TestCheckEmptyManifest(t *testing.T) {
	res, err := Check(context.Background(), Manifest{}, Reports{})
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if len(res.EmptyReviewers) != 0 || res.CoverageRate != 1 || !res.CoverageComplete {
		t.Errorf("result = %+v, want no empty reviewer and a complete empty coverage", res)
	}
	if strings.Contains(res.SummaryMD, "reviewed no file") {
		t.Errorf("summary has an alert it should not have:\n%s", res.SummaryMD)
	}
}

// TestCheckWithoutBlocks: a report without a block, with broken JSON or empty is reported
// and never fails the check (design 决策 5).
func TestCheckWithoutBlocks(t *testing.T) {
	m, _, _ := coverageManifest(t)
	reports := Reports{
		A:       "I read the diff and everything looked fine.\n",
		B:       "```gofer-review\n{oops}\n```\n",
		Summary: "",
	}
	res, err := Check(context.Background(), m, reports)
	if err != nil {
		t.Fatalf("Check must not fail: %v", err)
	}
	if len(res.ParseErrors) != 3 {
		t.Errorf("parse errors = %v, want one per report", res.ParseErrors)
	}
	if res.CoverageComplete || len(res.Missing) != 3 || len(res.Findings) != 0 {
		t.Errorf("result = %+v", res)
	}
	if !res.PerReviewer[ReviewerA].noData() {
		t.Errorf("a reviewer without a block reviewed nothing: %+v", res.PerReviewer[ReviewerA])
	}
	if len(res.EmptyReviewers) != 2 {
		t.Errorf("empty reviewers = %+v, want both paths", res.EmptyReviewers)
	}
}

// TestCheckUnlocatedKeepsTheAgentLine: an absent snippet stays unlocated and keeps the
// line the agent claimed.
func TestCheckUnlocatedKeepsTheAgentLine(t *testing.T) {
	m, _, _ := coverageManifest(t)
	reports := Reports{Summary: "```gofer-review\n" +
		`{"coverage": [], "findings": [{"path": "a.go", "existing_code": "not in the file", "line": 42, "severity": "low", "category": "docs", "title": "x", "detail": "y", "verdict": "unverified"}]}` +
		"\n```\n"}
	res, err := Check(context.Background(), m, reports)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Findings) != 1 || !res.Findings[0].Unlocated || res.Findings[0].Line != 42 || res.Findings[0].LineStart != 0 {
		t.Fatalf("findings = %+v", res.Findings)
	}
	if !strings.Contains(res.SummaryMD, "unlocated") {
		t.Errorf("summary must say the finding could not be located:\n%s", res.SummaryMD)
	}
}

// TestCheckTruncatesFindings: at most 200 findings are kept and the result says so.
func TestCheckTruncatesFindings(t *testing.T) {
	m, _, _ := coverageManifest(t)
	var b strings.Builder
	b.WriteString("```gofer-review\n{\"coverage\": [], \"findings\": [")
	for i := 0; i < maxFindings+5; i++ {
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, `{"path": "a.go", "existing_code": "x := 1", "severity": "low", "category": "docs", "title": "t%d", "detail": "d"}`, i)
	}
	b.WriteString("]}\n```\n")
	res, err := Check(context.Background(), m, Reports{Summary: b.String()})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Findings) != maxFindings || !res.Truncated {
		t.Errorf("findings = %d truncated=%v, want %d and truncated", len(res.Findings), res.Truncated, maxFindings)
	}
}

// TestCheckLocatesInSubdirectory: the manifest is read with --relative, so its paths are
// relative to the directory the step runs in; Locate reads the same file with the same
// base, whether that directory is the repository root or a sub-directory of it.
func TestCheckLocatesInSubdirectory(t *testing.T) {
	ctx := context.Background()
	repo := newRepo(t)
	base := commit(t, repo, "one", map[string]string{"sub/a.go": "package a\n"})
	head := commit(t, repo, "two", map[string]string{"sub/a.go": "package a\n\nfunc A() {}\n"})
	sub := filepath.Join(repo, "sub")
	m, err := BuildManifest(ctx, sub, Range{Base: base, Head: head, Kind: KindRange}, "", "")
	if err != nil {
		t.Fatalf("BuildManifest in a sub-directory: %v", err)
	}
	if len(m.Files) != 1 || m.Files[0].Path != "a.go" {
		t.Fatalf("files = %+v, want the sub-directory relative path", m.Files)
	}
	res, err := Check(ctx, m, Reports{Summary: "```gofer-review\n" +
		`{"coverage": [{"path": "a.go", "status": "reviewed"}], "findings": [{"path": "a.go", "existing_code": "func A() {}", "severity": "low", "category": "docs", "title": "t", "detail": "d"}]}` +
		"\n```\n"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Findings) != 1 || res.Findings[0].Unlocated || res.Findings[0].LineStart != 3 {
		t.Errorf("findings = %+v, want line 3", res.Findings)
	}
}

// noData reports whether a reviewer said nothing at all about the manifest.
func (c ReviewerCoverage) noData() bool {
	return c.Reviewed == 0 && c.Skipped == 0 && c.Missing == len(c.Files)
}
