package job

import (
	"path/filepath"
	"slices"
	"sort"
	"testing"
	"time"

	"github.com/inhere/gofer/internal/jobstore"
)

// TestMessengerJobsHiddenByDefault keeps delivery bookkeeping out of ordinary
// job lists while preserving an explicit --all escape hatch for operators.
func TestMessengerJobsHiddenByDefault(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	s := newTestService(t, root)
	visible := submitAndWait(t, s, JobRequest{ProjectKey: "self", Agent: "exec", Runner: "local", Cmd: []string{"go", "version"}, Cwd: ".", TimeoutSec: 30})
	internal := submitAndWait(t, s, JobRequest{ProjectKey: "self", Agent: "exec", Runner: "local", Cmd: []string{"go", "version"}, Cwd: ".", Tags: []string{MessengerJobTag}, TimeoutSec: 30})
	list, err := s.ListJobs(ListOpts{})
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].ID != visible.ID {
		t.Fatalf("default list=%+v, want only visible job %s", list, visible.ID)
	}
	all, err := s.ListJobs(ListOpts{All: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 2 {
		t.Fatalf("--all list=%+v, want visible and messenger job %s", all, internal.ID)
	}
}

// TestListJobsMergedAndSorted runs one done + one failed job, then asserts
// ListJobs returns both, sorted by started_at desc, with the expected fields.
func TestListJobsMergedAndSorted(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	s := newTestService(t, root)

	done := submitAndWait(t, s, JobRequest{
		ProjectKey: "self", Agent: "exec", Runner: "local",
		Cmd: []string{"go", "version"}, Cwd: ".", TimeoutSec: 30,
	})
	if done.Status != StatusDone {
		t.Fatalf("setup: expected done, got %s", done.Status)
	}
	failed := submitAndWait(t, s, JobRequest{
		ProjectKey: "self", Agent: "exec", Runner: "local",
		Cmd: []string{"sh", "-c", "exit 3"}, Cwd: ".", TimeoutSec: 30,
	})
	if failed.Status != StatusFailed || failed.ExitCode != 3 {
		t.Fatalf("setup: expected failed exit 3, got %s/%d", failed.Status, failed.ExitCode)
	}

	list, err := s.ListJobs(ListOpts{})
	if err != nil {
		t.Fatalf("ListJobs: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("expected 2 jobs, got %d: %+v", len(list), list)
	}
	// Sorted by started_at desc, then id desc. started_at is wall-clock seconds
	// so the two may share a second; assert the order is at least deterministic
	// (non-increasing started_at).
	if list[0].StartedAt < list[1].StartedAt {
		t.Fatalf("not sorted by started_at desc: %d before %d", list[0].StartedAt, list[1].StartedAt)
	}

	byID := map[string]JobResult{}
	for _, r := range list {
		byID[r.ID] = r
		if r.ProjectKey != "self" || r.Agent != "exec" {
			t.Fatalf("unexpected fields: %+v", r)
		}
	}
	if got := byID[done.ID]; got.Status != StatusDone || got.ExitCode != 0 {
		t.Fatalf("done job mismatch: %+v", got)
	}
	if got := byID[failed.ID]; got.Status != StatusFailed || got.ExitCode != 3 {
		t.Fatalf("failed job mismatch: %+v", got)
	}
}

func TestJobListAgentFilterIncludesResumeCarriers(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	s := newResumeRunnableService(t, root, "codex")
	source := submitSourceCancel(t, s, JobRequest{
		ProjectKey: "self", Agent: "codex", Runner: "local",
		Prompt: "first", Cwd: ".", TimeoutSec: 30, SessionID: "sess-codex",
	})
	carrier, err := s.ResumeJob(source.ID, "again", "", "caller")
	if err != nil {
		t.Fatal(err)
	}
	carrier, _ = s.Wait(carrier.ID)

	byCodex, err := s.ListJobs(ListOpts{Agent: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	if len(byCodex) != 2 {
		t.Fatalf("agent=codex returned %d jobs, want source and carrier: %+v", len(byCodex), byCodex)
	}
	byExec, err := s.ListJobs(ListOpts{Agent: "exec"})
	if err != nil {
		t.Fatal(err)
	}
	if len(byExec) != 1 || byExec[0].ID != carrier.ID {
		t.Fatalf("agent=exec returned %+v, want carrier %s", byExec, carrier.ID)
	}
	rows, err := s.meta.ListJobs(jobstore.ListQuery{Agent: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("persisted agent=codex returned %d jobs, want source and carrier", len(rows))
	}
}

// TestListJobsFilters covers status, project and limit filtering.
func TestListJobsFilters(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	s := newTestService(t, root)

	done := submitAndWait(t, s, JobRequest{
		ProjectKey: "self", Agent: "exec", Runner: "local",
		Cmd: []string{"go", "version"}, Cwd: ".", TimeoutSec: 30,
	})
	failed := submitAndWait(t, s, JobRequest{
		ProjectKey: "self", Agent: "exec", Runner: "local",
		Cmd: []string{"sh", "-c", "exit 3"}, Cwd: ".", TimeoutSec: 30,
	})
	_ = failed

	// status=done -> only the done job.
	onlyDone, err := s.ListJobs(ListOpts{Status: StatusDone})
	if err != nil {
		t.Fatalf("ListJobs(status): %v", err)
	}
	if len(onlyDone) != 1 || onlyDone[0].ID != done.ID {
		t.Fatalf("status=done filter wrong: %+v", onlyDone)
	}

	// project=self -> both (only project in the test cfg with jobs).
	proj, err := s.ListJobs(ListOpts{Project: "self"})
	if err != nil {
		t.Fatalf("ListJobs(project): %v", err)
	}
	if len(proj) != 2 {
		t.Fatalf("project=self expected 2, got %d", len(proj))
	}

	// unknown project -> empty (non-nil) slice, no error.
	none, err := s.ListJobs(ListOpts{Project: "ghost"})
	if err != nil {
		t.Fatalf("ListJobs(ghost): %v", err)
	}
	if none == nil || len(none) != 0 {
		t.Fatalf("unknown project should yield empty non-nil slice, got %+v (nil=%v)", none, none == nil)
	}

	// limit=1 -> truncated to 1.
	limited, err := s.ListJobs(ListOpts{Limit: 1})
	if err != nil {
		t.Fatalf("ListJobs(limit): %v", err)
	}
	if len(limited) != 1 {
		t.Fatalf("limit=1 expected 1, got %d", len(limited))
	}
}

// TestListJobsProjectsFilter proves the multi-project restriction (a caller ceiling
// that bounds several projects, 7798 第二期) is pushed into the store query: a
// ListOpts.Projects list keeps only the listed projects and leaves the single Project
// path as it was.
func TestListJobsProjectsFilter(t *testing.T) {
	t.Parallel()
	s := newTestService(t, t.TempDir())

	for i := 0; i < 2; i++ {
		submitAndWait(t, s, JobRequest{
			ProjectKey: "self", Agent: "exec", Runner: "local",
			Cmd: []string{"go", "version"}, Cwd: ".", TimeoutSec: 30,
		})
	}

	inScope, err := s.ListJobs(ListOpts{Projects: []string{"self"}})
	if err != nil {
		t.Fatalf("ListJobs(projects=[self]): %v", err)
	}
	if len(inScope) != 2 {
		t.Fatalf("projects=[self] expected 2, got %d", len(inScope))
	}

	outOfScope, err := s.ListJobs(ListOpts{Projects: []string{"ghost"}})
	if err != nil {
		t.Fatalf("ListJobs(projects=[ghost]): %v", err)
	}
	if len(outOfScope) != 0 {
		t.Fatalf("projects=[ghost] expected 0, got %d", len(outOfScope))
	}
}

// TestListJobsSessionFilter proves the P3 ListOpts.Session filter flows through
// ListOpts -> jobstore.ListQuery -> WHERE session_id=? : stamp the two finished
// jobs with distinct session_ids (re-upsert their DB records), then a session
// query returns only the matching job.
func TestListJobsSessionFilter(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	s := newTestService(t, root)

	j1 := submitAndWait(t, s, JobRequest{
		ProjectKey: "self", Agent: "exec", Runner: "local",
		Cmd: []string{"go", "version"}, Cwd: ".", TimeoutSec: 30,
	})
	j2 := submitAndWait(t, s, JobRequest{
		ProjectKey: "self", Agent: "exec", Runner: "local",
		Cmd: []string{"go", "version"}, Cwd: ".", TimeoutSec: 30,
	})

	// Stamp distinct session_ids onto the persisted records (the exec agent does
	// not produce one; we seed it to exercise the filter end-to-end).
	r1, ok := s.Get(j1.ID)
	if !ok {
		t.Fatalf("Get(%s) not found", j1.ID)
	}
	r1.SessionID = "sess-one"
	if err := s.Meta().UpsertJob(toRecord(r1)); err != nil {
		t.Fatalf("upsert j1: %v", err)
	}
	r2, _ := s.Get(j2.ID)
	r2.SessionID = "sess-two"
	if err := s.Meta().UpsertJob(toRecord(r2)); err != nil {
		t.Fatalf("upsert j2: %v", err)
	}

	// session=sess-one -> only j1.
	one, err := s.ListJobs(ListOpts{Session: "sess-one"})
	if err != nil {
		t.Fatalf("ListJobs(session): %v", err)
	}
	if len(one) != 1 || one[0].ID != j1.ID {
		t.Fatalf("session=sess-one expected only j1, got %+v", one)
	}
	if one[0].SessionID != "sess-one" {
		t.Fatalf("expected session_id echoed, got %q", one[0].SessionID)
	}

	// session=sess-two -> only j2.
	two, err := s.ListJobs(ListOpts{Session: "sess-two"})
	if err != nil {
		t.Fatalf("ListJobs(session): %v", err)
	}
	if len(two) != 1 || two[0].ID != j2.ID {
		t.Fatalf("session=sess-two expected only j2, got %+v", two)
	}

	// unknown session -> none.
	none, err := s.ListJobs(ListOpts{Session: "sess-none"})
	if err != nil {
		t.Fatalf("ListJobs(session none): %v", err)
	}
	if len(none) != 0 {
		t.Fatalf("unknown session expected 0, got %d", len(none))
	}
}

func TestListJobsPlanFilterDBAndLiveOverlay(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	s := newTestService(t, root)

	final := submitAndWait(t, s, JobRequest{
		ProjectKey: "self", Agent: "exec", Runner: "local",
		PlanID: "plan-db", Cmd: []string{"go", "version"}, Cwd: ".", TimeoutSec: 30,
	})
	if final.PlanID != "plan-db" {
		t.Fatalf("final PlanID = %q, want plan-db", final.PlanID)
	}
	if e := s.entry(final.ID); e != nil {
		t.Fatalf("setup: expected terminal job evicted")
	}
	got, ok := s.Get(final.ID)
	if !ok {
		t.Fatalf("Get(%s) not found", final.ID)
	}
	if got.PlanID != "plan-db" {
		t.Fatalf("Get PlanID = %q, want plan-db", got.PlanID)
	}

	dbOnly, err := s.ListJobs(ListOpts{Plan: "plan-db"})
	if err != nil {
		t.Fatalf("ListJobs(plan-db): %v", err)
	}
	if len(dbOnly) != 1 || dbOnly[0].ID != final.ID || dbOnly[0].PlanID != "plan-db" {
		t.Fatalf("plan-db list wrong: %+v", dbOnly)
	}

	live, err := s.Submit(JobRequest{
		ProjectKey: "self", Agent: "exec", Runner: "local",
		PlanID: "plan-live", Cmd: []string{"sleep", "2"}, Cwd: ".", TimeoutSec: 30,
	})
	if err != nil {
		t.Fatalf("Submit live: %v", err)
	}
	t.Cleanup(func() {
		_ = s.Cancel(live.ID)
		_, _ = s.Wait(live.ID)
	})
	waitForStatus(t, s, live.ID, StatusRunning, 2*time.Second)

	other, err := s.ListJobs(ListOpts{Plan: "plan-other"})
	if err != nil {
		t.Fatalf("ListJobs(plan-other): %v", err)
	}
	for _, j := range other {
		if j.ID == live.ID {
			t.Fatalf("live job leaked through unrelated plan filter: %+v", other)
		}
	}
	liveOnly, err := s.ListJobs(ListOpts{Plan: "plan-live"})
	if err != nil {
		t.Fatalf("ListJobs(plan-live): %v", err)
	}
	if len(liveOnly) != 1 || liveOnly[0].ID != live.ID || liveOnly[0].PlanID != "plan-live" {
		t.Fatalf("plan-live list wrong: %+v", liveOnly)
	}
}

func TestSourceJobIDSubmitRoundTripAndFilterDBAndLiveOverlay(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	s := newTestService(t, root)

	final := submitAndWait(t, s, JobRequest{
		ProjectKey: "self", Agent: "exec", Runner: "local",
		SourceJobID: "job-src-db", Cmd: []string{"go", "version"}, Cwd: ".", TimeoutSec: 30,
	})
	if final.SourceJobID != "job-src-db" {
		t.Fatalf("final SourceJobID = %q, want job-src-db", final.SourceJobID)
	}
	if e := s.entry(final.ID); e != nil {
		t.Fatalf("setup: expected terminal job evicted")
	}
	got, ok := s.Get(final.ID)
	if !ok {
		t.Fatalf("Get(%s) not found", final.ID)
	}
	if got.SourceJobID != "job-src-db" {
		t.Fatalf("Get SourceJobID = %q, want job-src-db", got.SourceJobID)
	}

	dbOnly, err := s.ListJobs(ListOpts{SourceJob: "job-src-db"})
	if err != nil {
		t.Fatalf("ListJobs(source db): %v", err)
	}
	if len(dbOnly) != 1 || dbOnly[0].ID != final.ID || dbOnly[0].SourceJobID != "job-src-db" {
		t.Fatalf("source db list wrong: %+v", dbOnly)
	}

	live, err := s.Submit(JobRequest{
		ProjectKey: "self", Agent: "exec", Runner: "local",
		SourceJobID: "job-src-live", Cmd: []string{"sleep", "2"}, Cwd: ".", TimeoutSec: 30,
	})
	if err != nil {
		t.Fatalf("Submit live: %v", err)
	}
	t.Cleanup(func() {
		_ = s.Cancel(live.ID)
		_, _ = s.Wait(live.ID)
	})
	waitForStatus(t, s, live.ID, StatusRunning, 2*time.Second)

	other, err := s.ListJobs(ListOpts{SourceJob: "job-src-other"})
	if err != nil {
		t.Fatalf("ListJobs(source other): %v", err)
	}
	for _, j := range other {
		if j.ID == live.ID {
			t.Fatalf("live job leaked through unrelated source_job filter: %+v", other)
		}
	}
	liveOnly, err := s.ListJobs(ListOpts{SourceJob: "job-src-live"})
	if err != nil {
		t.Fatalf("ListJobs(source live): %v", err)
	}
	if len(liveOnly) != 1 || liveOnly[0].ID != live.ID || liveOnly[0].SourceJobID != "job-src-live" {
		t.Fatalf("source live list wrong: %+v", liveOnly)
	}
}

// TestInteractiveRoundTripsThroughDB proves WEB-03 interactive survives Submit →
// persist → Get/ListJobs on the DB read path after terminal eviction.
func TestInteractiveRoundTripsThroughDB(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	s := newWorkerTestService(t, root, &stubWorkerRunner{})
	pty := &recordingRunner{name: builtinPtyRunner}
	s.runners[builtinPtyRunner] = pty

	final := submitAndWait(t, s, JobRequest{
		ProjectKey: "self", Agent: "term", Runner: "local",
		Interactive: true, Cols: 120, Rows: 40,
		Prompt: "hi", Cwd: ".", TimeoutSec: 30,
	})
	if final.Status != StatusDone {
		t.Fatalf("setup: expected done, got %s", final.Status)
	}
	if e := s.entry(final.ID); e != nil {
		t.Fatalf("setup: expected job evicted after terminal")
	}

	got, ok := s.Get(final.ID)
	if !ok {
		t.Fatalf("Get(%s) not found", final.ID)
	}
	if !got.Interactive {
		t.Fatalf("Get: interactive did not round-trip")
	}

	plain := submitAndWait(t, s, JobRequest{
		ProjectKey: "self", Agent: "exec", Runner: "local",
		Cmd: []string{"go", "version"}, Cwd: ".", TimeoutSec: 30,
	})
	gotPlain, ok := s.Get(plain.ID)
	if !ok {
		t.Fatalf("Get(%s) not found", plain.ID)
	}
	if gotPlain.Interactive {
		t.Fatalf("Get: non-interactive job returned interactive=true")
	}

	list, err := s.ListJobs(ListOpts{})
	if err != nil {
		t.Fatalf("ListJobs: %v", err)
	}
	byID := map[string]JobResult{}
	for _, j := range list {
		byID[j.ID] = j
	}
	if !byID[final.ID].Interactive {
		t.Fatalf("ListJobs: interactive job did not round-trip")
	}
	if byID[plain.ID].Interactive {
		t.Fatalf("ListJobs: non-interactive job returned interactive=true")
	}
}

// TestListJobsRestartRecoversFromIndex runs jobs on serviceA (which upserts them
// into the metadata db), then a fresh serviceB built over the SAME db file
// (empty in-memory map) must still list the historical jobs from the DB.
func TestListJobsRestartRecoversFromIndex(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dbPath := filepath.Join(root, "gofer.db")
	serviceA := newTestServiceWithDB(t, root, dbPath)

	a1 := submitAndWait(t, serviceA, JobRequest{
		ProjectKey: "self", Agent: "exec", Runner: "local",
		Cmd: []string{"go", "version"}, Cwd: ".", TimeoutSec: 30,
	})
	a2 := submitAndWait(t, serviceA, JobRequest{
		ProjectKey: "self", Agent: "exec", Runner: "local",
		Cmd: []string{"go", "version"}, Cwd: ".", TimeoutSec: 30,
	})
	if a1.Status != StatusDone || a2.Status != StatusDone {
		t.Fatalf("setup: both should be done, got %s/%s", a1.Status, a2.Status)
	}

	// Fresh service over the same db file -> empty in-memory jobs map.
	serviceB := newTestServiceWithDB(t, root, dbPath)
	if len(serviceB.jobs) != 0 {
		t.Fatalf("serviceB should start with no in-memory jobs")
	}

	list, err := serviceB.ListJobs(ListOpts{})
	if err != nil {
		t.Fatalf("serviceB.ListJobs: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("serviceB should recover 2 jobs from index, got %d", len(list))
	}
	for _, r := range list {
		if r.Status != StatusDone {
			t.Fatalf("recovered job should be terminal (done), got %s for %s", r.Status, r.ID)
		}
	}
}

// holdListIDs lists jobs under a hold filter and returns the sorted ids.
func holdListIDs(t *testing.T, s *Service, hold string) []string {
	t.Helper()
	list, err := s.ListJobs(ListOpts{Hold: hold})
	if err != nil {
		t.Fatalf("ListJobs(hold=%q): %v", hold, err)
	}
	ids := make([]string, 0, len(list))
	for _, j := range list {
		ids = append(ids, j.ID)
	}
	sort.Strings(ids)
	return ids
}

// TestListJobsHoldFilterMergesMemoryOverDB: the filter runs on the merged rows, so a
// DB row that is still awaiting while memory already holds the decision is decided,
// not pending; a running plain job and an update park never match.
func TestListJobsHoldFilterMergesMemoryOverDB(t *testing.T) {
	t.Parallel()
	s := newTestService(t, t.TempDir())
	base := func(id string, at int64) JobResult {
		return JobResult{ID: id, ProjectKey: "self", Agent: "exec", Runner: "local", Cwd: ".", ResultDir: t.TempDir(), StartedAt: at}
	}
	pending := base("hold-pending", 100)
	pending.Status = StatusAwaitingApproval
	pending.Hold = &HoldState{Reason: "push"}
	stale := base("hold-stale", 101)
	stale.Status = StatusAwaitingApproval
	stale.Hold = &HoldState{Reason: "push"}
	decided := base("hold-decided", 102)
	decided.Status = StatusCancelled
	decided.Hold = &HoldState{Decision: "rejected"}
	park := base("hold-park", 103)
	park.Status = StatusAwaitingApproval
	park.Hold = &HoldState{Kind: HoldKindUpdate}
	for _, r := range []JobResult{pending, stale, decided, park} {
		if err := s.persist(r); err != nil {
			t.Fatal(err)
		}
	}

	// Memory: hold-stale was approved and is running; a plain job is running.
	approved := stale
	approved.Status = StatusRunning
	approved.Hold = &HoldState{Reason: "push", Decision: "approved"}
	plain := base("plain-running", 104)
	plain.Status = StatusRunning
	s.mu.Lock()
	s.jobs[approved.ID] = &jobEntry{result: approved, done: make(chan struct{})}
	s.jobs[plain.ID] = &jobEntry{result: plain, done: make(chan struct{})}
	s.mu.Unlock()

	if got := holdListIDs(t, s, jobstore.HoldFilterPending); !slices.Equal(got, []string{"hold-pending"}) {
		t.Fatalf("pending = %v, want [hold-pending]", got)
	}
	if got := holdListIDs(t, s, jobstore.HoldFilterDecided); !slices.Equal(got, []string{"hold-decided", "hold-stale"}) {
		t.Fatalf("decided = %v, want [hold-decided hold-stale]", got)
	}
	if got := holdListIDs(t, s, jobstore.HoldFilterAny); !slices.Equal(got, []string{"hold-decided", "hold-pending", "hold-stale"}) {
		t.Fatalf("any = %v", got)
	}
	if got := holdListIDs(t, s, ""); len(got) != 5 {
		t.Fatalf("no filter = %v, want 5 rows", got)
	}
}
