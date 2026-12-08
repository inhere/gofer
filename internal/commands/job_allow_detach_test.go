package commands

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/job"
)

// TestJobRunAllowDetachFlag: `job run --allow-detach` reaches the server as
// allow_detach:true in the request body (dispatched through the real app, so the flag
// registration and the request mapping are both exercised), and the key is absent
// without the flag.
func TestJobRunAllowDetachFlag(t *testing.T) {
	isolateConfigEnv(t)
	config.InputCfgFile = ""
	t.Cleanup(func() { config.InputCfgFile = "" })
	jobConnOpts.server, jobConnOpts.token = "", ""
	jobRunOpts = jobRunFlags{}
	t.Cleanup(func() { jobRunOpts = jobRunFlags{} })

	var bodies []map[string]any
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/jobs" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			http.Error(w, "unexpected", http.StatusInternalServerError)
			return
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request: %v", err)
			http.Error(w, "bad body", http.StatusBadRequest)
			return
		}
		bodies = append(bodies, body)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(job.JobResult{ID: "job-ad", Status: job.StatusQueued})
	}))
	defer ts.Close()

	for _, withFlag := range []bool{true, false} {
		jobRunOpts = jobRunFlags{}
		args := []string{"job", "run", "-p", "self", "-a", "exec", "--server", ts.URL}
		if withFlag {
			args = append(args, "--allow-detach")
		}
		args = append(args, "--", "echo", "hi")
		if code := NewApp("test").Run(args); code != 0 {
			t.Fatalf("app.Run(%v) exit code=%d", args, code)
		}
	}
	if len(bodies) != 2 {
		t.Fatalf("server received %d submits, want 2", len(bodies))
	}
	if bodies[0]["allow_detach"] != true {
		t.Fatalf("the CLI must send allow_detach:true with --allow-detach, got %v", bodies[0])
	}
	if _, ok := bodies[1]["allow_detach"]; ok {
		t.Fatalf("a job run without the flag sent allow_detach: %v", bodies[1])
	}
}

// TestJobShowPrintsAllowDetach: a job that may leave processes behind says so in
// `job show`; a plain job prints no such line.
func TestJobShowPrintsAllowDetach(t *testing.T) {
	isolateConfigEnv(t)
	config.InputCfgFile = ""
	t.Cleanup(func() { config.InputCfgFile = "" })
	jobConnOpts.server, jobConnOpts.token = "", ""
	t.Cleanup(func() { jobConnOpts.server, jobConnOpts.token = "", "" })

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/jobs/job-ad/wakeups":
			_, _ = w.Write([]byte(`{"wakeups":[]}`))
		case "/v1/jobs/job-ad/events":
			_, _ = w.Write([]byte(`{"events":[]}`))
		case "/v1/jobs/job-ad/retries":
			_, _ = w.Write([]byte(`{"job_id":"job-ad","retries":[]}`))
		case "/v1/jobs/job-ad", "/v1/jobs/job-plain":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(job.JobResult{
				ID: strings.TrimPrefix(r.URL.Path, "/v1/jobs/"), ProjectKey: "self", Status: job.StatusDone,
				AllowDetach: r.URL.Path == "/v1/jobs/job-ad",
			})
		case "/v1/jobs/job-plain/wakeups":
			_, _ = w.Write([]byte(`{"wakeups":[]}`))
		case "/v1/jobs/job-plain/events":
			_, _ = w.Write([]byte(`{"events":[]}`))
		case "/v1/jobs/job-plain/retries":
			_, _ = w.Write([]byte(`{"job_id":"job-plain","retries":[]}`))
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()
	jobConnOpts.server = ts.URL

	show := func(id string) string {
		return captureOutput(t, func() {
			if code := NewApp("test").Run([]string{"job", "show", id, "--server", ts.URL}); code != 0 {
				t.Fatalf("job show %s: exit code=%d", id, code)
			}
		})
	}
	if out := show("job-ad"); !strings.Contains(out, "allow_detach: true") {
		t.Fatalf("job show output missing the allow_detach line:\n%s", out)
	}
	if out := show("job-plain"); strings.Contains(out, "allow_detach") {
		t.Fatalf("a plain job's show printed allow_detach:\n%s", out)
	}
}
