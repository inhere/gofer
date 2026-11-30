package thread

import (
	"fmt"
	"strings"

	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/jobstore"
)

// BuildInput turns one batch of thread events into the single input sent to the owner. The
// text always starts with the source mark, so an agent can tell external content from a
// person's own instruction; a batch of several events is numbered, and says how many came.
func BuildInput(lang i18n.Lang, th jobstore.Thread, evs []jobstore.ThreadEvent, batch int64) string {
	var b strings.Builder
	b.WriteString(i18n.T(lang, "thread.input.mark", "source", th.Source, "key", th.ExternalKey))
	b.WriteString("\n")
	b.WriteString(i18n.T(lang, "thread.input.notice"))
	b.WriteString("\n")
	if len(evs) > 1 {
		key := "thread.input.merged"
		if batch > 1 {
			key = "thread.input.replay"
		}
		b.WriteString(i18n.T(lang, key, "n", fmt.Sprint(len(evs))))
		b.WriteString("\n")
	}
	for i, e := range evs {
		text := strings.TrimSpace(e.Summary)
		if text == "" {
			text = strings.TrimSpace(e.Kind)
		}
		if len(evs) > 1 {
			fmt.Fprintf(&b, "%d. %s\n", i+1, text)
		} else {
			b.WriteString(text)
			b.WriteString("\n")
		}
	}
	return strings.TrimRight(b.String(), "\n")
}
