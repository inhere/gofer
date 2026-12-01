package commands

import (
	"slices"

	"github.com/inhere/gofer/internal/client"
	"github.com/inhere/gofer/internal/stage"
)

// planFlowLine is the `flow:` line of `plan show`: the work item the plan belongs to and, when
// the item has a stage flow, its steps line with the current step marked. "" when the plan
// belongs to no work item.
func planFlowLine(w *client.PlanWorkItem) string {
	if w == nil || w.ID == "" {
		return ""
	}
	if len(w.Steps) == 0 {
		return w.ID + " (" + w.Status + ")"
	}
	v := stage.View{Steps: w.Steps, Status: w.Status}
	v.StepIndex = max(slices.Index(w.Steps, w.Step), 0)
	return w.ID + " " + stageStepsLine(v)
}
