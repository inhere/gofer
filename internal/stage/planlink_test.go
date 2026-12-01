package stage

import (
	"strings"
	"testing"

	"github.com/inhere/gofer/internal/jobstore"
)

func planLinked(t *testing.T, f *fix, workID, planID string) bool {
	t.Helper()
	links, err := f.store.ListWorkLinks(workID)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range links {
		if l.Kind == jobstore.WorkLinkPlan && l.Ref == planID {
			return true
		}
	}
	return false
}

func TestLinkPlanByIssueLinksAndHintsAtDesign(t *testing.T) {
	f := newFix(t)
	v, err := f.svc.Start(StartInput{Issue: "gofer-7abc", Template: TemplateFeature, ProjectKey: "p", By: "human:a"})
	if err != nil {
		t.Fatal(err)
	}
	res, err := f.svc.LinkPlan(PlanLinkInput{PlanID: "plan-1", Issue: "gofer-7abc", Project: "p", By: "human:a"})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Linked || res.WorkItemID != v.WorkItemID || res.Step != StepDesign {
		t.Fatalf("res = %+v", res)
	}
	if !planLinked(t, f, v.WorkItemID, "plan-1") {
		t.Fatal("plan link missing")
	}
	if !strings.Contains(strings.Join(res.Hints, "\n"), "still at design") {
		t.Fatalf("hints = %v", res.Hints)
	}
}

func TestLinkPlanByIssueWithoutFlowDoesNotLink(t *testing.T) {
	f := newFix(t)
	res, err := f.svc.LinkPlan(PlanLinkInput{PlanID: "plan-1", Issue: "gofer-9abc", Project: "p", By: "human:a"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Linked || len(res.Hints) == 0 {
		t.Fatalf("res = %+v", res)
	}
}

func TestLinkPlanByWorkID(t *testing.T) {
	f := newFix(t)
	v, err := f.svc.Start(StartInput{Issue: "gofer-7abc", Template: TemplateSmall, ProjectKey: "p", By: "human:a"})
	if err != nil {
		t.Fatal(err)
	}
	res, err := f.svc.LinkPlan(PlanLinkInput{PlanID: "plan-2", WorkItemID: v.WorkItemID, By: "human:a"})
	if err != nil || !res.Linked {
		t.Fatalf("res = %+v err = %v", res, err)
	}
	if _, err := f.svc.LinkPlan(PlanLinkInput{PlanID: "plan-3", WorkItemID: "nope"}); err == nil {
		t.Fatal("unknown work item should fail")
	}
}

func TestLinkPlanHintsWithoutArgs(t *testing.T) {
	f := newFix(t)
	v, err := f.svc.Start(StartInput{Issue: "gofer-7abc", Template: TemplateFeature, ProjectKey: "p", By: "human:a"})
	if err != nil {
		t.Fatal(err)
	}
	res, err := f.svc.LinkPlan(PlanLinkInput{PlanID: "plan-4", Description: "work for gofer-7abc follow-up", Project: "p"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Linked || len(res.Hints) != 1 || !strings.Contains(res.Hints[0], "work link "+v.WorkItemID+" --plan plan-4") {
		t.Fatalf("res = %+v", res)
	}
	if planLinked(t, f, v.WorkItemID, "plan-4") {
		t.Fatal("a suggestion must not link")
	}
	// No flow for the work, project runs flows: start-a-flow hint; --no-stage-hint silences it.
	res, _ = f.svc.LinkPlan(PlanLinkInput{PlanID: "plan-5", Description: "plain", Project: "p"})
	if len(res.Hints) != 1 || !strings.Contains(res.Hints[0], "gofer stage start") {
		t.Fatalf("res = %+v", res)
	}
	res, _ = f.svc.LinkPlan(PlanLinkInput{PlanID: "plan-5", Description: "plain", Project: "p", NoStageHint: true})
	if len(res.Hints) != 0 {
		t.Fatalf("res = %+v", res)
	}
	off := false
	cp := f.cfg.Projects["p"]
	cp.Stage.Enabled = &off
	f.cfg.Projects["p"] = cp
	res, _ = f.svc.LinkPlan(PlanLinkInput{PlanID: "plan-6", Description: "plain", Project: "p"})
	if len(res.Hints) != 0 {
		t.Fatalf("disabled project hinted: %+v", res)
	}
}
