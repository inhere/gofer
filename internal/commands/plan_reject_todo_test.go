package commands

// plan_reject_todo_test.go covers the CLI half of 「打回改派」 (design
// docs/design/2026-12-04-handoff-reliability-design.md §R1): `plan reject-todo` sends a
// done or doing item back, --replace items are chained in the order given, and
// --assign / --model apply to every one of them.

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/inhere/gofer/internal/client"
)

// TestPlanRejectTodoFlags: the reason, the ordered replacements and the dispatch fields
// they share all ride ONE request, and a missing reason never reaches the server.
func TestPlanRejectTodoFlags(t *testing.T) {
	var gotMethod, gotPath string
	var gotBody map[string]any
	ts := isolateTodoCLI(t, func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath = r.Method, r.URL.Path
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Fatalf("decode reject body: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(client.RejectTodoResult{
			PlanID: "plan-1", TodoID: "todo-1",
			NewIDs: []string{"todo-a", "todo-b"}, Successors: []string{"todo-s"}, CancelledJob: "job-1",
		})
	})

	if code := NewApp("test").Run([]string{
		"plan", "reject-todo", "--server", ts.URL, "todo-1",
		"--note", "missing tests",
		"--replace", "add tests", "--replace", "add the missing case",
		"--assign", "suga", "--model", "m2",
	}); code != 0 {
		t.Fatalf("app.Run exit code=%d", code)
	}
	if gotMethod != http.MethodPost || gotPath != "/v1/todos/todo-1/reject" {
		t.Fatalf("unexpected request: %s %s", gotMethod, gotPath)
	}
	if gotBody["note"] != "missing tests" {
		t.Fatalf("note = %v", gotBody["note"])
	}
	replaces, ok := gotBody["replaces"].([]any)
	if !ok || len(replaces) != 2 {
		t.Fatalf("replaces = %v, want the two titles in order", gotBody["replaces"])
	}
	first, second := replaces[0].(map[string]any), replaces[1].(map[string]any)
	if first["title"] != "add tests" || second["title"] != "add the missing case" {
		t.Fatalf("replacement order = %v", replaces)
	}
	for _, r := range []map[string]any{first, second} {
		if r["assignee"] != "suga" || r["model"] != "m2" {
			t.Fatalf("replacement dispatch fields = %v", r)
		}
	}

	// No --replace: the body carries no replacements at all (the server copies the item).
}

// TestPlanRejectTodoWithoutReplace: without --replace the request carries only the reason,
// and the server copies the sent-back item into its own place.
func TestPlanRejectTodoWithoutReplace(t *testing.T) {
	var gotBody map[string]any
	ts := isolateTodoCLI(t, func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Fatalf("decode reject body: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(client.RejectTodoResult{PlanID: "plan-1", TodoID: "todo-1", NewIDs: []string{"todo-a"}})
	})
	if code := NewApp("test").Run([]string{
		"plan", "reject-todo", "--server", ts.URL, "todo-2", "--note", "redo",
	}); code != 0 {
		t.Fatalf("app.Run (no replace) exit code=%d", code)
	}
	if gotBody["note"] != "redo" || gotBody["replaces"] != nil {
		t.Fatalf("no-replace body = %v", gotBody)
	}
}

// TestPlanRejectTodoRequiresANote: the reason is refused client-side, before any request.
func TestPlanRejectTodoRequiresANote(t *testing.T) {
	var requests int
	ts := isolateTodoCLI(t, func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(client.RejectTodoResult{})
	})
	if code := NewApp("test").Run([]string{
		"plan", "reject-todo", "--server", ts.URL, "todo-1",
	}); code == 0 {
		t.Fatal("reject-todo without --note must fail")
	}
	if requests != 0 {
		t.Fatalf("requests = %d, want none", requests)
	}
}
