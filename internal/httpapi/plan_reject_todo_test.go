package httpapi

// plan_reject_todo_test.go is the HTTP half of 「打回改派」 (design
// docs/design/2026-12-04-handoff-reliability-design.md §R1): POST /v1/todos/{id}/reject
// sends a done or doing item back and answers with the items that took its place, and
// both write paths refuse to move an item into the terminal `revision` state themselves.

import (
	"net/http"
	"testing"

	"github.com/inhere/gofer/internal/jobstore"
)

// rejectTodoWorld creates one plan with the items given as {title, assignee, after…} and
// returns the created todo ids in the same order.
func rejectTodoWorld(t *testing.T, s *Server) (string, []string) {
	t.Helper()
	resp := do(t, s, http.MethodPost, "/v1/plans", testToken, map[string]string{
		"plan_id": "plan-reject-http", "title": "reject", "project": "self",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("create plan status=%d", resp.StatusCode)
	}
	decode(t, resp, &struct{}{})
	var ids []string
	for _, title := range []string{"first", "second"} {
		resp = do(t, s, http.MethodPost, "/v1/plans/plan-reject-http/todos", testToken, map[string]any{
			"title": title, "assignee": "reader", "status": jobstore.TodoPending,
		})
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("add todo %q status=%d (%s)", title, resp.StatusCode, bodyOf(t, resp))
		}
		var created struct {
			TodoID string `json:"todo_id"`
		}
		decode(t, resp, &created)
		ids = append(ids, created.TodoID)
	}
	return "plan-reject-http", ids
}

// bodyOf reads a response body as a string (for failure messages).
func bodyOf(t *testing.T, resp *http.Response) string {
	t.Helper()
	defer resp.Body.Close()
	b := make([]byte, 4096)
	n, _ := resp.Body.Read(b)
	return string(b[:n])
}

// TestRejectTodoEndpoint: a done item is sent back with two replacements, the response
// names them, and the original reads back as `revision` (its job and note kept).
func TestRejectTodoEndpoint(t *testing.T) {
	t.Parallel()
	s := newTodoDispatchServer(t)
	_, ids := rejectTodoWorld(t, s)
	resp := do(t, s, http.MethodPatch, "/v1/todos/"+ids[0], testToken, map[string]string{
		"status": jobstore.TodoDone,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("mark done status=%d", resp.StatusCode)
	}

	resp = do(t, s, http.MethodPost, "/v1/todos/"+ids[0]+"/reject", testToken, map[string]any{
		"note": "tests missing",
		"replaces": []map[string]string{
			{"title": "add tests"}, {"title": "add the missing case", "model": "m2"},
		},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("reject status=%d body=%s", resp.StatusCode, bodyOf(t, resp))
	}
	var out struct {
		PlanID     string   `json:"plan_id"`
		TodoID     string   `json:"todo_id"`
		NewIDs     []string `json:"new_ids"`
		Successors []string `json:"successors"`
	}
	decode(t, resp, &out)
	if out.PlanID != "plan-reject-http" || out.TodoID != ids[0] || len(out.NewIDs) != 2 {
		t.Fatalf("reject result = %+v", out)
	}

	resp = do(t, s, http.MethodGet, "/v1/plans/plan-reject-http", testToken, nil)
	var detail planDetail
	decode(t, resp, &detail)
	byID := map[string]todoView{}
	for _, td := range detail.Todos {
		byID[td.TodoID] = td
	}
	if got := byID[ids[0]].Status; got != jobstore.TodoRevision {
		t.Fatalf("original status = %q, want revision", got)
	}
	if got := byID[out.NewIDs[1]]; got.Model != "m2" || len(got.After) != 1 || got.After[0] != out.NewIDs[0] {
		t.Fatalf("replacement chain = %+v", got)
	}
}

// TestRejectTodoEndpointRefusals: what the caller typed is a 400 (no note, an untitled
// replacement), and a successor that already started is a 409 naming nothing it may not
// know — the request is refused, nothing is rewritten.
func TestRejectTodoEndpointRefusals(t *testing.T) {
	t.Parallel()
	s := newTodoDispatchServer(t)
	_, ids := rejectTodoWorld(t, s)
	for _, id := range ids {
		resp := do(t, s, http.MethodPatch, "/v1/todos/"+id, testToken, map[string]string{
			"status": jobstore.TodoDone,
		})
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("mark done status=%d", resp.StatusCode)
		}
	}

	if resp := do(t, s, http.MethodPost, "/v1/todos/"+ids[0]+"/reject", testToken,
		map[string]any{"note": "  "}); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("empty note status=%d, want 400", resp.StatusCode)
	}
	if resp := do(t, s, http.MethodPost, "/v1/todos/"+ids[0]+"/reject", testToken,
		map[string]any{"note": "x", "replaces": []map[string]string{{"title": " "}}}); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("untitled replacement status=%d, want 400", resp.StatusCode)
	}
	// A successor that already started: rewriting it would change work under way.
	if _, err := s.jobs.Meta().UpdateTodoStatus(ids[1], jobstore.TodoDoing, nil); err != nil {
		t.Fatalf("start successor: %v", err)
	}
	// The chain needs a real dependency for "successor" to mean anything.
	chain := []string{ids[0]}
	if _, err := s.jobs.Meta().UpdateTodoPatch(ids[1], jobstore.TodoPatch{After: &chain}); err != nil {
		t.Fatal(err)
	}
	resp := do(t, s, http.MethodPost, "/v1/todos/"+ids[0]+"/reject", testToken,
		map[string]any{"note": "late"})
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("started successor status=%d, want 409 (%s)", resp.StatusCode, bodyOf(t, resp))
	}
}

// TestTodoWritesRefuseRevision: `revision` is written by reject-todo alone — creating an
// item with it, or moving one into it, is a 400 rather than a silent pending row.
func TestTodoWritesRefuseRevision(t *testing.T) {
	t.Parallel()
	s := newTodoDispatchServer(t)
	_, ids := rejectTodoWorld(t, s)

	resp := do(t, s, http.MethodPost, "/v1/plans/plan-reject-http/todos", testToken, map[string]any{
		"title": "sneaky", "status": jobstore.TodoRevision,
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("create as revision status=%d, want 400 (%s)", resp.StatusCode, bodyOf(t, resp))
	}
	resp = do(t, s, http.MethodPatch, "/v1/todos/"+ids[0], testToken, map[string]string{
		"status": jobstore.TodoRevision,
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("patch to revision status=%d, want 400 (%s)", resp.StatusCode, bodyOf(t, resp))
	}
}
