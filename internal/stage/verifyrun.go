package stage

import (
	"github.com/inhere/gofer/internal/jobstore"
)

// The verify gate and the 「等我」 verify card look at the same finished runs of the flow's
// verify templates. Which runs count at all is one judgement (this file); whether a counted run
// verifies the flow is runContains' (gates.go), which both read too. Keeping the first half in
// one place is what keeps the card and the gate from disagreeing about a run.

// verifyRunKind is how one finished run of a verify template is treated by the verify step.
type verifyRunKind int

const (
	// verifyRunJudged is a run of the step's own templates: runContains decides whether it counts.
	verifyRunJudged verifyRunKind = iota
	// verifyRunSkipped is a run no run of which can count here (no configured check command).
	verifyRunSkipped
	// verifyRunUndecided is a run of the built-in template whose command cannot be read here.
	verifyRunUndecided
	// verifyRunOtherCmd is a run of the built-in template that ran another command.
	verifyRunOtherCmd
	// verifyRunOtherRepo is a run of the built-in template that checked out another repository.
	verifyRunOtherRepo
	// verifyRunRepoTpl is a run of a template kept in the project's repository, not counted for
	// this flow.
	verifyRunRepoTpl
)

// verifyRunKindOf is the judgement the verify gate and the 「等我」 verify card share about a
// finished run of a verify template: only a verifyRunJudged run can count, and every other kind
// is one of the gate's "not yet" reasons (verifyRunSkipped has none to tell).
func verifyRunKindOf(in evalInput, run jobstore.Workflow) verifyRunKind {
	if isRepoTemplateRun(run) {
		if !in.selfVerify {
			return verifyRunRepoTpl // a template kept in the repository is editable by the agent under check
		}
		// A small flow with the switch on counts it: the step is small enough for the agent
		// to judge its own verification (see selfverify.go).
		return verifyRunJudged
	}
	if !isBuiltinVerifyRun(run) {
		return verifyRunJudged
	}
	if in.verifyCmd == "" {
		return verifyRunSkipped // no configured command: no run of the built-in template can match it
	}
	same, err := in.runCmdMatches(run)
	if err != nil {
		return verifyRunUndecided
	}
	if !same {
		return verifyRunOtherCmd
	}
	if !in.runRepoMatches(run) {
		return verifyRunOtherRepo
	}
	return verifyRunJudged
}
