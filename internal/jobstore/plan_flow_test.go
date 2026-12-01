package jobstore

import (
	"slices"
	"testing"
)

func TestPlanFlowsLooksUpTheFlowOfTheLinkingWorkItem(t *testing.T) {
	s := openTest(t)
	flowItem, err := s.CreateWorkItem(WorkItemInput{Title: "with a flow", Source: WorkOriginHuman, By: "human:a"})
	if err != nil {
		t.Fatal(err)
	}
	plainItem, err := s.CreateWorkItem(WorkItemInput{Title: "no flow", Source: WorkOriginHuman, By: "human:a"})
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range []struct{ item, ref string }{{flowItem.ID, "plan-a"}, {plainItem.ID, "plan-a"}, {plainItem.ID, "plan-b"}} {
		if _, err := s.AddWorkLink(l.item, WorkLinkPlan, l.ref, "human:a"); err != nil {
			t.Fatal(err)
		}
	}
	steps := []string{"design", "review", "plan", "doing", "verify", "done"}
	if _, err := s.StartWorkStage(WorkStage{WorkItemID: flowItem.ID, Template: "feature", Steps: steps}, "human:a"); err != nil {
		t.Fatal(err)
	}

	got, err := s.PlanFlows([]string{"plan-a", "plan-b", "plan-none"})
	if err != nil {
		t.Fatal(err)
	}
	a := got["plan-a"]
	if a.WorkItemID != flowItem.ID || a.Title != "with a flow" || a.Step != "design" || a.Status != StageActive || !slices.Equal(a.Steps, steps) {
		t.Fatalf("plan-a (the item with a flow wins) = %+v", a)
	}
	b := got["plan-b"]
	if b.WorkItemID != plainItem.ID || b.Step != "" || len(b.Steps) != 0 || b.Status == "" {
		t.Fatalf("plan-b (an item with no flow) = %+v", b)
	}
	if _, ok := got["plan-none"]; ok || len(got) != 2 {
		t.Fatalf("an unlinked plan must be absent: %+v", got)
	}
}
