package review

import (
	"context"
	"strconv"
	"strings"
)

// Hunk is the head-side line range of one changed hunk: Start / End are 1-based and
// inclusive. A hunk that only deletes lines has no head-side range and is left out.
type Hunk struct {
	Start int `json:"start"`
	End   int `json:"end"`
}

// Location is where a finding's existing_code was found in the reviewed version.
type Location struct {
	LineStart int  `json:"line_start,omitempty"`
	LineEnd   int  `json:"line_end,omitempty"`
	Unlocated bool `json:"unlocated,omitempty"`
	// Ambiguous marks a snippet that occurs more than once even after preferring the
	// changed hunks: the location is the first candidate, a reader may have to look around.
	Ambiguous bool `json:"ambiguous,omitempty"`
}

// Hunks returns the changed hunks of path between base and head (third kind of git call,
// made in the check phase only and only for the files that carry a finding to locate).
func Hunks(ctx context.Context, dir, base, head, path string) ([]Hunk, error) {
	out, err := git(ctx, dir, "diff", "-U0", "--no-color", base, head, "--", path)
	if err != nil {
		return nil, err
	}
	var hunks []Hunk
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "@@") {
			continue
		}
		if h, ok := parseHunkHeader(line); ok && h.End >= h.Start {
			hunks = append(hunks, h)
		}
	}
	return hunks, nil
}

// parseHunkHeader reads the `+start,count` half of an `@@ -a,b +c,d @@` header.
func parseHunkHeader(line string) (Hunk, bool) {
	parts := strings.Fields(line)
	for _, part := range parts {
		if !strings.HasPrefix(part, "+") {
			continue
		}
		spec := strings.TrimPrefix(part, "+")
		startText, countText, ok := strings.Cut(spec, ",")
		start, err := strconv.Atoi(startText)
		if err != nil {
			return Hunk{}, false
		}
		count := 1
		if ok {
			if count, err = strconv.Atoi(countText); err != nil {
				return Hunk{}, false
			}
		}
		if count == 0 {
			return Hunk{}, false // a deletion-only hunk has no head-side lines
		}
		return Hunk{Start: start, End: start + count - 1}, true
	}
	return Hunk{}, false
}

// Locate finds f.ExistingCode in the version head of the repository at dir: the snippet is
// matched verbatim as whole lines (leading / trailing whitespace ignored), preferring a
// place inside one of the changed hunks. A snippet that is nowhere in that version — a
// moved file, a finding about code that was never there — is reported as Unlocated and
// keeps the line the agent claimed.
func Locate(ctx context.Context, dir, head string, f Finding, hunks []Hunk) Location {
	code := normalizeCode(f.ExistingCode)
	if len(code) == 0 {
		return Location{Unlocated: true}
	}
	path := normalizeReportPath(f.Path)
	if path == "" || strings.HasPrefix(path, "/") || strings.Contains(path, "..") {
		return Location{Unlocated: true}
	}
	// `<rev>:./<path>` reads the path relative to the working directory, the same way the
	// manifest's `--relative` paths and Hunks' pathspec do: it is right whether the reviewed
	// repository root is the working directory or a sub-directory of it.
	content, err := git(ctx, dir, "cat-file", "-p", head+":./"+path)
	if err != nil {
		return Location{Unlocated: true}
	}
	contentLines := strings.Split(content, "\n")
	for i := range contentLines {
		contentLines[i] = strings.TrimSpace(contentLines[i])
	}
	matches := matchLines(contentLines, code)
	if len(matches) == 0 {
		return Location{Unlocated: true}
	}
	loc := Location{LineStart: matches[0], LineEnd: matches[0] + len(code) - 1}
	if len(matches) == 1 {
		return loc
	}
	inHunk := make([]int, 0, len(matches))
	for _, start := range matches {
		if inAnyHunk(hunks, start, start+len(code)-1) {
			inHunk = append(inHunk, start)
		}
	}
	switch len(inHunk) {
	case 1:
		return Location{LineStart: inHunk[0], LineEnd: inHunk[0] + len(code) - 1}
	case 0:
		loc.Ambiguous = true
		return loc
	default:
		loc.LineStart, loc.LineEnd, loc.Ambiguous = inHunk[0], inHunk[0]+len(code)-1, true
		return loc
	}
}

// normalizeCode turns existing_code into the whole lines to compare: leading and trailing
// blank lines dropped, every remaining line's edge whitespace trimmed.
func normalizeCode(code string) []string {
	lines := strings.Split(normalizeNewlines(code), "\n")
	for i := range lines {
		lines[i] = strings.TrimSpace(lines[i])
	}
	for len(lines) > 0 && lines[0] == "" {
		lines = lines[1:]
	}
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

// normalizeNewlines drops the CR of a CRLF snippet, so a report written on Windows
// matches a blob stored with LF.
func normalizeNewlines(s string) string { return strings.ReplaceAll(s, "\r\n", "\n") }

// matchLines returns the 1-based start lines of every place code occurs in lines.
func matchLines(lines, code []string) []int {
	var out []int
	if len(code) == 0 || len(code) > len(lines) {
		return out
	}
	for i := 0; i+len(code) <= len(lines); i++ {
		matched := true
		for j := range code {
			if lines[i+j] != code[j] {
				matched = false
				break
			}
		}
		if matched {
			out = append(out, i+1)
		}
	}
	return out
}

// inAnyHunk reports whether [start, end] overlaps a changed hunk.
func inAnyHunk(hunks []Hunk, start, end int) bool {
	for _, h := range hunks {
		if start <= h.End && end >= h.Start {
			return true
		}
	}
	return false
}
