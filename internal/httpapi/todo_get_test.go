package httpapi

import (
	"net/http"
	"testing"
)

// GET /v1/todos/{todo_id} is the read a web @todo-… reference needs: the item carries
// plan_id, so a reader holding only the todo id can find the plan it belongs to. The
// project ceiling comes from the route declaration (Resource("todo")), so an item of a
// foreign project must answer exactly like a missing one.
func TestTodoGetAPI(t *testing.T) {
	t.Parallel()
	s := newTestServer(t, testToken, false)
	resp := do(t, s, http.MethodPost, "/v1/plans", testToken, map[string]string{"plan_id": "plan-todo-get"})
	decode(t, resp, &struct{}{})
	resp = do(t, s, http.MethodPost, "/v1/plans/plan-todo-get/todos", testToken, map[string]any{
		"title": "an item", "status": "pending",
	})
	var added struct {
		TodoID string `json:"todo_id"`
	}
	decode(t, resp, &added)
	if added.TodoID == "" {
		t.Fatalf("add todo returned no id")
	}

	resp = do(t, s, http.MethodGet, "/v1/todos/"+added.TodoID, testToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("get todo status=%d, want 200", resp.StatusCode)
	}
	var got struct {
		TodoID string `json:"todo_id"`
		PlanID string `json:"plan_id"`
		Title  string `json:"title"`
		Status string `json:"status"`
	}
	decode(t, resp, &got)
	if got.TodoID != added.TodoID || got.PlanID != "plan-todo-get" || got.Title != "an item" || got.Status != "pending" {
		t.Fatalf("get todo = %+v, want the stored item with plan_id plan-todo-get", got)
	}

	resp = do(t, s, http.MethodGet, "/v1/todos/todo-does-not-exist", testToken, nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("missing todo status=%d, want 404", resp.StatusCode)
	}
}

// TestTodoGetScopeAPI: a caller limited to p1 reads p2's item as the generic 404 the
// ceiling answers for every out-of-scope record — the item's own fields never appear.
func TestTodoGetScopeAPI(t *testing.T) {
	t.Parallel()
	s := newCeilingServer(t)
	_ = seedCeilingWorld(t, s, "p1")
	out := seedCeilingWorld(t, s, "p2")
	grantAll(s)

	status, body := ceilReq(t, s, ceilTokLim, http.MethodGet, "/v1/todos/"+out.todoID, nil)
	if status != http.StatusNotFound {
		t.Fatalf("foreign todo status=%d (%s), want 404", status, body)
	}
	if got := notFoundShape(t, body)["error"]; got != "not found" {
		t.Fatalf("foreign todo answers %q, want the generic 404 shape", body)
	}

	// The same id is readable without a ceiling: the 404 above is the ceiling, not absence.
	status, body = ceilReq(t, s, ceilTokPlain, http.MethodGet, "/v1/todos/"+out.todoID, nil)
	if status != http.StatusOK {
		t.Fatalf("unrestricted read of the same item status=%d (%s), want 200", status, body)
	}
}
