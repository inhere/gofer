package commands

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// seatStub is a minimal /v1/seats server: it answers the roster routes the seat commands call and
// records the bind request bodies, so the tests assert what the CLI actually put on the wire.
type seatStub struct {
	seats    []map[string]any
	binds    []map[string]any
	occupied bool
	sessions []map[string]any
	// openPlan is what GET /v1/seats/{id}/open-plan answers.
	openPlan map[string]any
	restart  map[string]any
	// projects overrides GET /v1/projects when set (a test needs its own real project root).
	projects []map[string]any
	// patched records the paths of the PATCH /v1/seats/{id} requests.
	patched []string
	// paths records every request the CLI made (method and path).
	paths []string
	// bindAnswer is what POST /v1/seats/{id}/bind answers instead of the default row (a test
	// needs the charter outcome of a bind).
	bindAnswer map[string]any
	// bindRefused makes POST /v1/seats/{id}/bind answer the not-found refusal a seat gives for a
	// ref that is no terminal session.
	bindRefused bool
	// jobs answers GET /v1/jobs/{id}: a ref that names a job binds to an acp seat.
	jobs map[string]map[string]any
}

// projectRows is the project list the stub answers for /v1/meta and /v1/projects: the default pair,
// or the rows a test supplied.
func (s *seatStub) projectRows() []map[string]any {
	if len(s.projects) > 0 {
		return s.projects
	}
	return []map[string]any{
		{"key": "p1", "host_path": "/work/p1", "container_path": "/work/p1"},
		{"key": "p2", "host_path": "/work/p2"},
	}
}

func (s *seatStub) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.paths = append(s.paths, r.Method+" "+r.URL.Path)
		switch {
		case r.URL.Path == "/v1/meta":
			_ = json.NewEncoder(w).Encode(map[string]any{"projects": s.projectRows()})
		case r.URL.Path == "/v1/projects":
			_ = json.NewEncoder(w).Encode(map[string]any{"projects": s.projectRows()})
		case r.URL.Path == "/v1/sessions" && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{"sessions": s.sessions})
		case strings.HasPrefix(r.URL.Path, "/v1/sessions/"):
			_ = json.NewEncoder(w).Encode(map[string]any{"session": map[string]any{"session_id": "sid-current", "agent": "claude", "state": "idle"}})
		case strings.HasPrefix(r.URL.Path, "/v1/jobs/"):
			if job, ok := s.jobs[strings.TrimPrefix(r.URL.Path, "/v1/jobs/")]; ok {
				_ = json.NewEncoder(w).Encode(job)
				return
			}
			http.NotFound(w, r)
		case r.URL.Path == "/v1/seats" && r.Method == http.MethodGet:
			project := r.URL.Query().Get("project")
			rows := []map[string]any{}
			for _, x := range s.seats {
				if project == "" || x["project_key"] == project {
					rows = append(rows, x)
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"seats": rows})
		case r.URL.Path == "/v1/seats" && r.Method == http.MethodPost:
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			body["id"], body["state"], body["charter_by"] = "seat-1", "none", "user"
			s.seats = append(s.seats, body)
			_ = json.NewEncoder(w).Encode(body)
		case strings.HasSuffix(r.URL.Path, "/bind"):
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			s.binds = append(s.binds, body)
			if s.bindRefused {
				w.WriteHeader(http.StatusNotFound)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": "bind failed", "detail": "session \"" + fmt.Sprint(body["ref"]) + "\" not found"})
				return
			}
			if s.occupied && body["replace"] != true {
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": "seat is occupied", "detail": "seat-1 is held by sid-old"})
				return
			}
			if s.bindAnswer != nil {
				_ = json.NewEncoder(w).Encode(s.bindAnswer)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "seat-1", "name": "desk", "project_key": "p1",
				"kind": "terminal", "state": "running", "current_ref": body["ref"], "charter_by": "user"})
		case strings.HasSuffix(r.URL.Path, "/open-plan"):
			_ = json.NewEncoder(w).Encode(s.openPlan)
		case strings.HasSuffix(r.URL.Path, "/restart"):
			_ = json.NewEncoder(w).Encode(s.restart)
		case strings.HasPrefix(r.URL.Path, "/v1/seats/"):
			if r.Method == http.MethodPatch {
				s.patched = append(s.patched, r.URL.Path)
			}
			for _, x := range s.seats {
				if "/v1/seats/"+x["id"].(string) == r.URL.Path {
					_ = json.NewEncoder(w).Encode(x)
					return
				}
			}
			http.NotFound(w, r)
		default:
			http.NotFound(w, r)
		}
	})
}

// seatTestStub starts the stub and points the CLI's connection flags at it.
func seatTestStub(t *testing.T, s *seatStub) {
	t.Helper()
	// The seat commands bind package-level flag structs: a --ref from an earlier test would
	// otherwise reach a later `seat bind` that gives none (seen under -shuffle=on).
	resetFlagGlobals()
	t.Cleanup(resetFlagGlobals)
	srv := httptest.NewServer(s.handler())
	t.Cleanup(srv.Close)
	jobConnOpts.server, jobConnOpts.token = srv.URL, "tok"
	t.Cleanup(func() { jobConnOpts.server, jobConnOpts.token = "", "" })
}

// TestSeatAddUsesTheCharterTemplate: `seat add --charter-template flow` sends the shipped
// template body, not the flag value.
func TestSeatAddUsesTheCharterTemplate(t *testing.T) {
	stub := &seatStub{}
	seatTestStub(t, stub)
	var code int
	out := captureOutput(t, func() {
		code = NewApp("test").Run([]string{"seat", "add", "desk", "--purpose", "review PRs", "--charter-template", "flow", "-p", "p2"})
	})
	if code != 0 {
		t.Fatalf("add exit=%d out=%s", code, out)
	}
	if len(stub.seats) != 1 {
		t.Fatalf("seats = %+v", stub.seats)
	}
	charter, _ := stub.seats[0]["charter"].(string)
	for _, want := range []string{"## 1. Design before code", "gofer plan create", "## 5. Verify before you call it done"} {
		if !strings.Contains(charter, want) {
			t.Errorf("charter template missing %q:\n%s", want, charter)
		}
	}
	if stub.seats[0]["name"] != "desk" || stub.seats[0]["project_key"] != "p2" {
		t.Errorf("body = %+v", stub.seats[0])
	}
}

// TestSeatBindTakesTheCurrentSession: without --ref the session of the current directory is
// bound.
func TestSeatBindTakesTheCurrentSession(t *testing.T) {
	stub := &seatStub{
		seats:    []map[string]any{{"id": "seat-1", "name": "desk", "project_key": "p1", "kind": "terminal", "state": "none", "charter_by": "user"}},
		sessions: []map[string]any{{"session_id": "sid-current", "agent": "claude", "state": "idle", "cwd": ""}},
	}
	seatTestStub(t, stub)
	var code int
	out := captureOutput(t, func() {
		code = NewApp("test").Run([]string{"seat", "bind", "desk@p1"})
	})
	if code != 0 {
		t.Fatalf("bind exit=%d out=%s", code, out)
	}
	if len(stub.binds) != 1 || stub.binds[0]["ref"] != "sid-current" {
		t.Fatalf("binds = %+v", stub.binds)
	}
	if !strings.Contains(out, "relay hook") {
		t.Errorf("bind must say what charter injection needs: %s", out)
	}
}

// TestSeatBindOccupiedSuggestsReplace: a 409 from the server becomes the actionable hint.
func TestSeatBindOccupiedSuggestsReplace(t *testing.T) {
	stub := &seatStub{
		occupied: true,
		seats:    []map[string]any{{"id": "seat-1", "name": "desk", "project_key": "p1", "kind": "terminal", "state": "running", "charter_by": "user"}},
		sessions: []map[string]any{{"session_id": "sid-current", "agent": "claude", "state": "idle"}},
	}
	seatTestStub(t, stub)
	var code int
	out := captureOutput(t, func() {
		code = NewApp("test").Run([]string{"seat", "bind", "desk", "--ref", "sid-current"})
	})
	if code == 0 {
		t.Fatalf("an occupied seat must not bind silently: %s", out)
	}
	if !strings.Contains(out, "--replace") {
		t.Errorf("the refusal must point at --replace: %s", out)
	}
}

// TestSeatBindJobIDOnATerminalSeatSaysToUseACP: binding a job into a terminal seat fails, and
// the refusal says the job needs a seat of kind acp (gofer-o37a).
func TestSeatBindJobIDOnATerminalSeatSaysToUseACP(t *testing.T) {
	for _, tc := range []struct{ name, ref, why string }{
		// A job id is looked up as a session id and matches nothing.
		{"job id", "job-20261126-101010-ab12cd34", "no session matches"},
		// A full agent session id passes the lookup and the server refuses the bind itself.
		{"agent session id of a job", "52155a55-0d5b-4c0e-9a77-3b1f0c2d4e66", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stub := &seatStub{
				seats: []map[string]any{{"id": "seat-1", "name": "desk", "project_key": "p1", "kind": "terminal", "state": "none", "charter_by": "user"}},
				jobs:  map[string]map[string]any{tc.ref: {"id": tc.ref, "project_key": "p1", "status": "awaiting_input", "session": true}},
				// The server knows no terminal session by that ref.
				bindRefused: true,
			}
			seatTestStub(t, stub)
			var code int
			out := captureOutput(t, func() {
				code = NewApp("test").Run([]string{"seat", "bind", "desk", "--ref", tc.ref})
			})
			if code == 0 {
				t.Fatalf("binding job %s into a terminal seat must fail: %s", tc.ref, out)
			}
			if !strings.Contains(out, "--kind acp") {
				t.Errorf("the refusal must say the job needs an acp seat: %s", out)
			}
			if tc.why != "" && !strings.Contains(out, tc.why) {
				t.Errorf("the refusal must keep the original reason %q: %s", tc.why, out)
			}
		})
	}
}

// TestSeatOpenPrintsBothShellsAndTheMachine: sh / ps spellings and the runner are printed.
func TestSeatOpenPrintsBothShellsAndTheMachine(t *testing.T) {
	plan := map[string]any{"seat_id": "seat-1", "kind": "terminal", "runner": "w1", "cwd": "/work/p1",
		"resumable": true, "sh": "cd /work/p1 && claude --resume sid-1", "powershell": "Set-Location /work/p1; claude --resume sid-1"}
	for _, shell := range []string{"sh", "ps"} {
		stub := &seatStub{
			seats:    []map[string]any{{"id": "seat-1", "name": "desk", "project_key": "p1", "kind": "terminal", "state": "ended", "charter_by": "user"}},
			openPlan: plan,
		}
		seatTestStub(t, stub)
		var code int
		out := captureOutput(t, func() {
			code = NewApp("test").Run([]string{"seat", "open", "desk", "--shell", shell})
		})
		if code != 0 {
			t.Fatalf("open --shell %s exit=%d out=%s", shell, code, out)
		}
		if !strings.Contains(out, "w1") || !strings.Contains(out, "/work/p1") {
			t.Errorf("open --shell %s must say where to run it: %s", shell, out)
		}
		want := "cd /work/p1 && claude --resume sid-1"
		if shell == "ps" {
			want = "Set-Location /work/p1; claude --resume sid-1"
		}
		if !strings.Contains(out, want) {
			t.Errorf("open --shell %s printed %q, want %q", shell, out, want)
		}
	}
}

// TestSeatOpenACPSaysRestart: an ended ACP session is not resumed by hand; the command points at
// --restart and at the workbench thread.
func TestSeatOpenACPSaysRestart(t *testing.T) {
	stub := &seatStub{
		seats:    []map[string]any{{"id": "seat-1", "name": "review", "project_key": "p1", "kind": "acp", "state": "ended", "charter_by": "user"}},
		openPlan: map[string]any{"seat_id": "seat-1", "kind": "acp", "thread_id": "r:sid-9", "needs_restart": true, "reason": "needs_restart"},
		restart:  map[string]any{"seat_id": "seat-1", "kind": "acp", "thread_id": "job:job-2", "restarted": true, "job_id": "job-2"},
	}
	seatTestStub(t, stub)
	var code int
	out := captureOutput(t, func() {
		code = NewApp("test").Run([]string{"seat", "open", "review"})
	})
	if code != 0 {
		t.Fatalf("open exit=%d out=%s", code, out)
	}
	if !strings.Contains(out, "r:sid-9") || !strings.Contains(out, "--restart") {
		t.Errorf("acp open must show the thread and the restart hint: %s", out)
	}
	out = captureOutput(t, func() {
		code = NewApp("test").Run([]string{"seat", "open", "review", "--restart"})
	})
	if code != 0 {
		t.Fatalf("open --restart exit=%d out=%s", code, out)
	}
	if !strings.Contains(out, "job-2") || !strings.Contains(out, "job:job-2") {
		t.Errorf("restart must print the new job and thread: %s", out)
	}
}

// TestSeatNamesAreResolvedPerProject: name@project picks the named project, and a bare name that
// matches seats in several projects is refused with both candidates.
func TestSeatNamesAreResolvedPerProject(t *testing.T) {
	stub := &seatStub{seats: []map[string]any{
		{"id": "seat-1", "name": "desk", "project_key": "p1", "kind": "terminal", "state": "none", "charter_by": "user"},
		{"id": "seat-2", "name": "desk", "project_key": "p2", "kind": "terminal", "state": "none", "charter_by": "user"},
	}}
	seatTestStub(t, stub)
	var code int
	out := captureOutput(t, func() {
		code = NewApp("test").Run([]string{"seat", "show", "desk@p2"})
	})
	if code != 0 || !strings.Contains(out, "p2") {
		t.Fatalf("show desk@p2 exit=%d out=%s", code, out)
	}
	// The cwd sits in no project: both seats match, so the name is refused.
	out = captureOutput(t, func() {
		code = NewApp("test").Run([]string{"seat", "show", "desk"})
	})
	if code == 0 || !strings.Contains(out, "desk@p1") || !strings.Contains(out, "desk@p2") {
		t.Fatalf("an ambiguous name must list both: exit=%d out=%s", code, out)
	}
}
