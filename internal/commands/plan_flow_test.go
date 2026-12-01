package commands

import (
	"testing"

	"github.com/inhere/gofer/internal/client"
)

func TestPlanFlowLine(t *testing.T) {
	steps := []string{"design", "review", "plan", "doing", "verify", "done"}
	cases := []struct {
		name string
		in   *client.PlanWorkItem
		want string
	}{
		{"no flow", nil, ""},
		{"a flow", &client.PlanWorkItem{ID: "w-1", Steps: steps, Step: "review", Status: "active"},
			"w-1 design ✓ → review ▶ → plan → doing → verify → done"},
		{"blocked", &client.PlanWorkItem{ID: "w-1", Steps: steps, Step: "plan", Status: "blocked"},
			"w-1 design ✓ → review ✓ → plan ⏸ → doing → verify → done"},
		{"an item with no flow", &client.PlanWorkItem{ID: "w-2", Status: "open"}, "w-2 (open)"},
	}
	for _, tc := range cases {
		if got := planFlowLine(tc.in); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}
