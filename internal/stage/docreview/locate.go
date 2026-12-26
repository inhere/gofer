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

// markdownInlineMarkers are the characters markdown adds around inline emphasis / code /
// strikethrough. The reader selects rendered text, which does not contain them.
const markdownInlineMarkers = "`*_~"

// lenient rewrites s the way the doc reader shows it: inline markers dropped, a
// [text](url) link reduced to its text, and every run of whitespace to one space. at maps
// each byte of the result back to its offset in s (last entry: len(s)), so a match found on
// the lenient text can be reported as a position in the source.
func lenient(s string) (string, []int) {
	var b strings.Builder
	at := make([]int, 0, len(s)+1)
	var walk func(s string, base int)
	walk = func(s string, base int) {
		for i := 0; i < len(s); {
			c := s[i]
			if c == ' ' || c == '\t' || c == '\n' || c == '\r' {
				// A whitespace run becomes one space; the mapping points at its first byte.
				start := i
				for i < len(s) && (s[i] == ' ' || s[i] == '\t' || s[i] == '\n' || s[i] == '\r') {
					i++
				}
				b.WriteByte(' ')
				at = append(at, base+start)
				continue
			}
			if c == '[' {
				if textEnd, linkEnd := linkBounds(s, i); linkEnd > 0 {
					walk(s[i+1:textEnd], base+i+1)
					i = linkEnd
					continue
				}
			}
			if strings.IndexByte(markdownInlineMarkers, c) >= 0 {
				i++
				continue
			}
			b.WriteByte(c)
			at = append(at, base+i)
			i++
		}
	}
	walk(s, 0)
	at = append(at, len(s))
	return b.String(), at
}

// lenientText is lenient without the offsets.
func lenientText(s string) string {
	t, _ := lenient(s)
	return t
}

// linkBounds reads a `[text](target)` link starting at s[open] ('[') and returns the offsets
// of the closing ']' and of the byte after ')'. -1, -1 when s[open:] is not a link.
func linkBounds(s string, open int) (textEnd, linkEnd int) {
	closeText := strings.IndexByte(s[open:], ']')
	if closeText <= 0 {
		return -1, -1
	}
	textEnd = open + closeText
	if textEnd+1 >= len(s) || s[textEnd+1] != '(' {
		return -1, -1
	}
	closeLink := strings.IndexByte(s[textEnd+1:], ')')
	if closeLink < 0 {
		return -1, -1
	}
	return textEnd, textEnd + 1 + closeLink + 1
}

// bestOffset finds quote in hay: every occurrence is scored by how well the text before and
// after it matches the stored context, the best one wins and the first of equals. -1 when the
// quote is absent.
func bestOffset(hay, quote, prefix, suffix string) int {
	if quote == "" {
		return -1
	}
	best, bestScore := -1, -1
	for from := 0; from <= len(hay); {
		i := strings.Index(hay[from:], quote)
		if i < 0 {
			break
		}
		pos := from + i
		score := 0
		if prefix != "" && strings.HasSuffix(hay[:pos], prefix) {
			score++
		}
		if suffix != "" && strings.HasPrefix(hay[pos+len(quote):], suffix) {
			score++
		}
		if score > bestScore {
			best, bestScore = pos, score
		}
		from = pos + 1
	}
	return best
}

// offset finds the annotation's quote in content (line endings normalized). A quote that
// appears verbatim in the source wins; otherwise both sides are compared with markdown inline
// markup removed, because the reader selects the rendered text (inline code, bold and links
// lose their markers) and that quote would never match the source verbatim. The lenient
// position is mapped back to the source. -1 when the quote is absent either way.
func offset(content string, a jobstore.DocAnnotation) int {
	content = normalize(content)
	quote := normalize(a.Quote)
	if quote == "" {
		return -1
	}
	prefix, suffix := normalize(a.Prefix), normalize(a.Suffix)
	if pos := bestOffset(content, quote, prefix, suffix); pos >= 0 {
		return pos
	}
	hay, at := lenient(content)
	pos := bestOffset(hay, lenientText(quote), lenientText(prefix), lenientText(suffix))
	if pos < 0 || pos >= len(at) {
		return -1
	}
	return at[pos]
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
