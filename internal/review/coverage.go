package review

import (
	"context"
	"fmt"
	"sort"
	"strings"
)

// maxFindings caps the findings a check result carries (design §总体方案 4): a report
// nobody could read is no better than no report.
const maxFindings = 200

// Reports are the report bodies a check reads: the two reviewers' and the verifier's.
type Reports struct {
	A, B, Summary string
}

// ReviewerCoverage is one reviewer's view of the manifest: how many files it reviewed,
// skipped and never mentioned, with the status of every file.
type ReviewerCoverage struct {
	Reviewed int               `json:"reviewed"`
	Skipped  int               `json:"skipped"`
	Missing  int               `json:"missing"`
	Rate     float64           `json:"rate"`
	Files    map[string]string `json:"files"`
	// Overstated lists the files the verifier says it reviewed while neither reviewer
	// did: the verifier read them, the review itself never happened.
	Overstated []string `json:"overstated,omitempty"`
}

// ResultFinding is one finding of the verifier's block with the place Locate put it.
type ResultFinding struct {
	Path      string `json:"path"`
	LineStart int    `json:"line_start,omitempty"`
	LineEnd   int    `json:"line_end,omitempty"`
	// Line is what the agent reported: a hint kept next to the located range (and the
	// only line information an unlocated finding has).
	Line       int    `json:"line,omitempty"`
	Unlocated  bool   `json:"unlocated,omitempty"`
	Ambiguous  bool   `json:"ambiguous,omitempty"`
	Severity   string `json:"severity"`
	Category   string `json:"category"`
	Title      string `json:"title"`
	Detail     string `json:"detail"`
	Suggestion string `json:"suggestion,omitempty"`
	Verdict    string `json:"verdict,omitempty"`
}

// Result is what `gofer/review-check` produces. Coverage that is incomplete and reports
// whose block is missing are reported here instead of failing the step (design 决策 5).
type Result struct {
	CoverageRate float64 `json:"coverage_rate"`
	// CoverageComplete says every manifest file was reviewed by at least one reviewer. It
	// does NOT say every review path worked: see EmptyReviewers.
	CoverageComplete bool                        `json:"coverage_complete"`
	Missing          []string                    `json:"missing"`
	PerReviewer      map[string]ReviewerCoverage `json:"per_reviewer"`
	// EmptyReviewers lists the review paths that reviewed nothing (gofer-xnq6): one path
	// failing before it starts leaves the other one carrying the whole review, which the
	// coverage numbers of a complete run would otherwise hide.
	EmptyReviewers []EmptyReviewer `json:"empty_reviewers"`
	Findings       []ResultFinding `json:"findings"`
	ParseErrors    []string        `json:"parse_errors"`
	Truncated      bool            `json:"truncated"`
	SummaryMD      string          `json:"summary_md"`
}

// EmptyReviewer is one review path that reviewed no file: every manifest file came back
// skipped, or the report never mentioned a file at all. Reasons are the distinct reasons
// its coverage entries give for skipping, in manifest order.
type EmptyReviewer struct {
	Reviewer string   `json:"reviewer"`
	Skipped  int      `json:"skipped"`
	Missing  int      `json:"missing"`
	Reasons  []string `json:"reasons,omitempty"`
}

// Reviewer keys of PerReviewer.
const (
	ReviewerA        = "a"
	ReviewerB        = "b"
	ReviewerVerifier = "verifier"
)

// Check reads the manifest of a review run and the reports written for it, then reports
// what was covered and where the findings really are. A report without a usable
// gofer-review block lands in ParseErrors and counts as "said nothing about any file";
// nothing here fails the step.
func Check(ctx context.Context, m Manifest, reports Reports) (Result, error) {
	res := Result{
		PerReviewer:    make(map[string]ReviewerCoverage, 3),
		Missing:        make([]string, 0),
		EmptyReviewers: make([]EmptyReviewer, 0, 2),
		Findings:       make([]ResultFinding, 0),
		ParseErrors:    make([]string, 0),
	}
	blocks := make(map[string]Block, 3)
	for _, in := range []struct{ key, body string }{
		{ReviewerA, reports.A}, {ReviewerB, reports.B}, {ReviewerVerifier, reports.Summary},
	} {
		if strings.TrimSpace(in.body) == "" {
			res.ParseErrors = append(res.ParseErrors, in.key+": the report is empty")
			continue
		}
		block, err := ParseBlock(in.body)
		if err != nil {
			res.ParseErrors = append(res.ParseErrors, in.key+": "+err.Error())
			continue
		}
		blocks[in.key] = block
	}

	paths := make([]string, 0, len(m.Files))
	for _, f := range m.Files {
		paths = append(paths, f.Path)
	}
	sort.Strings(paths)

	covered := 0
	for _, path := range paths {
		reviewed := false
		for _, key := range []string{ReviewerA, ReviewerB} {
			if coverageOf(blocks[key], path) == StatusReviewed {
				reviewed = true
			}
		}
		if reviewed {
			covered++
		} else {
			res.Missing = append(res.Missing, path)
		}
	}
	if len(paths) > 0 {
		res.CoverageRate = float64(covered) / float64(len(paths))
	} else {
		res.CoverageRate = 1
	}
	res.CoverageComplete = len(res.Missing) == 0

	for _, key := range []string{ReviewerA, ReviewerB, ReviewerVerifier} {
		res.PerReviewer[key] = coverageBy(blocks[key], paths)
	}
	verifier := res.PerReviewer[ReviewerVerifier]
	verifier.Overstated = make([]string, 0)
	for _, path := range paths {
		if verifier.Files[path] != StatusReviewed {
			continue
		}
		if coverageOf(blocks[ReviewerA], path) != StatusReviewed && coverageOf(blocks[ReviewerB], path) != StatusReviewed {
			verifier.Overstated = append(verifier.Overstated, path)
		}
	}
	res.PerReviewer[ReviewerVerifier] = verifier
	res.EmptyReviewers = emptyReviewers(blocks, res.PerReviewer, paths)

	if block, ok := blocks[ReviewerVerifier]; ok {
		res.Findings = locateFindings(ctx, m, block.Findings)
		if len(res.Findings) > maxFindings {
			res.Findings = res.Findings[:maxFindings]
			res.Truncated = true
		}
	}
	res.SummaryMD = resultSummary(m, res)
	return res, nil
}

// coverageOf returns the status block claims for path, or StatusMissing.
func coverageOf(block Block, path string) string {
	if item, ok := itemOf(block, path); ok {
		return item.Status
	}
	return StatusMissing
}

// itemOf returns the coverage entry block has for path.
func itemOf(block Block, path string) (CoverageItem, bool) {
	for _, item := range block.Coverage {
		if item.Path == path {
			return item, true
		}
	}
	return CoverageItem{}, false
}

// emptyReviewers lists the reviewer paths (a, b) that reviewed no manifest file, with the
// reasons their skipped entries give. The verifier is not listed: it checks findings rather
// than files, so an empty coverage block there says nothing about the review it did.
func emptyReviewers(blocks map[string]Block, covs map[string]ReviewerCoverage, paths []string) []EmptyReviewer {
	out := make([]EmptyReviewer, 0, 2)
	if len(paths) == 0 {
		return out
	}
	for _, key := range []string{ReviewerA, ReviewerB} {
		cov := covs[key]
		if cov.Reviewed > 0 {
			continue
		}
		reasons := make([]string, 0, cov.Skipped)
		seen := make(map[string]bool, cov.Skipped)
		for _, path := range paths {
			item, ok := itemOf(blocks[key], path)
			if !ok || item.Status != StatusSkipped {
				continue
			}
			reason := strings.TrimSpace(item.Reason)
			if reason == "" || seen[reason] {
				continue
			}
			seen[reason] = true
			reasons = append(reasons, reason)
		}
		out = append(out, EmptyReviewer{Reviewer: key, Skipped: cov.Skipped, Missing: cov.Missing, Reasons: reasons})
	}
	return out
}

// coverageBy counts one reviewer's coverage over the manifest paths.
func coverageBy(block Block, paths []string) ReviewerCoverage {
	cov := ReviewerCoverage{Files: make(map[string]string, len(paths))}
	for _, path := range paths {
		status := coverageOf(block, path)
		cov.Files[path] = status
		switch status {
		case StatusReviewed:
			cov.Reviewed++
		case StatusSkipped:
			cov.Skipped++
		default:
			cov.Missing++
		}
	}
	if len(paths) > 0 {
		cov.Rate = float64(cov.Reviewed) / float64(len(paths))
	} else {
		cov.Rate = 1
	}
	return cov
}

// locateFindings places every finding in the reviewed version. The changed hunks are read
// once per file, and only for the files that carry a finding (the third kind of git call,
// made here and nowhere else).
func locateFindings(ctx context.Context, m Manifest, findings []Finding) []ResultFinding {
	out := make([]ResultFinding, 0, len(findings))
	hunksOf := make(map[string][]Hunk, 4)
	for _, f := range findings {
		path := normalizeReportPath(f.Path)
		hunks, seen := hunksOf[path]
		if !seen && path != "" {
			// A file the reviewed version does not have (or git refuses) has no hunks;
			// Locate then reports the finding as unlocated.
			hunks, _ = Hunks(ctx, m.RepoDir, m.Base, m.Head, path)
			hunksOf[path] = hunks
		}
		loc := Location{Unlocated: true}
		if path != "" {
			loc = Locate(ctx, m.RepoDir, m.Head, f, hunks)
		}
		out = append(out, ResultFinding{
			Path: path, LineStart: loc.LineStart, LineEnd: loc.LineEnd, Line: f.Line,
			Unlocated: loc.Unlocated, Ambiguous: loc.Ambiguous,
			Severity: f.Severity, Category: f.Category, Title: f.Title, Detail: f.Detail,
			Suggestion: f.Suggestion, Verdict: f.Verdict,
		})
	}
	return out
}

// resultSummary renders the check result as markdown: how much was covered, per reviewer,
// then the findings from high to low severity.
func resultSummary(m Manifest, res Result) string {
	var b strings.Builder
	b.WriteString("# Review result\n\n")
	for _, e := range res.EmptyReviewers {
		b.WriteString(emptyReviewerLine(e))
		b.WriteString("\n\n")
	}
	fmt.Fprintf(&b, "Range: `%s..%s` head `%s`\n\n", short(m.Base), short(m.Head), m.Head)
	fmt.Fprintf(&b, "Coverage: %.1f%%", res.CoverageRate*100)
	if res.CoverageComplete {
		b.WriteString(" — every file was reviewed\n")
	} else {
		fmt.Fprintf(&b, " — %d file(s) no reviewer reviewed\n", len(res.Missing))
	}
	b.WriteString("\n| File |")
	for _, key := range []string{ReviewerA, ReviewerB, ReviewerVerifier} {
		fmt.Fprintf(&b, " %s |", key)
	}
	b.WriteString("\n|---|" + strings.Repeat("---|", 3) + "\n")
	for _, f := range m.Files {
		fmt.Fprintf(&b, "| `%s` |", f.Path)
		for _, key := range []string{ReviewerA, ReviewerB, ReviewerVerifier} {
			fmt.Fprintf(&b, " %s |", res.PerReviewer[key].Files[f.Path])
		}
		b.WriteString("\n")
	}
	if len(res.Missing) > 0 {
		b.WriteString("\nNot reviewed by anyone: ")
		b.WriteString(strings.Join(codeList(res.Missing), ", "))
		b.WriteString("\n")
	}
	if overstated := res.PerReviewer[ReviewerVerifier].Overstated; len(overstated) > 0 {
		b.WriteString("\nClaimed reviewed by the verifier only: ")
		b.WriteString(strings.Join(codeList(overstated), ", "))
		b.WriteString("\n")
	}
	if len(res.ParseErrors) > 0 {
		b.WriteString("\nReports without a usable review block:\n")
		for _, e := range res.ParseErrors {
			fmt.Fprintf(&b, "- %s\n", e)
		}
	}
	b.WriteString("\n## Findings\n\n")
	if len(res.Findings) == 0 {
		b.WriteString("(none)\n")
	}
	for _, severity := range []string{SeverityHigh, SeverityMedium, SeverityLow, ""} {
		for _, f := range res.Findings {
			if f.Severity != severity {
				continue
			}
			fmt.Fprintf(&b, "- **%s** %s — %s", severityLabel(f.Severity), findingPlace(f), f.Title)
			if f.Detail != "" {
				fmt.Fprintf(&b, ": %s", f.Detail)
			}
			if f.Verdict != "" {
				fmt.Fprintf(&b, " (`%s`)", f.Verdict)
			}
			b.WriteString("\n")
		}
	}
	if res.Truncated {
		fmt.Fprintf(&b, "\n(only the first %d findings are listed)\n", maxFindings)
	}
	return b.String()
}

// emptyReviewerLine is the alert one review path that reviewed nothing gets at the top of
// the summary: "every file was reviewed" must not be read as "both paths did their job".
func emptyReviewerLine(e EmptyReviewer) string {
	var b strings.Builder
	fmt.Fprintf(&b, "> **Reviewer %s reviewed no file** (", e.Reviewer)
	switch {
	case e.Skipped > 0 && e.Missing > 0:
		fmt.Fprintf(&b, "%d skipped, %d never mentioned", e.Skipped, e.Missing)
	case e.Skipped > 0:
		fmt.Fprintf(&b, "%d skipped", e.Skipped)
	default:
		b.WriteString("no manifest file mentioned in its report")
	}
	b.WriteString("): this review path is effectively empty")
	if len(e.Reasons) > 0 {
		fmt.Fprintf(&b, "; its skipped notes say: %s", strings.Join(codeList(e.Reasons), ", "))
	}
	b.WriteString(".")
	return b.String()
}

// severityLabel keeps an unknown severity visible instead of dropping its finding.
func severityLabel(severity string) string {
	if severity == "" {
		return "unspecified"
	}
	return severity
}

// findingPlace is where a finding points: the located range, or the agent's own line with
// a note that it could not be confirmed.
func findingPlace(f ResultFinding) string {
	if f.Unlocated {
		if f.Line > 0 {
			return fmt.Sprintf("`%s:%d` (unlocated, the agent's line)", f.Path, f.Line)
		}
		return fmt.Sprintf("`%s` (unlocated)", f.Path)
	}
	if f.LineStart == f.LineEnd || f.LineEnd == 0 {
		return fmt.Sprintf("`%s:%d`", f.Path, f.LineStart)
	}
	return fmt.Sprintf("`%s:%d-%d`", f.Path, f.LineStart, f.LineEnd)
}

// codeList wraps each path in backticks for a markdown line.
func codeList(paths []string) []string {
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		out = append(out, "`"+p+"`")
	}
	return out
}
