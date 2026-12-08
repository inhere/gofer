// Package stagenote renders the stage-flow reminder a session sees: the one line injected
// before each turn, and the one-sentence start hint at session start. It is a leaf (i18n and
// msgprefix only) so the server (session view, ACP turn note) and the terminal hook share one
// wording and cannot drift apart; what a session is on comes from internal/stage.
package stagenote

import (
	"encoding/json"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/msgprefix"
)

// MaxBytes bounds the JSON size of a Brief, since it rides every heartbeat answer.
const MaxBytes = 300

// Brief is the `stage` object of a session view: where the flow of the work item the
// session is on stands. A session with no flow in progress carries Enabled only (the project
// has the flow on, so SessionStart suggests starting one); a project with the flow off and no
// flow in progress carries no object at all.
//
// It holds no gate result: evaluating a gate may run git, and the view is built on every
// heartbeat. The agent learns what is missing from `gofer stage done`.
type Brief struct {
	WorkItemID string `json:"work_item_id,omitempty"`
	Step       string `json:"step,omitempty"`
	// StepNo is the 1-based position of Step among StepTotal steps.
	StepNo    int `json:"step_no,omitempty"`
	StepTotal int `json:"step_total,omitempty"`
	// Status is active or blocked.
	Status string `json:"status,omitempty"`
	// Reason is why the flow is blocked (cut to keep the whole object within MaxBytes).
	Reason string `json:"reason,omitempty"`
	// SelfVerify says the step may be finished by the agent itself: the verify step of a small
	// flow whose project lets it (stage.small_self_verify), so the reminder names both routes.
	SelfVerify bool `json:"self_verify,omitempty"`
	Enabled    bool `json:"enabled,omitempty"`
	// NoWork says the session has just lost the work item it was on (the item ended): the next turn
	// tells it once that it is on no work item, and nothing is created for it automatically.
	NoWork bool `json:"no_work,omitempty"`
	// DocHint says a repository document names an issue that has no flow in progress, so the
	// session is told to start one (once per document issue, see internal/stage).
	DocHint *DocHint `json:"doc_hint,omitempty"`
}

// DocHint is a design / plan document whose header names an issue without a flow.
type DocHint struct {
	Doc   string `json:"doc"`
	Issue string `json:"issue"`
}

// InFlow reports whether the brief describes a flow in progress.
func (b Brief) InFlow() bool { return b.WorkItemID != "" && b.Step != "" }

// Fit returns b with Reason cut so that its JSON stays within MaxBytes (the document of a
// DocHint is cut the same way when the reason is already empty).
func (b Brief) Fit() Brief {
	for {
		raw, err := json.Marshal(b)
		if err != nil || len(raw) <= MaxBytes {
			return b
		}
		over := len(raw) - MaxBytes
		if b.Reason == "" {
			if b.DocHint == nil || b.DocHint.Doc == "" {
				return b
			}
			keep := len(b.DocHint.Doc) - over - len("…")
			if keep <= 0 {
				b.DocHint.Doc = ""
				continue
			}
			b.DocHint.Doc = cutBytes(b.DocHint.Doc, keep) + "…"
			continue
		}
		keep := len(b.Reason) - over - len("…")
		if keep <= 0 {
			b.Reason = ""
			continue
		}
		b.Reason = cutBytes(b.Reason, keep) + "…"
	}
}

func cutBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// Line renders the per-turn reminder of a flow in progress: the step, what to run when it is
// done, and the back / blocked commands. For a session with no flow it renders nothing, except
// the one hint a document of the repository gives (b.DocHint). The text carries the stage
// system prefix, so a session reads it as gofer speaking.
func Line(lang i18n.Lang, b Brief) string {
	if !b.InFlow() {
		switch {
		case b.NoWork:
			return NoWorkLine(lang)
		case b.DocHint != nil:
			return HintLine(lang, *b.DocHint)
		}
		return ""
	}
	key := "stage.note.active"
	if b.Status == "blocked" {
		key = "stage.note.blocked"
	}
	reason := strings.Join(strings.Fields(b.Reason), " ")
	if reason == "" {
		reason = "-"
	}
	body := i18n.T(lang, key,
		"work", b.WorkItemID, "no", strconv.Itoa(b.StepNo), "total", strconv.Itoa(b.StepTotal),
		"step", b.Step, "reason", reason)
	if b.SelfVerify {
		body += " " + i18n.T(lang, "stage.note.self_verify")
	}
	return msgprefix.FormatIn(lang, msgprefix.Stage, "", body)
}

// RemindLine is the turn the `remind` level sends a session when the flow enters one of its
// steps: continue with b.Step. The text carries the stage system prefix.
func RemindLine(lang i18n.Lang, b Brief) string {
	body := i18n.T(lang, "stage.remind.continue",
		"work", b.WorkItemID, "no", strconv.Itoa(b.StepNo), "total", strconv.Itoa(b.StepTotal), "step", b.Step)
	return msgprefix.FormatIn(lang, msgprefix.Stage, "", body)
}

// StartLine is the SessionStart hint for a session with no flow in progress.
func StartLine(lang i18n.Lang) string {
	return msgprefix.FormatIn(lang, msgprefix.Stage, "", i18n.T(lang, "stage.note.start"))
}

// HintLine is the hint of a document whose header names an issue that has no flow: start one.
func HintLine(lang i18n.Lang, h DocHint) string {
	return msgprefix.FormatIn(lang, msgprefix.Stage, "", i18n.T(lang, "stage.doc.no_flow", "doc", h.Doc, "issue", h.Issue))
}

// NoWorkLine is the one line a session reads after the work item it was on ended: it is on no work
// item now, and starting new work opens a flow first.
func NoWorkLine(lang i18n.Lang) string {
	return msgprefix.FormatIn(lang, msgprefix.Stage, "", i18n.T(lang, "stage.note.no_work"))
}

// SessionStartLine is what SessionStart adds for b: the current step of a flow in progress,
// else — with no flow — the hint a document of the repository gives (start the flow it names),
// else the start hint when the project has the flow on, else "".
func SessionStartLine(lang i18n.Lang, b *Brief) string {
	switch {
	case b == nil:
		return ""
	case b.InFlow():
		return Line(lang, *b)
	case b.NoWork:
		return NoWorkLine(lang)
	case b.DocHint != nil:
		return HintLine(lang, *b.DocHint)
	case b.Enabled:
		return StartLine(lang)
	}
	return ""
}
