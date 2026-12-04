package jobstore

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gookit/goutil/x/assert"
)

// finishStage ends the open flow of id (done) the way the stage service does.
func finishStage(t *testing.T, s *Store, id string) {
	t.Helper()
	ws, ok, err := s.GetWorkStage(id)
	assert.NoErr(t, err)
	assert.True(t, ok)
	applied, err := s.TransitionWorkStage(StageTransition{
		WorkItemID: id, FromStep: ws.Step, ToStep: ws.Step, ToStatus: StageDone, Journal: "stage finish: design finished by a person", By: "human:a",
		Event: StageEvent{Kind: "finished", Step: "design"},
	})
	assert.NoErr(t, err)
	assert.True(t, applied)
}

func TestStartWorkStageArchivesTheFinishedRun(t *testing.T) {
	s := openTest(t)
	w := stageItem(t, s)
	first := startStage(t, s, w.ID)
	assert.Eq(t, 1, first.Run)
	finishStage(t, s, w.ID)
	done, _, err := s.GetWorkStage(w.ID)
	assert.NoErr(t, err)

	second, err := s.StartWorkStage(WorkStage{WorkItemID: w.ID, Template: "small", Steps: []string{"doing", "verify"}}, "human:a")
	assert.NoErr(t, err)
	assert.Eq(t, 2, second.Run)
	assert.Eq(t, "small", second.Template)
	assert.True(t, second.Rev > done.Rev) // rev goes on across runs

	runs, err := s.ListWorkStageRuns(w.ID)
	assert.NoErr(t, err)
	assert.Eq(t, 2, len(runs))
	assert.Eq(t, 1, runs[0].Run)
	assert.Eq(t, StageDone, runs[0].Status)
	assert.Eq(t, "feature", runs[0].Template)
	assert.Eq(t, done.Rev, runs[0].Rev)
	assert.Eq(t, 2, runs[1].Run)

	got, ok, err := s.GetWorkStageRun(w.ID, 1)
	assert.NoErr(t, err)
	assert.True(t, ok)
	assert.Eq(t, StageDone, got.Status)
	_, ok, err = s.GetWorkStageRun(w.ID, 5)
	assert.NoErr(t, err)
	assert.False(t, ok)
	cur, ok, err := s.GetWorkStageRun(w.ID, 2)
	assert.NoErr(t, err)
	assert.True(t, ok)
	assert.Eq(t, StageActive, cur.Status)

	// A flow still in progress is not restarted over.
	_, err = s.StartWorkStage(WorkStage{WorkItemID: w.ID, Template: "small", Steps: []string{"doing"}}, "human:a")
	assert.ErrIs(t, err, ErrStageActive)

	// The journal lines are stamped with their run.
	l1, err := s.StageHistoryLines(w.ID, 1)
	assert.NoErr(t, err)
	l2, err := s.StageHistoryLines(w.ID, 2)
	assert.NoErr(t, err)
	assert.Eq(t, 2, len(l1)) // start, finish
	assert.Eq(t, 1, len(l2)) // start
	ev, ok := DecodeStageEvent(l2[0].Data)
	assert.True(t, ok)
	assert.Eq(t, StageEventStart, ev.Kind)
	assert.Eq(t, "doing", ev.Step)
	assert.Eq(t, "small", ev.Template)
}

func TestRunMatches(t *testing.T) {
	assert.True(t, RunMatches(2, 2))
	assert.False(t, RunMatches(1, 2))
	assert.True(t, RunMatches(0, 1))  // written before runs existed or outside a flow: the first run
	assert.False(t, RunMatches(0, 2)) // ... and never a later one
}

func TestWorkLinksAreStampedWithTheOpenRun(t *testing.T) {
	s := openTest(t)
	var clock int64 = 1_000
	s.SetClock(func() time.Time { return time.Unix(clock, 0) })
	w := stageItem(t, s)
	_, err := s.AddWorkLink(w.ID, WorkLinkPlan, "plan-before", "human:a")
	assert.NoErr(t, err)
	clock += 10
	startStage(t, s, w.ID)
	clock += 10
	_, err = s.AddWorkLink(w.ID, WorkLinkPlan, "plan-a", "human:a")
	assert.NoErr(t, err)
	_, err = s.AddWorkLinkRole(w.ID, WorkLinkJob, "job-r1", WorkJobRoleReview, "human:a")
	assert.NoErr(t, err)
	clock += 10
	finishStage(t, s, w.ID)
	clock += 10
	_, err = s.AddWorkLink(w.ID, WorkLinkPlan, "plan-between", "human:a")
	assert.NoErr(t, err)
	clock += 10
	_, err = s.StartWorkStage(WorkStage{WorkItemID: w.ID, Template: "small", Steps: []string{"doing"}}, "human:a")
	assert.NoErr(t, err)

	stamp := func() map[string]int {
		links, err := s.ListWorkLinksRole(w.ID, "")
		assert.NoErr(t, err)
		out := map[string]int{}
		for _, l := range links {
			out[l.Ref] = l.StageRun
		}
		return out
	}
	assert.Eq(t, map[string]int{"plan-before": 0, "plan-a": 1, "job-r1": 1, "plan-between": 2}, stamp())

	// Linking a plan again in the open run moves it there; a job link is not moved.
	_, err = s.AddWorkLink(w.ID, WorkLinkPlan, "plan-a", "human:a")
	assert.NoErr(t, err)
	_, err = s.AddWorkLink(w.ID, WorkLinkPlan, "plan-before", "human:a")
	assert.NoErr(t, err)
	_, err = s.AddWorkLinkRole(w.ID, WorkLinkJob, "job-r1", WorkJobRoleReview, "human:a")
	assert.NoErr(t, err)
	assert.Eq(t, map[string]int{"plan-before": 2, "plan-a": 2, "job-r1": 1, "plan-between": 2}, stamp())
}

func TestStagePlansPrefersALinkOfTheCurrentRun(t *testing.T) {
	s := openTest(t)
	var clock int64 = 1_000
	s.SetClock(func() time.Time { return time.Unix(clock, 0) })
	w := stageItem(t, s)
	for _, id := range []string{"plan-a", "plan-b"} {
		assert.NoErr(t, s.InsertPlan(Plan{PlanID: id, Title: id, ProjectKey: "p1"}))
	}
	startStage(t, s, w.ID)
	for _, id := range []string{"plan-a", "plan-b"} { // b is the newer link
		clock += 10
		_, err := s.AddWorkLink(w.ID, WorkLinkPlan, id, "human:a")
		assert.NoErr(t, err)
	}
	got, err := s.StagePlans([]string{w.ID})
	assert.NoErr(t, err)
	assert.Eq(t, "plan-b", got[w.ID].PlanID)

	clock += 10
	finishStage(t, s, w.ID)
	clock += 10
	_, err = s.StartWorkStage(WorkStage{WorkItemID: w.ID, Template: "feature", Steps: []string{"design", "review"}}, "human:a")
	assert.NoErr(t, err)
	clock += 10
	_, err = s.AddWorkLink(w.ID, WorkLinkPlan, "plan-a", "human:a") // taken over by run 2, older than b's link
	assert.NoErr(t, err)
	got, err = s.StagePlans([]string{w.ID})
	assert.NoErr(t, err)
	assert.Eq(t, "plan-a", got[w.ID].PlanID)

	flows, err := s.PlanFlows([]string{"plan-a"})
	assert.NoErr(t, err)
	assert.Eq(t, w.ID, flows["plan-a"].WorkItemID)
}

func TestListStageRowsIncludesArchivedRunsOfFinishedStatuses(t *testing.T) {
	s := openTest(t)
	w := stageItem(t, s)
	startStage(t, s, w.ID)
	finishStage(t, s, w.ID)
	_, err := s.StartWorkStage(WorkStage{WorkItemID: w.ID, Template: "small", Steps: []string{"doing"}}, "human:a")
	assert.NoErr(t, err)

	rows := func(status string) []StageListRow {
		out, err := s.ListStageRows(StageListFilter{Status: status})
		assert.NoErr(t, err)
		return out
	}
	assert.Eq(t, 1, len(rows(StageListOpen)))
	assert.Eq(t, 2, rows(StageListOpen)[0].Run)
	done := rows(StageDone)
	assert.Eq(t, 1, len(done))
	assert.Eq(t, 1, done[0].Run)
	assert.Eq(t, "stage item", done[0].Title)
	assert.Eq(t, 0, len(rows(StageDropped)))
	assert.Eq(t, 2, len(rows(StageListAll)))
}

func TestDeleteWorkItemRemovesTheArchivedRuns(t *testing.T) {
	s := openTest(t)
	w := stageItem(t, s)
	startStage(t, s, w.ID)
	finishStage(t, s, w.ID)
	_, err := s.StartWorkStage(WorkStage{WorkItemID: w.ID, Template: "small", Steps: []string{"doing"}}, "human:a")
	assert.NoErr(t, err)
	finishStage(t, s, w.ID)
	st := WorkDone
	_, _, err = s.UpdateWorkItem(w.ID, WorkItemPatch{Status: &st}, 0, "human:a")
	assert.NoErr(t, err)
	var n int
	assert.NoErr(t, s.db.QueryRow(`SELECT COUNT(*) FROM work_stage_runs WHERE work_item_id=?`, w.ID).Scan(&n))
	assert.Eq(t, 1, n)

	assert.NoErr(t, s.DeleteWorkItem(w.ID, "alice"))
	for _, q := range []string{`work_stage_runs`, `work_stages`, `stage_review_rounds`, `work_journal`} {
		assert.NoErr(t, s.db.QueryRow(`SELECT COUNT(*) FROM `+q+` WHERE work_item_id=?`, w.ID).Scan(&n))
		assert.Eq(t, 0, n)
	}
}

func TestReviewRoundsCountOnAcrossRuns(t *testing.T) {
	s := openTest(t)
	w := stageItem(t, s)
	startStage(t, s, w.ID)
	r1, err := s.RecordReviewRound(w.ID, nil)
	assert.NoErr(t, err)
	assert.Eq(t, 1, r1.Round)
	assert.Eq(t, 1, r1.Run)
	finishStage(t, s, w.ID)
	_, ok, err := s.LatestReviewRound(w.ID)
	assert.NoErr(t, err)
	assert.True(t, ok) // the finished run's own latest round
	_, err = s.StartWorkStage(WorkStage{WorkItemID: w.ID, Template: "feature", Steps: []string{"design", "review"}}, "human:a")
	assert.NoErr(t, err)
	_, ok, err = s.LatestReviewRound(w.ID)
	assert.NoErr(t, err)
	assert.False(t, ok) // run 2 has not entered review
	r2, err := s.RecordReviewRound(w.ID, nil)
	assert.NoErr(t, err)
	assert.Eq(t, 2, r2.Round)
	assert.Eq(t, 2, r2.Run)
	latest, ok, err := s.LatestReviewRound(w.ID)
	assert.NoErr(t, err)
	assert.True(t, ok)
	assert.Eq(t, 2, latest.Round)
}

// A database written before runs existed: the flow row is run 1, its journal lines (stamped 0)
// read as run 1's, and starting the flow again archives it as run 1.
func TestStageRunsOnADatabaseFromBeforeRuns(t *testing.T) {
	ddl, err := os.ReadFile(filepath.Join("testdata", "schema-v0.229.0.sql"))
	assert.NoErr(t, err)
	path := filepath.Join(t.TempDir(), "gofer.db")
	raw, err := sql.Open("sqlite", path)
	assert.NoErr(t, err)
	_, err = raw.Exec(string(ddl))
	assert.NoErr(t, err)
	for _, q := range []string{
		`INSERT INTO work_items(id, title, status, created_at, updated_at, last_activity_at) VALUES ('w-old', 'old', 'active', 1, 1, 1)`,
		`INSERT INTO work_stages(work_item_id, template, steps_json, step, status, created_at, updated_at, rev) VALUES ('w-old', 'small', '["doing","verify"]', 1, 'done', 5, 6, 3)`,
		`INSERT INTO work_journal(work_item_id, kind, text, by, at, level) VALUES ('w-old', 'stage', 'stage start: small [doing > verify] at doing', 'human:a', 5, 'milestone')`,
		`INSERT INTO work_journal(work_item_id, kind, text, by, at, level) VALUES ('w-old', 'stage', 'stage step: doing > verify (gate passed)', 'human:a', 6, 'milestone')`,
		`INSERT INTO work_links(work_item_id, kind, ref, created_at) VALUES ('w-old', 'plan', 'plan-old', 5)`,
	} {
		_, err = raw.Exec(q)
		assert.NoErr(t, err)
	}
	assert.NoErr(t, raw.Close())

	s, err := Open(path)
	assert.NoErr(t, err)
	t.Cleanup(func() { _ = s.Close() })
	ws, ok, err := s.GetWorkStage("w-old")
	assert.NoErr(t, err)
	assert.True(t, ok)
	assert.Eq(t, 1, ws.Run)
	lines, err := s.StageHistoryLines("w-old", 1)
	assert.NoErr(t, err)
	assert.Eq(t, 2, len(lines))
	assert.Eq(t, "", lines[0].Data) // no event: the reader falls back to the text
	lines, err = s.StageHistoryLines("w-old", 2)
	assert.NoErr(t, err)
	assert.Eq(t, 0, len(lines))
	links, err := s.ListWorkLinksRole("w-old", "")
	assert.NoErr(t, err)
	assert.Eq(t, 1, len(links))
	assert.True(t, RunMatches(links[0].StageRun, ws.Run))

	second, err := s.StartWorkStage(WorkStage{WorkItemID: "w-old", Template: "small", Steps: []string{"doing", "verify"}}, "human:a")
	assert.NoErr(t, err)
	assert.Eq(t, 2, second.Run)
	assert.False(t, RunMatches(links[0].StageRun, second.Run))
	old, ok, err := s.GetWorkStageRun("w-old", 1)
	assert.NoErr(t, err)
	assert.True(t, ok)
	assert.Eq(t, int64(3), old.Rev)
}
