package docreview

import (
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/jobstore"
)

// quoteRunes bounds the original text one entry of the summary repeats.
const quoteRunes = 300

// ContentFunc returns the current text of a project document ("" when it cannot be read);
// it lets the summary name the section an annotation sits in.
type ContentFunc func(project, path string) string

// Summary renders annotations as the structured feedback of a review round:
//
//	## 评审意见（第 N 轮，M 条）
//	1. [change] docs/design/x.md §「2.1 存储」
//	   原文：> …
//	   建议改成：…
//
// It is "" for no annotations. content may be nil (no section is named then).
func Summary(lang i18n.Lang, round int, anns []jobstore.DocAnnotation, content ContentFunc) string {
	if len(anns) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString(i18n.T(lang, "stage.review.header", "round", strconv.Itoa(round), "count", strconv.Itoa(len(anns))))
	b.WriteString("\n")
	cache := map[string]string{}
	for i, a := range anns {
		b.WriteString(strconv.Itoa(i+1) + ". [" + a.Kind + "] " + a.Path)
		if content != nil {
			key := a.Project + "\x00" + a.Path
			text, ok := cache[key]
			if !ok {
				text = content(a.Project, a.Path)
				cache[key] = text
			}
			if title := Section(text, a); title != "" {
				b.WriteString(" " + i18n.T(lang, "stage.review.section", "title", title))
			}
		}
		b.WriteString("\n   " + i18n.T(lang, "stage.review.quote") + " > " + oneLine(a.Quote) + "\n")
		switch a.Kind {
		case jobstore.AnnKindChange:
			b.WriteString("   " + i18n.T(lang, "stage.review.change") + " " + oneLine(a.Replacement) + "\n")
			if strings.TrimSpace(a.Body) != "" {
				b.WriteString("   " + i18n.T(lang, "stage.review.comment") + " " + oneLine(a.Body) + "\n")
			}
		case jobstore.AnnKindQuestion:
			b.WriteString("   " + i18n.T(lang, "stage.review.question") + " " + oneLine(a.Body) + "\n")
		default:
			b.WriteString("   " + i18n.T(lang, "stage.review.comment") + " " + oneLine(a.Body) + "\n")
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

// oneLine folds a text onto one line (the entry layout is line based) and cuts it.
func oneLine(s string) string {
	s = strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
	if utf8.RuneCountInString(s) > quoteRunes {
		s = string([]rune(s)[:quoteRunes]) + "…"
	}
	return s
}
