// Package docreview is the logic of review annotations on project documents: finding an
// annotation's quote again in the current text and rendering the annotations of a review
// round as the feedback an agent receives. It reads no files and holds no state: the
// entry layers read the document, the stage service decides when to send the feedback.
package docreview

import (
	"strings"

	"github.com/inhere/gofer/internal/jobstore"
)

// Located is where an annotation sits in a document.
type Located struct {
	// Found is false when the quote cannot be found any more (the annotation is stale).
	Found bool `json:"found"`
	// Line is the 1-based line of the quote's first character (0 when not found).
	Line int `json:"line,omitempty"`
}

func normalize(s string) string { return strings.ReplaceAll(s, "\r\n", "\n") }

// offset finds the annotation's quote in content (line endings normalized): every
// occurrence is scored by how well the text before and after it matches the stored context,
// the best one wins and the first of equals. -1 when the quote is absent.
func offset(content string, a jobstore.DocAnnotation) int {
	content = normalize(content)
	quote := normalize(a.Quote)
	if quote == "" {
		return -1
	}
	best, bestScore := -1, -1
	for from := 0; from <= len(content); {
		i := strings.Index(content[from:], quote)
		if i < 0 {
			break
		}
		pos := from + i
		score := 0
		if a.Prefix != "" && strings.HasSuffix(content[:pos], normalize(a.Prefix)) {
			score++
		}
		if a.Suffix != "" && strings.HasPrefix(content[pos+len(quote):], normalize(a.Suffix)) {
			score++
		}
		if score > bestScore {
			best, bestScore = pos, score
		}
		from = pos + 1
	}
	return best
}

// Locate finds the annotation in the current text of its document.
func Locate(content string, a jobstore.DocAnnotation) Located {
	pos := offset(content, a)
	if pos < 0 {
		return Located{}
	}
	return Located{Found: true, Line: 1 + strings.Count(normalize(content)[:pos], "\n")}
}

// Section is the title of the nearest markdown heading above the annotation's quote ("" when
// the quote cannot be found or sits above every heading).
func Section(content string, a jobstore.DocAnnotation) string {
	pos := offset(content, a)
	if pos < 0 {
		return ""
	}
	lines := strings.Split(normalize(content)[:pos], "\n")
	inFence := false
	title := ""
	for _, l := range lines {
		t := strings.TrimSpace(l)
		if strings.HasPrefix(t, "```") || strings.HasPrefix(t, "~~~") {
			inFence = !inFence
			continue
		}
		if !inFence && strings.HasPrefix(t, "#") {
			if h := strings.TrimSpace(strings.TrimLeft(t, "#")); h != "" {
				title = h
			}
		}
	}
	return title
}
