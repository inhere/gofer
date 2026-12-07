package httpapi

import (
	"net/http"
	"strconv"
	"testing"

	"github.com/inhere/gofer/internal/job"
	"github.com/inhere/gofer/internal/jobstore"
)

func TestCreateListGetPlanAndAttachJob(t *testing.T) {
	t.Parallel()
	s := newTestServer(t, testToken, false)

	resp := do(t, s, http.MethodPost, "/v1/plans", testToken, map[string]string{
		"plan_id": "plan-http", "title": "HTTP plan", "description": "desc",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("create plan status=%d, want 200", resp.StatusCode)
	}
	var created struct {
		PlanID      string `json:"plan_id"`
		Title       string `json:"title"`
		Description string `json:"description"`
		Status      string `json:"status"`
		Owner       string `json:"owner"`
	}
	decode(t, resp, &created)
	if created.PlanID != "plan-http" || created.Title != "HTTP plan" || created.Description != "desc" {
		t.Fatalf("created plan mismatch: %+v", created)
	}
	if created.Status != "open" || created.Owner != "default" {
		t.Fatalf("created status/owner mismatch: %+v", created)
	}

	resp = do(t, s, http.MethodPost, "/v1/plans", testToken, map[string]string{"title": "generated"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("create generated plan status=%d, want 200", resp.StatusCode)
	}
	var generated struct {
		PlanID string `json:"plan_id"`
	}
	decode(t, resp, &generated)
	if generated.PlanID == "" || len(generated.PlanID) < len("plan-") || generated.PlanID[:5] != "plan-" {
		t.Fatalf("generated plan id = %q, want plan-*", generated.PlanID)
	}
	// A generated plan id uses the short object shape (plan-<yymmddHHMM>-<6 hex>), so a
	// list column shows it whole; an explicit id above keeps whatever was given.
	if !shortObjectIDRe.MatchString(generated.PlanID) {
		t.Fatalf("generated plan id = %q, want plan-<10 digits>-<6 hex> (short ids)", generated.PlanID)
	}
	resp = do(t, s, http.MethodGet, "/v1/plans/"+generated.PlanID, testToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("get empty plan status=%d, want 200", resp.StatusCode)
	}
	var emptyDetail struct {
		Counts struct {
			Total   int `json:"total"`
			Queued  int `json:"queued"`
			Running int `json:"running"`
			Done    int `json:"done"`
			Failed  int `json:"failed"`
		} `json:"counts"`
		Jobs  []job.JobResult `json:"jobs"`
		Todos []struct {
			TodoID string `json:"todo_id"`
		} `json:"todos"`
	}
	decode(t, resp, &emptyDetail)
	if emptyDetail.Counts.Total != 0 || emptyDetail.Counts.Queued != 0 ||
		emptyDetail.Counts.Running != 0 || emptyDetail.Counts.Done != 0 || emptyDetail.Counts.Failed != 0 {
		t.Fatalf("empty plan counts mismatch: %+v", emptyDetail.Counts)
	}
	if emptyDetail.Todos == nil || len(emptyDetail.Todos) != 0 {
		t.Fatalf("empty plan todos should be non-nil empty array: %+v", emptyDetail.Todos)
	}

	jobID := createExec(t, s, []string{"go", "version"})
	waitDone(t, s, jobID)

	resp = do(t, s, http.MethodPost, "/v1/plans/plan-http/jobs", testToken, map[string]string{"job_id": jobID})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("attach status=%d, want 200", resp.StatusCode)
	}

	resp = do(t, s, http.MethodGet, "/v1/plans/plan-http", testToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("get plan status=%d, want 200", resp.StatusCode)
	}
	var detail struct {
		PlanID string `json:"plan_id"`
		Counts struct {
			Total   int `json:"total"`
			Queued  int `json:"queued"`
			Running int `json:"running"`
			Done    int `json:"done"`
			Failed  int `json:"failed"`
		} `json:"counts"`
		Jobs []job.JobResult `json:"jobs"`
	}
	decode(t, resp, &detail)
	if detail.PlanID != "plan-http" {
		t.Fatalf("detail plan id = %q", detail.PlanID)
	}
	if detail.Counts.Total != 1 || detail.Counts.Done != 1 || detail.Counts.Failed != 0 {
		t.Fatalf("detail counts mismatch: %+v", detail.Counts)
	}
	if len(detail.Jobs) != 1 || detail.Jobs[0].ID != jobID || detail.Jobs[0].PlanID != "plan-http" {
		t.Fatalf("detail jobs mismatch: %+v", detail.Jobs)
	}

	resp = do(t, s, http.MethodGet, "/v1/plans?status=open", testToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list plans status=%d, want 200", resp.StatusCode)
	}
	var list struct {
		Plans []struct {
			PlanID string `json:"plan_id"`
		} `json:"plans"`
	}
	decode(t, resp, &list)
	found := false
	for _, p := range list.Plans {
		if p.PlanID == "plan-http" {
			found = true
		}
	}
	if !found {
		t.Fatalf("plan-http missing from list: %+v", list.Plans)
	}
}

func TestPlanTagsCreateUpdateFilter(t *testing.T) {
	t.Parallel()
	s := newTestServer(t, testToken, false)
	create := func(id string, tags []string) {
		resp := do(t, s, http.MethodPost, "/v1/plans", testToken, map[string]any{"plan_id": id, "title": id, "tags": tags})
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("create %s status=%d", id, resp.StatusCode)
		}
		resp.Body.Close()
	}
	create("plan-tags-one", []string{"alpha", "shared"})
	create("plan-tags-two", []string{"beta", "shared"})
	resp := do(t, s, http.MethodGet, "/v1/plans?tag=alpha&tag=shared", testToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("tag filter status=%d", resp.StatusCode)
	}
	var page struct {
		Plans []struct {
			PlanID string `json:"plan_id"`
		} `json:"plans"`
	}
	decode(t, resp, &page)
	if len(page.Plans) != 1 || page.Plans[0].PlanID != "plan-tags-one" {
		t.Fatalf("tag intersection = %+v", page.Plans)
	}

	resp = do(t, s, http.MethodPatch, "/v1/plans/plan-tags-one", testToken, map[string]any{"tags": []string{"gamma", "shared"}, "untag": []string{"shared"}})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("update tags status=%d", resp.StatusCode)
	}
	var updated struct {
		Tags []string `json:"tags"`
	}
	decode(t, resp, &updated)
	if len(updated.Tags) != 1 || updated.Tags[0] != "gamma" {
		t.Fatalf("updated tags = %+v", updated.Tags)
	}
	resp = do(t, s, http.MethodGet, "/v1/plans?q=tags-one", testToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("q filter status=%d", resp.StatusCode)
	}
	decode(t, resp, &page)
	if len(page.Plans) != 1 || page.Plans[0].PlanID != "plan-tags-one" {
		t.Fatalf("q filter = %+v", page.Plans)
	}
}

func TestListPlansIncludesCounts(t *testing.T) {
	t.Parallel()
	s := newTestServer(t, testToken, false)
	for _, id := range []string{"plan-list-counts", "plan-list-empty"} {
		resp := do(t, s, http.MethodPost, "/v1/plans", testToken, map[string]string{"plan_id": id})
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("create plan %s status=%d, want 200", id, resp.StatusCode)
		}
		decode(t, resp, &struct{}{})
	}

	for _, rec := range []jobstore.JobRecord{
		{
			ID: "list-job-done", ProjectKey: "self", Agent: "exec", Runner: "local",
			Status: job.StatusDone, ResultDir: "/tmp/results/list-job-done", StartedAt: 1, UpdatedAt: 1, EndedAt: 1,
		},
		{
			ID: "list-job-failed", ProjectKey: "self", Agent: "exec", Runner: "local",
			Status: job.StatusFailed, ResultDir: "/tmp/results/list-job-failed", StartedAt: 2, UpdatedAt: 2, EndedAt: 2,
		},
	} {
		if err := s.jobs.Meta().UpsertJob(rec); err != nil {
			t.Fatalf("upsert %s: %v", rec.ID, err)
		}
		resp := do(t, s, http.MethodPost, "/v1/plans/plan-list-counts/jobs", testToken, map[string]string{"job_id": rec.ID})
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("attach %s status=%d, want 200", rec.ID, resp.StatusCode)
		}
		decode(t, resp, &struct{}{})
	}

	resp := do(t, s, http.MethodGet, "/v1/plans?status=open", testToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list plans status=%d, want 200", resp.StatusCode)
	}
	var list struct {
		Plans []struct {
			PlanID string `json:"plan_id"`
			Counts *struct {
				Total   int `json:"total"`
				Queued  int `json:"queued"`
				Running int `json:"running"`
				Done    int `json:"done"`
				Failed  int `json:"failed"`
			} `json:"counts"`
		} `json:"plans"`
	}
	decode(t, resp, &list)
	if len(list.Plans) != 2 {
		t.Fatalf("list plans len=%d, want 2: %+v", len(list.Plans), list.Plans)
	}
	found := false
	for _, p := range list.Plans {
		if p.Counts == nil {
			t.Fatalf("plan %s missing counts: %+v", p.PlanID, p)
		}
		if p.PlanID != "plan-list-counts" {
			continue
		}
		found = true
		if p.Counts.Total != 2 || p.Counts.Done != 1 || p.Counts.Failed != 1 ||
			p.Counts.Queued != 0 || p.Counts.Running != 0 {
			t.Fatalf("plan-list-counts counts mismatch: %+v", *p.Counts)
		}
	}
	if !found {
		t.Fatalf("plan-list-counts missing from list: %+v", list.Plans)
	}
}

func TestPlanAPIErrorCases(t *testing.T) {
	t.Parallel()
	s := newTestServer(t, testToken, false)

	resp := do(t, s, http.MethodGet, "/v1/plans/missing", testToken, nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown plan status=%d, want 404", resp.StatusCode)
	}

	resp = do(t, s, http.MethodPost, "/v1/plans/ghost/jobs", testToken, map[string]string{"job_id": "job-1"})
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("attach unknown plan status=%d, want 404", resp.StatusCode)
	}

	resp = do(t, s, http.MethodPost, "/v1/plans/ghost/todos", testToken, map[string]string{"title": "todo"})
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("add todo unknown plan status=%d, want 404", resp.StatusCode)
	}

	resp = do(t, s, http.MethodPost, "/v1/plans", testToken, map[string]string{"plan_id": "plan-errors"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("create status=%d, want 200", resp.StatusCode)
	}
	decode(t, resp, &struct{}{})

	resp = do(t, s, http.MethodPost, "/v1/plans/plan-errors/jobs", testToken, map[string]string{"job_id": "missing"})
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("attach unknown job status=%d, want 404", resp.StatusCode)
	}

	resp = do(t, s, http.MethodPost, "/v1/plans/plan-errors/jobs", testToken, map[string]string{})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("attach missing job_id status=%d, want 400", resp.StatusCode)
	}

	resp = do(t, s, http.MethodPost, "/v1/plans/plan-errors/todos", testToken, map[string]string{})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("add todo missing title status=%d, want 400", resp.StatusCode)
	}

	resp = do(t, s, http.MethodPatch, "/v1/todos/missing", testToken, map[string]bool{"done": true})
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("update unknown todo status=%d, want 404", resp.StatusCode)
	}
}

func TestUpdatePlanStatusAndProgress(t *testing.T) {
	t.Parallel()
	s := newTestServer(t, testToken, false)
	resp := do(t, s, http.MethodPost, "/v1/plans", testToken, map[string]string{"plan_id": "plan-patch"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("create plan status=%d, want 200", resp.StatusCode)
	}
	decode(t, resp, &struct{}{})

	progress := 7
	resp = do(t, s, http.MethodPatch, "/v1/plans/plan-patch", testToken, updatePlanReq{
		Status: jobstore.PlanArchived, Progress: &progress,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("patch plan status=%d, want 200", resp.StatusCode)
	}
	var updated struct {
		PlanID   string `json:"plan_id"`
		Status   string `json:"status"`
		Progress int    `json:"progress"`
	}
	decode(t, resp, &updated)
	if updated.PlanID != "plan-patch" || updated.Status != jobstore.PlanArchived || updated.Progress != 7 {
		t.Fatalf("updated plan mismatch: %+v", updated)
	}

	resp = do(t, s, http.MethodPatch, "/v1/plans/plan-patch", testToken, map[string]string{
		"status": jobstore.PlanDone,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("patch plan omit progress status=%d, want 200", resp.StatusCode)
	}
	decode(t, resp, &updated)
	if updated.Status != jobstore.PlanDone || updated.Progress != 7 {
		t.Fatalf("omitted progress should keep old value: %+v", updated)
	}

	resp = do(t, s, http.MethodPatch, "/v1/plans/plan-patch", testToken, map[string]string{"status": "bogus"})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("invalid status patch status=%d, want 400", resp.StatusCode)
	}

	resp = do(t, s, http.MethodPatch, "/v1/plans/missing", testToken, map[string]string{"status": jobstore.PlanArchived})
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown plan patch status=%d, want 404", resp.StatusCode)
	}
}

func TestPlanTodoAPI(t *testing.T) {
	t.Parallel()
	s := newTestServer(t, testToken, false)
	resp := do(t, s, http.MethodPost, "/v1/plans", testToken, map[string]string{"plan_id": "plan-todos"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("create plan status=%d, want 200", resp.StatusCode)
	}
	decode(t, resp, &struct{}{})

	resp = do(t, s, http.MethodPost, "/v1/plans/plan-todos/todos", testToken, map[string]any{
		"title": "plain todo", "sort": 20,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("add plain todo status=%d, want 200", resp.StatusCode)
	}
	var plain struct {
		TodoID string `json:"todo_id"`
		PlanID string `json:"plan_id"`
		JobID  string `json:"job_id"`
		Title  string `json:"title"`
		Done   bool   `json:"done"`
		Sort   int    `json:"sort"`
	}
	decode(t, resp, &plain)
	if plain.TodoID == "" || plain.PlanID != "plan-todos" || plain.JobID != "" ||
		plain.Title != "plain todo" || plain.Done || plain.Sort != 20 {
		t.Fatalf("plain todo mismatch: %+v", plain)
	}
	if !shortObjectIDRe.MatchString(plain.TodoID) || plain.TodoID[:5] != "todo-" {
		t.Fatalf("todo id = %q, want todo-<10 digits>-<6 hex> (short ids)", plain.TodoID)
	}

	resp = do(t, s, http.MethodPost, "/v1/plans/plan-todos/todos", testToken, map[string]any{
		"title": "bound todo", "job_id": "job-bound", "sort": 10,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("add bound todo status=%d, want 200", resp.StatusCode)
	}
	var bound struct {
		TodoID string `json:"todo_id"`
		JobID  string `json:"job_id"`
	}
	decode(t, resp, &bound)
	if bound.TodoID == "" || bound.JobID != "job-bound" {
		t.Fatalf("bound todo mismatch: %+v", bound)
	}

	resp = do(t, s, http.MethodPatch, "/v1/todos/"+plain.TodoID, testToken, map[string]bool{"done": true})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("set todo done status=%d, want 200", resp.StatusCode)
	}
	var updated struct {
		TodoID string `json:"todo_id"`
		Done   bool   `json:"done"`
	}
	decode(t, resp, &updated)
	if updated.TodoID != plain.TodoID || !updated.Done {
		t.Fatalf("updated todo mismatch: %+v", updated)
	}

	resp = do(t, s, http.MethodPatch, "/v1/todos/"+plain.TodoID, testToken, map[string]bool{"done": false})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("unset todo done status=%d, want 200", resp.StatusCode)
	}
	decode(t, resp, &updated)
	if updated.Done {
		t.Fatalf("updated todo done should be false: %+v", updated)
	}

	resp = do(t, s, http.MethodGet, "/v1/plans/plan-todos", testToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("get plan status=%d, want 200", resp.StatusCode)
	}
	var detail struct {
		Todos []struct {
			TodoID string `json:"todo_id"`
			JobID  string `json:"job_id"`
			Title  string `json:"title"`
			Done   bool   `json:"done"`
		} `json:"todos"`
	}
	decode(t, resp, &detail)
	if len(detail.Todos) != 2 || detail.Todos[0].TodoID != bound.TodoID || detail.Todos[1].TodoID != plain.TodoID {
		t.Fatalf("detail todos order mismatch: %+v", detail.Todos)
	}
	if detail.Todos[0].JobID != "job-bound" || detail.Todos[1].Done {
		t.Fatalf("detail todos fields mismatch: %+v", detail.Todos)
	}
}

// TestPlanShowListsTodoJobs: GET /v1/plans/{id} lists, under each todo, the jobs
// attached to it (jobs.todo_id) — newest first with status and duration — so the
// plan view can show which run carries an item without a second query per todo.
func TestPlanShowListsTodoJobs(t *testing.T) {
	t.Parallel()
	s := newTestServer(t, testToken, false)
	resp := do(t, s, http.MethodPost, "/v1/plans", testToken, map[string]string{"plan_id": "plan-todo-jobs"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("create plan status=%d, want 200", resp.StatusCode)
	}
	resp.Body.Close()

	resp = do(t, s, http.MethodPost, "/v1/plans/plan-todo-jobs/todos", testToken, map[string]any{"title": "carried"})
	var added struct {
		TodoID string `json:"todo_id"`
	}
	decode(t, resp, &added)

	// Two runs of the same item, plus one job attached to nothing.
	for _, tc := range []struct {
		id, todo string
	}{
		{"job-tj-1", added.TodoID},
		{"job-tj-2", added.TodoID},
		{"job-tj-other", ""},
	} {
		rec := jobstore.JobRecord{
			ID: tc.id, ProjectKey: "self", Agent: "exec", Runner: "local", Status: job.StatusDone,
			ResultDir: s.projects.Config().Projects["self"].HostPath, StartedAt: 100, EndedAt: 130,
			UpdatedAt: 130, TodoID: tc.todo,
		}
		if err := s.jobs.Meta().UpsertJob(rec); err != nil {
			t.Fatalf("seed job %s: %v", tc.id, err)
		}
	}

	resp = do(t, s, http.MethodGet, "/v1/plans/plan-todo-jobs", testToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("get plan status=%d, want 200", resp.StatusCode)
	}
	var detail struct {
		Todos []struct {
			TodoID string `json:"todo_id"`
			Jobs   []struct {
				ID          string `json:"id"`
				Status      string `json:"status"`
				Agent       string `json:"agent"`
				DurationSec int64  `json:"duration_sec"`
			} `json:"jobs"`
		} `json:"todos"`
	}
	decode(t, resp, &detail)
	if len(detail.Todos) != 1 {
		t.Fatalf("todos = %+v, want the one added", detail.Todos)
	}
	jobs := detail.Todos[0].Jobs
	if len(jobs) != 2 {
		t.Fatalf("todo jobs = %+v, want the 2 jobs bound to it", jobs)
	}
	if jobs[0].ID != "job-tj-2" {
		t.Fatalf("todo jobs must be newest first: %+v", jobs)
	}
	if jobs[0].Status != job.StatusDone || jobs[0].Agent != "exec" || jobs[0].DurationSec != 30 {
		t.Fatalf("todo job view mismatch: %+v", jobs[0])
	}
}

// TestPlanShowTodoJobsCarryDelivery: a todo's job that has a delivery record
// shows its delivery state and PR link in the plan view; a job without one (or
// with an undecodable record) leaves both fields out.
func TestPlanShowTodoJobsCarryDelivery(t *testing.T) {
	t.Parallel()
	s := newTestServer(t, testToken, false)
	resp := do(t, s, http.MethodPost, "/v1/plans", testToken, map[string]string{"plan_id": "plan-todo-delivery"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("create plan status=%d, want 200", resp.StatusCode)
	}
	resp.Body.Close()

	resp = do(t, s, http.MethodPost, "/v1/plans/plan-todo-delivery/todos", testToken, map[string]any{"title": "delivered"})
	var added struct {
		TodoID string `json:"todo_id"`
	}
	decode(t, resp, &added)

	for _, tc := range []struct {
		id       string
		started  int64
		delivery string
	}{
		{"job-dl-none", 100, ""},
		{"job-dl-bad", 200, "{not json"},
		{"job-dl-pr", 300, `{"mode":"pr","state":"pr_opened","pr_url":"https://example.com/o/r/pull/7","at":330}`},
	} {
		rec := jobstore.JobRecord{
			ID: tc.id, ProjectKey: "self", Agent: "exec", Runner: "local", Status: job.StatusDone,
			ResultDir: s.projects.Config().Projects["self"].HostPath, StartedAt: tc.started, EndedAt: tc.started + 30,
			UpdatedAt: tc.started + 30, TodoID: added.TodoID, DeliveryJSON: tc.delivery,
		}
		if err := s.jobs.Meta().UpsertJob(rec); err != nil {
			t.Fatalf("seed job %s: %v", tc.id, err)
		}
	}

	resp = do(t, s, http.MethodGet, "/v1/plans/plan-todo-delivery", testToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("get plan status=%d, want 200", resp.StatusCode)
	}
	var detail struct {
		Todos []struct {
			Jobs []map[string]any `json:"jobs"`
		} `json:"todos"`
	}
	decode(t, resp, &detail)
	if len(detail.Todos) != 1 || len(detail.Todos[0].Jobs) != 3 {
		t.Fatalf("todos = %+v, want one todo with 3 jobs", detail.Todos)
	}
	byID := map[string]map[string]any{}
	for _, j := range detail.Todos[0].Jobs {
		byID[j["id"].(string)] = j
	}
	pr := byID["job-dl-pr"]
	if pr["delivery_state"] != "pr_opened" || pr["pr_url"] != "https://example.com/o/r/pull/7" {
		t.Fatalf("delivered job view = %+v, want delivery_state/pr_url", pr)
	}
	for _, id := range []string{"job-dl-none", "job-dl-bad"} {
		if _, ok := byID[id]["delivery_state"]; ok {
			t.Fatalf("%s view = %+v, want no delivery_state", id, byID[id])
		}
		if _, ok := byID[id]["pr_url"]; ok {
			t.Fatalf("%s view = %+v, want no pr_url", id, byID[id])
		}
	}
}

func TestGetPlanCountsUseFullAggregateNotVisibleJobsLimit(t *testing.T) {
	t.Parallel()
	s := newTestServer(t, testToken, false)
	resp := do(t, s, http.MethodPost, "/v1/plans", testToken, map[string]string{"plan_id": "plan-many"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("create plan status=%d, want 200", resp.StatusCode)
	}
	decode(t, resp, &struct{}{})

	const total = 1005
	for i := 0; i < total; i++ {
		rec := jobstore.JobRecord{
			ID:         "many-job-" + strconv.Itoa(i),
			ProjectKey: "self",
			Agent:      "exec",
			Runner:     "local",
			Status:     job.StatusDone,
			ResultDir:  "/tmp/results/many-job-" + strconv.Itoa(i),
			StartedAt:  int64(i + 1),
			UpdatedAt:  int64(i + 1),
			EndedAt:    int64(i + 1),
			PlanID:     "plan-many",
		}
		if err := s.jobs.Meta().UpsertJob(rec); err != nil {
			t.Fatalf("upsert job %d: %v", i, err)
		}
	}

	resp = do(t, s, http.MethodGet, "/v1/plans/plan-many", testToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("get plan status=%d, want 200", resp.StatusCode)
	}
	var detail struct {
		Counts struct {
			Total int `json:"total"`
			Done  int `json:"done"`
		} `json:"counts"`
		Jobs []job.JobResult `json:"jobs"`
	}
	decode(t, resp, &detail)
	if len(detail.Jobs) != 1000 {
		t.Fatalf("visible jobs len=%d, want 1000", len(detail.Jobs))
	}
	if detail.Counts.Total != total || detail.Counts.Done != total {
		t.Fatalf("counts should be full aggregate despite jobs limit: %+v", detail.Counts)
	}
}

func TestJobListPlanQueryAndSubmitPlanID(t *testing.T) {
	t.Parallel()
	s := newTestServer(t, testToken, false)

	resp := do(t, s, http.MethodPost, "/v1/jobs", testToken, job.JobRequest{
		ProjectKey: "self", Agent: "exec", Runner: "local",
		PlanID: "plan-query", Cmd: []string{"go", "version"}, Cwd: ".", TimeoutSec: 30,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("create job status=%d, want 200", resp.StatusCode)
	}
	var created job.JobResult
	decode(t, resp, &created)
	if created.PlanID != "plan-query" {
		t.Fatalf("created PlanID = %q, want plan-query", created.PlanID)
	}
	waitDone(t, s, created.ID)

	jobs := listJobs(t, s, "?plan=plan-query")
	if len(jobs) != 1 || jobs[0].ID != created.ID || jobs[0].PlanID != "plan-query" {
		t.Fatalf("plan query jobs mismatch: %+v", jobs)
	}
	none := listJobs(t, s, "?plan=plan-other")
	if len(none) != 0 {
		t.Fatalf("plan-other expected 0, got %+v", none)
	}
}

func TestPlanTodoAppendNoteAPI(t *testing.T) {
	t.Parallel()
	s := newTestServer(t, testToken, false)
	resp := do(t, s, http.MethodPost, "/v1/plans", testToken, map[string]string{"plan_id": "plan-append"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("create plan status=%d, want 200", resp.StatusCode)
	}
	decode(t, resp, &struct{}{})
	resp = do(t, s, http.MethodPost, "/v1/plans/plan-append/todos", testToken, map[string]any{
		"title": "append me", "note": "line1",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("add todo status=%d, want 200", resp.StatusCode)
	}
	var todo struct {
		TodoID string `json:"todo_id"`
	}
	decode(t, resp, &todo)

	// append_note only: 200, newline-joined.
	resp = do(t, s, http.MethodPatch, "/v1/todos/"+todo.TodoID, testToken, map[string]any{"append_note": "line2"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("append_note status=%d, want 200", resp.StatusCode)
	}
	var updated struct {
		Note   string `json:"note"`
		Status string `json:"status"`
	}
	decode(t, resp, &updated)
	if updated.Note != "line1\nline2" {
		t.Fatalf("note after append = %q, want %q", updated.Note, "line1\nline2")
	}

	// status + append_note in one body: both applied.
	resp = do(t, s, http.MethodPatch, "/v1/todos/"+todo.TodoID, testToken, map[string]any{
		"status": "doing", "append_note": "line3",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status+append status=%d, want 200", resp.StatusCode)
	}
	decode(t, resp, &updated)
	if updated.Note != "line1\nline2\nline3" || updated.Status != "doing" {
		t.Fatalf("after status+append: %+v", updated)
	}

	// note + append_note conflict: 400.
	resp = do(t, s, http.MethodPatch, "/v1/todos/"+todo.TodoID, testToken, map[string]any{
		"note": "overwrite", "append_note": "x",
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("note+append_note status=%d, want 400", resp.StatusCode)
	}
	decode(t, resp, &struct{}{})

	// append_note on unknown todo: 404.
	resp = do(t, s, http.MethodPatch, "/v1/todos/missing", testToken, map[string]any{"append_note": "x"})
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("append unknown status=%d, want 404", resp.StatusCode)
	}
	decode(t, resp, &struct{}{})
}

// planPage mirrors the GET /v1/plans envelope: the page plus the paging facts a UI
// needs (F-d).
type planPage struct {
	Plans []struct {
		PlanID string `json:"plan_id"`
	} `json:"plans"`
	Total  int `json:"total"`
	Limit  int `json:"limit"`
	Offset int `json:"offset"`
}

// listPlanPage issues one GET /v1/plans with the given query and decodes the envelope.
func listPlanPage(t *testing.T, s *Server, query string) planPage {
	t.Helper()
	resp := do(t, s, http.MethodGet, "/v1/plans"+query, testToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/plans%s status=%d, want 200", query, resp.StatusCode)
	}
	var page planPage
	decode(t, resp, &page)
	return page
}

// TestPlansEndpointPaging pins the list endpoint's filter/paging passthrough (F-d):
// status/project/q reach the store, total is the count under the same filter, limit and
// offset are echoed (default 20, clamped to 100), and offset pages the same order.
func TestPlansEndpointPaging(t *testing.T) {
	t.Parallel()
	s := newTestServer(t, testToken, false)
	for _, spec := range []struct{ id, title, project, status string }{
		{"plan-pg-1", "alpha one", "self", "open"},
		{"plan-pg-2", "beta", "other", "open"},
		{"plan-pg-3", "alpha two", "self", "done"},
	} {
		resp := do(t, s, http.MethodPost, "/v1/plans", testToken, map[string]string{
			"plan_id": spec.id, "title": spec.title, "project": spec.project,
		})
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("create %s status=%d, want 200", spec.id, resp.StatusCode)
		}
		decode(t, resp, &struct{}{})
		if spec.status != "open" {
			resp = do(t, s, http.MethodPatch, "/v1/plans/"+spec.id, testToken, map[string]string{"status": spec.status})
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("patch %s status=%d, want 200", spec.id, resp.StatusCode)
			}
			decode(t, resp, &struct{}{})
		}
	}

	// status + project + q (id prefix) + limit + offset all travel together.
	page := listPlanPage(t, s, "?status=open&project=self&q=plan-pg&limit=1&offset=0")
	if page.Total != 1 || len(page.Plans) != 1 || page.Plans[0].PlanID != "plan-pg-1" {
		t.Fatalf("filtered page = %+v, want just plan-pg-1", page)
	}
	if page.Limit != 1 || page.Offset != 0 {
		t.Fatalf("page envelope = limit %d offset %d, want 1/0", page.Limit, page.Offset)
	}

	// q also matches a title substring, case-insensitively; total counts the filter.
	page = listPlanPage(t, s, "?q=ALPHA")
	if page.Total != 2 || len(page.Plans) != 2 {
		t.Fatalf("q=ALPHA total=%d len=%d, want 2/2", page.Total, len(page.Plans))
	}

	// offset walks the same newest-first order (both were created in this same second,
	// so the tie-break is insertion order — newest row first).
	page = listPlanPage(t, s, "?status=open&limit=1&offset=1")
	if page.Total != 2 || len(page.Plans) != 1 || page.Plans[0].PlanID != "plan-pg-1" {
		t.Fatalf("offset page = %+v, want the second open plan", page)
	}

	// An absent limit is the default 20; a huge one is clamped to the cap.
	if page := listPlanPage(t, s, ""); page.Limit != 20 || page.Total != 3 {
		t.Fatalf("default page = limit %d total %d, want 20/3", page.Limit, page.Total)
	}
	if page := listPlanPage(t, s, "?limit=5000&offset=-3"); page.Limit != 100 || page.Offset != 0 {
		t.Fatalf("clamped page = limit %d offset %d, want 100/0", page.Limit, page.Offset)
	}
}

// TestPlanTodoBudgetAPI: the todo's budget (N2 §B) round-trips through add and patch, is
// cleared by an all-zero object, and a negative limit is a 400.
func TestPlanTodoBudgetAPI(t *testing.T) {
	t.Parallel()
	s := newTestServer(t, testToken, false)
	resp := do(t, s, http.MethodPost, "/v1/plans", testToken, map[string]string{"plan_id": "plan-budget-todo"})
	decode(t, resp, &struct{}{})

	type todoOut struct {
		TodoID string `json:"todo_id"`
		Budget *struct {
			MaxTokens  int64   `json:"max_tokens"`
			MaxCostUSD float64 `json:"max_cost_usd"`
			MaxTurns   int     `json:"max_turns"`
		} `json:"budget"`
	}
	resp = do(t, s, http.MethodPost, "/v1/plans/plan-budget-todo/todos", testToken, map[string]any{
		"title": "capped", "budget": map[string]any{"max_tokens": 5000, "max_cost_usd": 1.5},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("add status=%d", resp.StatusCode)
	}
	var added todoOut
	decode(t, resp, &added)
	if added.Budget == nil || added.Budget.MaxTokens != 5000 || added.Budget.MaxCostUSD != 1.5 {
		t.Fatalf("added budget = %+v", added.Budget)
	}

	resp = do(t, s, http.MethodPatch, "/v1/todos/"+added.TodoID, testToken, map[string]any{"budget": map[string]any{"max_turns": 4}})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("patch status=%d", resp.StatusCode)
	}
	var patched todoOut
	decode(t, resp, &patched)
	if patched.Budget == nil || patched.Budget.MaxTurns != 4 || patched.Budget.MaxTokens != 0 {
		t.Fatalf("patched budget = %+v, want the patch to replace the ceiling", patched.Budget)
	}

	resp = do(t, s, http.MethodPatch, "/v1/todos/"+added.TodoID, testToken, map[string]any{"budget": map[string]any{"max_tokens": -1}})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("negative budget status=%d, want 400", resp.StatusCode)
	}
	resp = do(t, s, http.MethodPost, "/v1/plans/plan-budget-todo/todos", testToken, map[string]any{"title": "bad", "budget": map[string]any{"max_cost_usd": -2}})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("negative budget on add status=%d, want 400", resp.StatusCode)
	}
}

// TestPlanTodoAcceptanceAPI (gofer-3nxa.4): acceptance is accepted on add and PATCH,
// echoed by the todo view, and an explicit "" clears it.
func TestPlanTodoAcceptanceAPI(t *testing.T) {
	t.Parallel()
	s := newTestServer(t, testToken, false)
	resp := do(t, s, http.MethodPost, "/v1/plans", testToken, map[string]string{"plan_id": "plan-acc-todo"})
	decode(t, resp, &struct{}{})

	type todoOut struct {
		TodoID     string  `json:"todo_id"`
		Acceptance *string `json:"acceptance"`
	}
	resp = do(t, s, http.MethodPost, "/v1/plans/plan-acc-todo/todos", testToken, map[string]any{
		"title": "checked", "acceptance": "- builds",
	})
	var added todoOut
	decode(t, resp, &added)
	if added.Acceptance == nil || *added.Acceptance != "- builds" {
		t.Fatalf("added acceptance = %v", added.Acceptance)
	}
	resp = do(t, s, http.MethodPatch, "/v1/todos/"+added.TodoID, testToken, map[string]any{"acceptance": "- vet clean"})
	var patched todoOut
	decode(t, resp, &patched)
	if patched.Acceptance == nil || *patched.Acceptance != "- vet clean" {
		t.Fatalf("patched acceptance = %v", patched.Acceptance)
	}
	resp = do(t, s, http.MethodPatch, "/v1/todos/"+added.TodoID, testToken, map[string]any{"acceptance": ""})
	var cleared todoOut
	decode(t, resp, &cleared)
	if cleared.Acceptance != nil {
		t.Fatalf("cleared acceptance = %q, want absent", *cleared.Acceptance)
	}
}

// TestPlanTodoScopeAPI (gofer-3nxa.3): scope is accepted on add and PATCH, echoed by
// the todo view, and an explicit [] clears it.
func TestPlanTodoScopeAPI(t *testing.T) {
	t.Parallel()
	s := newTestServer(t, testToken, false)
	resp := do(t, s, http.MethodPost, "/v1/plans", testToken, map[string]string{"plan_id": "plan-scope-todo"})
	decode(t, resp, &struct{}{})

	type todoOut struct {
		TodoID string   `json:"todo_id"`
		Scope  []string `json:"scope"`
	}
	resp = do(t, s, http.MethodPost, "/v1/plans/plan-scope-todo/todos", testToken, map[string]any{
		"title": "scoped", "scope": []string{"internal/job/**"},
	})
	var added todoOut
	decode(t, resp, &added)
	if len(added.Scope) != 1 || added.Scope[0] != "internal/job/**" {
		t.Fatalf("added scope = %v", added.Scope)
	}
	resp = do(t, s, http.MethodPatch, "/v1/todos/"+added.TodoID, testToken, map[string]any{"scope": []string{}})
	var cleared todoOut
	decode(t, resp, &cleared)
	if cleared.Scope != nil {
		t.Fatalf("cleared scope = %v, want absent", cleared.Scope)
	}
}
