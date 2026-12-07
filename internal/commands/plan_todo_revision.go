package commands

import (
	"strings"

	"github.com/inhere/gofer/internal/client"
)

// R1 打回改派: a sent-back (`revision`) todo used to render as a bare `[!]` box, which
// told the reader neither what that state means nor which items took the work over —
// the replacement link only lived in the item's note text. `plan show` now says so on
// the item's own line, the same two facts `plan brief` already gives for that status.
//
// The wording comes from the CLI catalog (cli.plan.show.*), never from a literal: the
// languages ship separately and the guard rejects new Chinese in Go source.

// planShowRevision is the suffix a `revision` todo adds to its own `plan show` line:
// the state in words, plus the ids of the todos that stand in for it.
func planShowRevision(todoID string, all []client.Todo) string {
	s := "  " + cliText("cli.plan.show.revision")
	if repl := planShowReplacements(todoID, all); len(repl) > 0 {
		s += "  " + cliText("cli.plan.show.revision_by", "list", strings.Join(repl, ","))
	}
	return s
}

// planShowReplacements lists, in plan order, the todos that took a sent-back one over
// (their `revises` names it). The ids are what a reader acts on — the next `plan
// show` / `plan set-todo` call — so the titles A brief would print are not enough here.
func planShowReplacements(todoID string, all []client.Todo) []string {
	out := make([]string, 0, 1)
	for _, t := range all {
		if t.Revises == todoID && t.TodoID != "" {
			out = append(out, t.TodoID)
		}
	}
	return out
}
