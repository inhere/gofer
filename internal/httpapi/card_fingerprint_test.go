package httpapi

import (
	"net/http"
	"testing"

	"github.com/inhere/gofer/internal/jobstore"
)

type staleBody struct {
	Code   string         `json:"code"`
	Params map[string]any `json:"params"`
}

func expectStale(t *testing.T, s *Server, method, path string, body map[string]any) staleBody {
	t.Helper()
	resp := do(t, s, method, path, testToken, body)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("%s %s = %d, want 409", method, path, resp.StatusCode)
	}
	var out staleBody
	decode(t, resp, &out)
	if out.Code != "stale_card" {
		t.Fatalf("code = %q, want stale_card", out.Code)
	}
	return out
}

// The flow routes take an optional `expect`: the view's fingerprint executes, an old one is a
// 409 stale_card that describes the flow now and writes nothing, none keeps the old behaviour.
func TestStageActionsCheckTheCardFingerprint(t *testing.T) {
	t.Parallel()
	s := newTestServer(t, testToken, false)
	var v struct {
		stageViewBody
		Fingerprint string `json:"fingerprint"`
	}
	stageCall(t, s, http.MethodPost, "/v1/work-items/stage", map[string]any{"issue": "gofer-fp", "template": "small", "project": "self", "title": "fp"}, http.StatusCreated, &v)
	base := "/v1/work-items/" + v.WorkItemID + "/stage"
	old := v.Fingerprint
	if old == "" {
		t.Fatal("the stage view has no fingerprint")
	}
	stageCall(t, s, http.MethodPost, base+"/blocked", map[string]any{"reason": "wait"}, http.StatusOK, &v)
	if v.Fingerprint == old {
		t.Fatal("blocking did not change the fingerprint")
	}

	for _, act := range []string{"done", "approve", "back", "drop"} {
		got := expectStale(t, s, http.MethodPost, base+"/"+act, map[string]any{"expect": old, "reason": "r"})
		if got.Params["fingerprint"] != v.Fingerprint || got.Params["status"] != "blocked" {
			t.Fatalf("%s: params = %v, want the flow now (%s, blocked)", act, got.Params, v.Fingerprint)
		}
	}
	var now stageViewBody
	stageCall(t, s, http.MethodGet, base, nil, http.StatusOK, &now)
	if now.Status != "blocked" || now.Step != "doing" {
		t.Fatalf("a refused action moved the flow: %+v", now)
	}

	var res stageResultBody
	stageCall(t, s, http.MethodPost, base+"/done", map[string]any{"expect": v.Fingerprint}, http.StatusOK, &res)
	if !res.Advanced || res.Stage.Step != "verify" {
		t.Fatalf("done with the current fingerprint = %+v", res)
	}
	// No expect: the CLI path is unchanged.
	stageCall(t, s, http.MethodPost, base+"/drop", map[string]any{}, http.StatusOK, nil)
}

// PATCH /v1/todos/{id} with `expect` is refused once the todo moved (status, job, update time).
func TestTodoPatchChecksTheCardFingerprint(t *testing.T) {
	t.Parallel()
	s := newTestServer(t, testToken, false)
	meta := s.jobs.Meta()
	if err := meta.InsertPlan(jobstorePlan("plan-fp")); err != nil {
		t.Fatal(err)
	}
	if err := meta.InsertTodo(jobstore.PlanTodo{TodoID: "t-fp", PlanID: "plan-fp", Title: "x", Status: jobstore.TodoDoing, JobID: "j-1"}); err != nil {
		t.Fatal(err)
	}
	cur, _, _ := meta.GetTodo("t-fp")
	fp := jobstore.TodoFingerprint(cur)

	// Another writer moves the todo first.
	if _, err := meta.UpdateTodoStatus("t-fp", jobstore.TodoReady, nil); err != nil {
		t.Fatal(err)
	}
	got := expectStale(t, s, http.MethodPatch, "/v1/todos/t-fp", map[string]any{"status": "done", "expect": fp})
	if got.Params["status"] != jobstore.TodoReady {
		t.Fatalf("params = %v, want status ready", got.Params)
	}
	after, _, _ := meta.GetTodo("t-fp")
	if after.Status != jobstore.TodoReady {
		t.Fatalf("a refused patch wrote: %+v", after)
	}

	stageCall(t, s, http.MethodPatch, "/v1/todos/t-fp", map[string]any{"status": "done", "expect": jobstore.TodoFingerprint(after)}, http.StatusOK, nil)
	if done, _, _ := meta.GetTodo("t-fp"); done.Status != jobstore.TodoDone {
		t.Fatalf("patch with the current fingerprint: %+v", done)
	}
	// No expect: unchanged behaviour.
	stageCall(t, s, http.MethodPatch, "/v1/todos/t-fp", map[string]any{"status": "skipped"}, http.StatusOK, nil)
}
