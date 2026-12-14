package commands

import (
	"net/http"
	"strings"
	"testing"

	"github.com/inhere/gofer/internal/client"
)

// TestWorkerEffectiveProjectsSplitsRejected is the unit half of gofer-l1kn's display
// fix: a project the worker reported as rejected is dropped from the effective list
// (so `projects=` never names a project every dispatch to it fails on) and named with
// its reason in the summary; with no rejections both come back unchanged, byte for byte.
func TestWorkerEffectiveProjectsSplitsRejected(t *testing.T) {
	projects := []string{"svc", "default"}
	rejected := []client.WorkerPolicyRejection{{Key: "default", Reason: "path_outside_roots"}}

	effective, summary := workerEffectiveProjects(projects, rejected)
	if len(effective) != 1 || effective[0] != "svc" {
		t.Fatalf("rejected project must not be listed as effective, got %v", effective)
	}
	if summary != "default(path_outside_roots)" {
		t.Fatalf("summary = %q, want default(path_outside_roots)", summary)
	}

	effective, summary = workerEffectiveProjects(projects, nil)
	if len(effective) != 2 || summary != "" {
		t.Fatalf("without rejections the list must be untouched, got %v / %q", effective, summary)
	}
}

// TestWorkerProjectsMarksNodeLocalDefault pins the node-local `default` row (design
// 2026-12-14): the project keeps its key, and the line names the workspace it resolves to
// on THAT node when the worker reported one (else just "this node's workspace"). Ordinary
// projects keep the bare `- <key>` row, byte for byte.
func TestWorkerProjectsMarksNodeLocalDefault(t *testing.T) {
	if got := workerProjectLine("svc", map[string]string{"svc": "/srv/svc"}); got != "- svc" {
		t.Fatalf("an ordinary project row = %q, want it unchanged", got)
	}
	if got := workerProjectLine("default", map[string]string{"default": "/home/w/.gofer/workspace"}); !strings.Contains(got, "/home/w/.gofer/workspace") || !strings.HasPrefix(got, "- default (") {
		t.Fatalf("the node-local default row must name its reported path, got %q", got)
	}
	if got := workerProjectLine("default", nil); strings.Contains(got, "/") || !strings.HasPrefix(got, "- default (") {
		t.Fatalf("without a reported path the row must still say it is the node's workspace, got %q", got)
	}
}

// TestWorkerProjectsSeparatesRejectedFromEffective pins `gofer worker projects <id>`: the
// projects section lists only what the worker can run, and a rejected section names the
// rest with the worker's reason.
func TestWorkerProjectsSeparatesRejectedFromEffective(t *testing.T) {
	stubAuthServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/workers/w1/projects" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"worker_id":"w1","connected":true,"projects":["svc","default"],
			"worker":{"projects":["svc","default"],"agents":["exec"],
			"policy_rejected":[{"key":"default","reason":"path_outside_roots"}]}}`))
	}))
	out := captureOutput(t, func() {
		c := bindCmd(NewWorkerProjectsCmd())
		c.Arg("id").WithValue("w1")
		if err := runWorkerProjects(c, nil); err != nil {
			t.Fatalf("worker projects: %v", err)
		}
	})
	if !strings.Contains(out, "- svc\n") {
		t.Fatalf("an effective project must be listed:\n%s", out)
	}
	if strings.Contains(out, "- default\n") {
		t.Fatalf("a rejected project must not be listed as an effective one:\n%s", out)
	}
	if !strings.Contains(out, "rejected:\n- default (path_outside_roots)\n") {
		t.Fatalf("the rejected section must name the project and its reason:\n%s", out)
	}
}

// TestWorkerListMarksRejectedProjects pins `gofer worker ls`: projects= keeps only what the
// worker can run and a rejected=... segment carries the rest, so an advertised-but-rejected
// project no longer reads as runnable. Workers without rejections keep the old line.
func TestWorkerListMarksRejectedProjects(t *testing.T) {
	stubAuthServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/meta" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"workers":[
			{"id":"w1","connected":true,"labels":["gpu"],"projects":["svc","default"],"agents":["exec"],
			 "rejected":[{"key":"default","reason":"path_outside_roots"}]},
			{"id":"w2","connected":true,"projects":["demo"],"agents":["exec"]}]}`))
	}))
	out := captureOutput(t, func() {
		c := bindCmd(NewWorkerListCmd())
		if err := runWorkerList(c, nil); err != nil {
			t.Fatalf("worker list: %v", err)
		}
	})
	var w1, w2 string
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "w1 ") {
			w1 = line
		}
		if strings.HasPrefix(line, "w2 ") {
			w2 = line
		}
	}
	if !strings.Contains(w1, "projects=svc ") || !strings.Contains(w1, " rejected=default(path_outside_roots)") {
		t.Fatalf("w1 must list only the served project and mark the rejected one, got %q", w1)
	}
	if !strings.Contains(w2, "projects=demo ") || strings.Contains(w2, "rejected=") {
		t.Fatalf("a worker without rejections must keep the old line, got %q", w2)
	}
}

// TestWorkerProjectsShowsNodeLocalDefaultPath runs the command end to end: the worker's
// heartbeat-reported directory for `default` reaches the printed row.
func TestWorkerProjectsShowsNodeLocalDefaultPath(t *testing.T) {
	stubAuthServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/workers/w1/projects" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"worker_id":"w1","connected":true,"projects":["default"],
			"worker":{"projects":["default"],"agents":["exec"],
			"dirs":{"workspace":{"path":"/home/w/.gofer/workspace","exists":true},
			"projects":[{"key":"default","path":"/home/w/.gofer/workspace","exists":true}]}}}`))
	}))
	out := captureOutput(t, func() {
		c := bindCmd(NewWorkerProjectsCmd())
		c.Arg("id").WithValue("w1")
		if err := runWorkerProjects(c, nil); err != nil {
			t.Fatalf("worker projects: %v", err)
		}
	})
	if !strings.Contains(out, "- default (") || !strings.Contains(out, "/home/w/.gofer/workspace") {
		t.Fatalf("the default row must carry the worker's own workspace path:\n%s", out)
	}
}
