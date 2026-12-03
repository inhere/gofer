package stage

import (
	"errors"
	"reflect"
	"testing"

	"github.com/inhere/gofer/internal/jobstore"
)

// flow starts a flow of a new work item (own issue, own title) in the fixture's project.
func (f *fix) flow(issue, title, tpl string) string {
	f.t.Helper()
	v, err := f.svc.Start(StartInput{Issue: issue, Template: tpl, ProjectKey: "p", Title: title, By: "human:a"})
	if err != nil {
		f.t.Fatal(err)
	}
	f.tick()
	return v.WorkItemID
}

func flowIDs(l FlowList) []string {
	out := make([]string, 0, len(l.Stages))
	for _, it := range l.Stages {
		out = append(out, it.WorkItemID)
	}
	return out
}

// flowsWorld has one flow of every status: open (design), open (review), done, dropped.
type flowsWorld struct {
	*fix
	design, review, done, dropped string
}

func newFlowsWorld(t *testing.T) *flowsWorld {
	f := newFix(t)
	w := &flowsWorld{fix: f}
	w.dropped = f.flow("gofer-d1", "Dropped One", TemplateSmall)
	w.done = f.flow("gofer-d2", "Finished Thing", TemplateSmall)
	w.design = f.flow("gofer-d3", "Alpha design", TemplateFeature)
	w.review = f.flow("gofer-d4", "beta review", TemplateFeature)
	f.stageAt(w.review, StepReview)
	if _, err := f.svc.Drop(w.dropped, "nope", "human:a"); err != nil {
		t.Fatal(err)
	}
	f.tick()
	if _, err := f.svc.Finish(w.done, "ok", "human:a"); err != nil {
		t.Fatal(err)
	}
	f.tick()
	return w
}

func TestListFlowsStatusFilters(t *testing.T) {
	w := newFlowsWorld(t)
	cases := []struct {
		status string
		want   []string
	}{
		{"", []string{w.review, w.design}},
		{"open", []string{w.review, w.design}},
		{"done", []string{w.done}},
		{"dropped", []string{w.dropped}},
		{"all", []string{w.done, w.review, w.design, w.dropped}},
	}
	for _, c := range cases {
		l, err := w.svc.ListFlows(FlowQuery{Status: c.status})
		if err != nil {
			t.Fatalf("%q: %v", c.status, err)
		}
		got := flowIDs(l)
		if len(got) != len(c.want) || l.Total != len(c.want) {
			t.Fatalf("status %q: got %v total %d, want %v", c.status, got, l.Total, c.want)
		}
		wantSet := map[string]bool{}
		for _, id := range c.want {
			wantSet[id] = true
		}
		for _, id := range got {
			if !wantSet[id] {
				t.Fatalf("status %q: unexpected %s in %v", c.status, id, got)
			}
		}
	}
	if _, err := w.svc.ListFlows(FlowQuery{Status: "bogus"}); !errors.Is(err, jobstore.ErrWorkInvalid) {
		t.Fatalf("bad status err = %v", err)
	}
}

func TestListFlowsFinishedAtAndTitleAndCreatedAt(t *testing.T) {
	w := newFlowsWorld(t)
	l, err := w.svc.ListFlows(FlowQuery{Status: "all"})
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range l.Stages {
		ws, _, _ := w.store.GetWorkStage(it.WorkItemID)
		if it.CreatedAt != ws.CreatedAt || it.CreatedAt == 0 {
			t.Fatalf("%s created_at = %d, want %d", it.WorkItemID, it.CreatedAt, ws.CreatedAt)
		}
		if ws.Open() && it.FinishedAt != 0 {
			t.Fatalf("open flow %s has finished_at %d", it.WorkItemID, it.FinishedAt)
		}
		if !ws.Open() && it.FinishedAt != ws.UpdatedAt {
			t.Fatalf("closed flow %s finished_at = %d, want %d", it.WorkItemID, it.FinishedAt, ws.UpdatedAt)
		}
		if it.Title == "" || it.Gate != nil {
			t.Fatalf("row = %+v", it)
		}
	}
}

func TestListFlowsQueryIsCaseInsensitiveSubstring(t *testing.T) {
	w := newFlowsWorld(t)
	l, err := w.svc.ListFlows(FlowQuery{Status: "all", Query: "ALPHA"})
	if err != nil || len(l.Stages) != 1 || l.Stages[0].WorkItemID != w.design || l.Total != 1 {
		t.Fatalf("q=ALPHA: %+v %v", flowIDs(l), err)
	}
	l, _ = w.svc.ListFlows(FlowQuery{Status: "all", Query: "review"})
	if len(l.Stages) != 1 || l.Stages[0].WorkItemID != w.review {
		t.Fatalf("q=review: %v", flowIDs(l))
	}
	l, _ = w.svc.ListFlows(FlowQuery{Status: "all", Query: "zzz"})
	if len(l.Stages) != 0 || l.Total != 0 {
		t.Fatalf("q=zzz: %v", flowIDs(l))
	}
}

func TestListFlowsPagingKeepsTotal(t *testing.T) {
	w := newFlowsWorld(t)
	full, _ := w.svc.ListFlows(FlowQuery{Status: "all"})
	var got []string
	for off := 0; off < 4; off += 2 {
		l, err := w.svc.ListFlows(FlowQuery{Status: "all", Limit: 2, Offset: off})
		if err != nil || l.Total != 4 || len(l.Stages) != 2 {
			t.Fatalf("page at %d: %v total %d err %v", off, flowIDs(l), l.Total, err)
		}
		got = append(got, flowIDs(l)...)
	}
	if !reflect.DeepEqual(got, flowIDs(full)) {
		t.Fatalf("pages %v != full %v", got, flowIDs(full))
	}
	l, _ := w.svc.ListFlows(FlowQuery{Status: "all", Limit: 2, Offset: 99})
	if len(l.Stages) != 0 || l.Total != 4 {
		t.Fatalf("past the end: %v total %d", flowIDs(l), l.Total)
	}
	// An open list given a limit pages too.
	l, _ = w.svc.ListFlows(FlowQuery{Limit: 1})
	if len(l.Stages) != 1 || l.Total != 2 {
		t.Fatalf("open limit 1: %v total %d", flowIDs(l), l.Total)
	}
}

func TestListFlowsDefaultsMatchListOpen(t *testing.T) {
	w := newFlowsWorld(t)
	old, err := w.svc.ListOpen("")
	if err != nil {
		t.Fatal(err)
	}
	l, err := w.svc.ListFlows(FlowQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if len(l.Stages) != len(old) || l.Total != len(old) {
		t.Fatalf("ListFlows = %v, ListOpen has %d", flowIDs(l), len(old))
	}
	for i, it := range l.Stages {
		if it.WorkItemID != old[i].WorkItemID || it.Fingerprint != old[i].Fingerprint || it.Step != old[i].Step {
			t.Fatalf("row %d: %+v != %+v", i, it.View, old[i])
		}
	}
	// The project argument narrows like ListOpen's.
	if l, _ := w.svc.ListFlows(FlowQuery{Project: "nope"}); len(l.Stages) != 0 || l.Total != 0 {
		t.Fatalf("other project: %v", flowIDs(l))
	}
}

func TestListFlowsPlanSummary(t *testing.T) {
	w := newFlowsWorld(t)
	for _, p := range []string{"plan-old", "plan-new"} {
		if err := w.store.InsertPlan(jobstore.Plan{PlanID: p, Title: "title of " + p}); err != nil {
			t.Fatal(err)
		}
	}
	for i, st := range []string{jobstore.TodoDone, jobstore.TodoDone, jobstore.TodoPending} {
		if err := w.store.InsertTodo(jobstore.PlanTodo{TodoID: "td-" + string(rune('a'+i)), PlanID: "plan-new", Title: "x", Status: st, Done: st == jobstore.TodoDone}); err != nil {
			t.Fatal(err)
		}
	}
	w.link(w.design, jobstore.WorkLinkPlan, "plan-old", "")
	w.tick()
	w.link(w.design, jobstore.WorkLinkPlan, "plan-new", "")
	l, err := w.svc.ListFlows(FlowQuery{})
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range l.Stages {
		switch it.WorkItemID {
		case w.design:
			want := &FlowPlan{ID: "plan-new", Title: "title of plan-new", Status: jobstore.PlanOpen, Done: 2, Total: 3}
			if !reflect.DeepEqual(it.Plan, want) {
				t.Fatalf("plan = %+v, want the newest link %+v", it.Plan, want)
			}
		default:
			if it.Plan != nil {
				t.Fatalf("%s has a plan %+v, want none", it.WorkItemID, it.Plan)
			}
		}
	}
}

func TestListFlowsWaitingEqualsWaiting(t *testing.T) {
	w := newFlowsWorld(t)
	facts, err := w.svc.Waiting(nil)
	if err != nil || len(facts) == 0 {
		t.Fatalf("waiting = %+v %v", facts, err)
	}
	want := map[string]string{}
	for _, f := range facts {
		want[f.WorkItemID] = f.Kind
	}
	if want[w.review] != WaitReview {
		t.Fatalf("review flow does not wait: %v", want)
	}
	l, err := w.svc.ListFlows(FlowQuery{Status: "all"})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, it := range l.Stages {
		if it.Waiting != "" {
			got[it.WorkItemID] = it.Waiting
		}
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("list waiting %v != Waiting() %v", got, want)
	}
}

func TestListFlowsScopeFilterNarrowsRowsAndTotal(t *testing.T) {
	w := newFlowsWorld(t)
	// A flow of another project.
	v, err := w.svc.Start(StartInput{Issue: "gofer-x1", Template: TemplateSmall, ProjectKey: "q", Title: "elsewhere", By: "human:a"})
	if err != nil {
		t.Fatal(err)
	}
	all, _ := w.svc.ListFlows(FlowQuery{Status: "all"})
	if all.Total != 5 {
		t.Fatalf("unscoped total = %d, want 5", all.Total)
	}
	only := func(keep string) func(string) bool { return func(p string) bool { return p == keep } }
	l, err := w.svc.ListFlows(FlowQuery{Status: "all", Allow: only("p")})
	if err != nil || l.Total != 4 {
		t.Fatalf("scope p: %v total %d %v", flowIDs(l), l.Total, err)
	}
	for _, it := range l.Stages {
		if it.WorkItemID == v.WorkItemID {
			t.Fatal("a flow of project q leaked through scope p")
		}
	}
	l, _ = w.svc.ListFlows(FlowQuery{Status: "all", Allow: only("q"), Limit: 1})
	if l.Total != 1 || len(l.Stages) != 1 || l.Stages[0].WorkItemID != v.WorkItemID {
		t.Fatalf("scope q: %v total %d", flowIDs(l), l.Total)
	}
	if l, _ = w.svc.ListFlows(FlowQuery{Allow: func(string) bool { return false }}); l.Total != 0 || len(l.Stages) != 0 {
		t.Fatalf("scope none: %v", flowIDs(l))
	}
}
