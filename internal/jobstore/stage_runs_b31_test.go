package jobstore

import (
	"testing"
	"time"

	"github.com/gookit/goutil/x/assert"
)

func linkRuns(t *testing.T, s *Store, id string) map[string]int {
	t.Helper()
	links, err := s.ListWorkLinksRole(id, "")
	assert.NoErr(t, err)
	got := map[string]int{}
	for _, l := range links {
		got[l.Ref] = l.StageRun
	}
	return got
}

func TestStartWorkStageAdoptsOnlyPlansLinkedAfterTheLastRunEnded(t *testing.T) {
	s := openTest(t)
	var clock int64 = 1_000
	s.SetClock(func() time.Time { return time.Unix(clock, 0) })
	w := stageItem(t, s)
	_, err := s.AddWorkLink(w.ID, WorkLinkPlan, "plan-pre", "human:a") // before any run: stays 0
	assert.NoErr(t, err)
	clock += 10
	startStage(t, s, w.ID)
	clock += 10
	finishStage(t, s, w.ID)
	clock += 10
	_, err = s.AddWorkLink(w.ID, WorkLinkPlan, "plan-gap", "human:a")
	assert.NoErr(t, err)
	_, err = s.AddWorkLinkRole(w.ID, WorkLinkDoc, "docs/x.md", "design", "human:a") // not a plan: left alone
	assert.NoErr(t, err)
	clock += 10
	_, err = s.StartWorkStage(WorkStage{WorkItemID: w.ID, Template: "small", Steps: []string{"doing"}}, "human:a")
	assert.NoErr(t, err)

	assert.Eq(t, map[string]int{"plan-pre": 0, "plan-gap": 2, "docs/x.md": 0}, linkRuns(t, s, w.ID))
}

func TestMergeWorkItemsKeepsLinkRoleAndStageRun(t *testing.T) {
	s := openTest(t)
	target := stageItem(t, s)
	src := stageItem(t, s)
	startStage(t, s, src.ID)
	_, err := s.AddWorkLink(src.ID, WorkLinkPlan, "plan-a", "human:a")
	assert.NoErr(t, err)
	_, err = s.AddWorkLinkRole(src.ID, WorkLinkJob, "job-r1", WorkJobRoleReview, "human:a")
	assert.NoErr(t, err)
	_, err = s.MergeWorkItems(target.ID, []string{src.ID}, "human:a")
	assert.NoErr(t, err)

	assert.Eq(t, map[string]int{"plan-a": 1, "job-r1": 1}, linkRuns(t, s, target.ID))
	roles, err := s.ListWorkLinksRole(target.ID, WorkLinkJob)
	assert.NoErr(t, err)
	assert.Eq(t, 1, len(roles))
	assert.Eq(t, WorkJobRoleReview, roles[0].Role)

	// The moved stage journal lines keep their run and structured event.
	var run int
	var data string
	assert.NoErr(t, s.db.QueryRow(`SELECT stage_run, data FROM work_journal WHERE work_item_id = ? AND kind = ? ORDER BY id LIMIT 1`, target.ID, WorkJournalStage).Scan(&run, &data))
	assert.Eq(t, 1, run)
	assert.NotEmpty(t, data)
}

func TestListStageRowsShowsTheArchivedRunsOwnPlan(t *testing.T) {
	s := openTest(t)
	var clock int64 = 1_000
	s.SetClock(func() time.Time { return time.Unix(clock, 0) })
	w := stageItem(t, s)
	for _, id := range []string{"plan-a", "plan-b"} {
		assert.NoErr(t, s.InsertPlan(Plan{PlanID: id, Title: id, ProjectKey: "p1"}))
	}
	startStage(t, s, w.ID)
	clock += 10
	_, err := s.AddWorkLink(w.ID, WorkLinkPlan, "plan-a", "human:a")
	assert.NoErr(t, err)
	clock += 10
	finishStage(t, s, w.ID)
	clock += 10
	_, err = s.StartWorkStage(WorkStage{WorkItemID: w.ID, Template: "small", Steps: []string{"doing"}}, "human:a")
	assert.NoErr(t, err)
	clock += 10
	_, err = s.AddWorkLink(w.ID, WorkLinkPlan, "plan-b", "human:a")
	assert.NoErr(t, err)
	clock += 10
	finishStage(t, s, w.ID)

	rows, err := s.ListStageRows(StageListFilter{Status: StageDone})
	assert.NoErr(t, err)
	assert.Eq(t, 2, len(rows))
	keys := make([]StageRunKey, 0, len(rows))
	for _, r := range rows {
		keys = append(keys, StageRunKey{WorkItemID: r.WorkItemID, Run: r.Run})
	}
	got, err := s.StageRunPlans(keys)
	assert.NoErr(t, err)
	assert.Eq(t, "plan-a", got[StageRunKey{w.ID, 1}].PlanID)
	assert.Eq(t, "plan-b", got[StageRunKey{w.ID, 2}].PlanID)
}

func TestStageRunPlansArchivedRunWithoutPlanShowsNone(t *testing.T) {
	s := openTest(t)
	w := stageItem(t, s)
	assert.NoErr(t, s.InsertPlan(Plan{PlanID: "plan-b", Title: "b", ProjectKey: "p1"}))
	startStage(t, s, w.ID)
	finishStage(t, s, w.ID)
	_, err := s.StartWorkStage(WorkStage{WorkItemID: w.ID, Template: "small", Steps: []string{"doing"}}, "human:a")
	assert.NoErr(t, err)
	_, err = s.AddWorkLink(w.ID, WorkLinkPlan, "plan-b", "human:a")
	assert.NoErr(t, err)

	got, err := s.StageRunPlans([]StageRunKey{{w.ID, 1}, {w.ID, 2}})
	assert.NoErr(t, err)
	_, has1 := got[StageRunKey{w.ID, 1}]
	assert.False(t, has1)
	assert.Eq(t, "plan-b", got[StageRunKey{w.ID, 2}].PlanID)
}
