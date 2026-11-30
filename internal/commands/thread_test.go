package commands

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// threadStub is a minimal /v1/threads server: it answers the two read-only routes the thread
// commands call and records the query of every list request, so the tests assert what the CLI
// actually asked for.
type threadStub struct {
	threads []map[string]any
	// detail is the answer of GET /v1/threads/{id}; nil answers 404.
	detail map[string]any
	// queries records the decoded query of each GET /v1/threads.
	queries []url.Values
	// paths records every request (method and path).
	paths []string
}

func (s *threadStub) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.paths = append(s.paths, r.Method+" "+r.URL.Path)
		switch {
		case r.URL.Path == "/v1/threads":
			s.queries = append(s.queries, r.URL.Query())
			_ = json.NewEncoder(w).Encode(map[string]any{"threads": s.threads})
		case strings.HasPrefix(r.URL.Path, "/v1/threads/"):
			if s.detail == nil {
				w.WriteHeader(http.StatusNotFound)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": "thread not found"})
				return
			}
			_ = json.NewEncoder(w).Encode(s.detail)
		default:
			http.NotFound(w, r)
		}
	})
}

// threadTestStub starts the stub and points the CLI's connection flags at it.
func threadTestStub(t *testing.T, s *threadStub) {
	t.Helper()
	srv := httptest.NewServer(s.handler())
	t.Cleanup(srv.Close)
	jobConnOpts.server, jobConnOpts.token = srv.URL, "tok"
	t.Cleanup(func() { jobConnOpts.server, jobConnOpts.token = "", "" })
}

// TestThreadListPassesFilters: every filter flag reaches the query of GET /v1/threads, and the
// table shows the thread's source, key, state, owner and work item.
func TestThreadListPassesFilters(t *testing.T) {
	t.Setenv("GOFER_LANG", "en")
	stub := &threadStub{threads: []map[string]any{{
		"id": "th-0001", "source": "im-main", "external_key": "feishu:oc_1", "project_key": "p1",
		"work_item_id": "w-3f2a", "owner": "seat:desk", "state": "open", "created_at": 1700000000,
		"last_event_at": 1700000500, "dispatch_count": 2,
	}}}
	threadTestStub(t, stub)
	var code int
	out := captureOutput(t, func() {
		code = NewApp("test").Run([]string{"thread", "ls", "--project", "p1", "--owner", "seat:desk",
			"--state", "open", "--source", "im-main", "--limit", "25"})
	})
	if code != 0 {
		t.Fatalf("ls exit=%d out=%s", code, out)
	}
	if len(stub.queries) != 1 {
		t.Fatalf("queries = %+v", stub.queries)
	}
	q := stub.queries[0]
	for k, want := range map[string]string{"project": "p1", "owner": "seat:desk", "state": "open", "source": "im-main", "limit": "25"} {
		if got := q.Get(k); got != want {
			t.Errorf("query %s = %q, want %q", k, got, want)
		}
	}
	for _, want := range []string{"th-0001", "im-main", "feishu:oc_1", "open", "seat:desk", "w-3f2a"} {
		if !strings.Contains(out, want) {
			t.Errorf("ls output is missing %q:\n%s", want, out)
		}
	}
	// The API carries no pending / in-flight event count, so the list does not claim one.
	if strings.Contains(strings.ToUpper(out), "PENDING") {
		t.Errorf("ls must not show an event count the API does not answer:\n%s", out)
	}
}

// TestThreadListJSON: --json prints the server's answer unchanged.
func TestThreadListJSON(t *testing.T) {
	stub := &threadStub{threads: []map[string]any{{"id": "th-0001", "source": "im-main", "external_key": "feishu:oc_1",
		"owner": "job", "state": "idle", "last_event_at": 1700000500}}}
	threadTestStub(t, stub)
	var code int
	out := captureOutput(t, func() {
		code = NewApp("test").Run([]string{"thread", "ls", "--json"})
	})
	if code != 0 {
		t.Fatalf("ls --json exit=%d out=%s", code, out)
	}
	var got []map[string]any
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("--json output is not JSON: %v\n%s", err, out)
	}
	if len(got) != 1 || got[0]["id"] != "th-0001" || got[0]["state"] != "idle" {
		t.Errorf("--json rows = %+v", got)
	}
}

// TestThreadListEmpty: no thread says how one appears instead of printing a bare header.
func TestThreadListEmpty(t *testing.T) {
	t.Setenv("GOFER_LANG", "en")
	threadTestStub(t, &threadStub{})
	var code int
	out := captureOutput(t, func() {
		code = NewApp("test").Run([]string{"thread", "ls"})
	})
	if code != 0 {
		t.Fatalf("ls exit=%d out=%s", code, out)
	}
	if !strings.Contains(out, "no external threads") {
		t.Errorf("empty list must say so: %s", out)
	}
}

// TestThreadShowPrintsFieldsAndEvents: show prints the thread's fields, its work item and the
// newest events (seq, state, batch and the truncated summary).
func TestThreadShowPrintsFieldsAndEvents(t *testing.T) {
	t.Setenv("GOFER_LANG", "en")
	stub := &threadStub{detail: map[string]any{
		"thread": map[string]any{
			"id": "th-0001", "source": "im-main", "external_key": "feishu:oc_1", "project_key": "p1",
			"work_item_id": "w-3f2a", "owner": "seat:desk", "state": "open", "reply_target": "oc_1",
			"created_at": 1700000000, "last_event_at": 1700000500, "last_dispatch_at": 1700000400,
			"dispatch_count": 2,
		},
		"work_item_id": "w-3f2a",
		"events": []map[string]any{
			{"seq": 1, "state": "done", "batch": 1, "summary": "fix the build", "created_at": 1700000100, "disp": 0},
			{"seq": 2, "state": "pending", "summary": "also update the docs", "created_at": 1700000500},
		},
	}}
	threadTestStub(t, stub)
	var code int
	out := captureOutput(t, func() {
		code = NewApp("test").Run([]string{"thread", "show", "th-0001", "--events", "2"})
	})
	if code != 0 {
		t.Fatalf("show exit=%d out=%s", code, out)
	}
	for _, want := range []string{"th-0001", "im-main", "feishu:oc_1", "p1", "seat:desk", "w-3f2a",
		"SEQ", "STATE", "1", "done", "fix the build", "pending", "also update the docs"} {
		if !strings.Contains(out, want) {
			t.Errorf("show output is missing %q:\n%s", want, out)
		}
	}
	if !strings.Contains(out, "pending") {
		t.Errorf("show output is missing %q:\n%s", "pending", out)
	}
}

// TestThreadShowNotFound: an unknown id is a 404 turned into a message that points at the list.
func TestThreadShowNotFound(t *testing.T) {
	t.Setenv("GOFER_LANG", "en")
	threadTestStub(t, &threadStub{})
	var code int
	out := captureOutput(t, func() {
		code = NewApp("test").Run([]string{"thread", "show", "th-nope"})
	})
	if code == 0 {
		t.Fatalf("an unknown thread must fail: %s", out)
	}
	if !strings.Contains(out, "no thread th-nope") || !strings.Contains(out, "gofer thread ls") {
		t.Errorf("the 404 must name the id and point at `thread ls`: %s", out)
	}
}
