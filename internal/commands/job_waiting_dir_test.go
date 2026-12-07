package commands

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/inhere/gofer/internal/agent"
	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/httpapi"
	"github.com/inhere/gofer/internal/job"
	"github.com/inhere/gofer/internal/job/workflow"
	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/project"
	"github.com/inhere/gofer/internal/runner"
	localrunner "github.com/inhere/gofer/internal/runner/local"
	"github.com/inhere/gofer/internal/testutil/testcmd"
	"github.com/inhere/gofer/internal/testutil/wait"
)

// TestJobRunReportsWaitingOnTheDirectoryLock is gofer-rge0's CLI half: a job submitted
// while ANOTHER job holds the same directory lock prints, right after its "submitted"
// line, who holds the lock and what the caller can do about it — the two lines
// `job show` prints, from the same helper and the same i18n keys. Without it `job run`
// says "submitted: status=queued" and the caller cannot tell a directory-lock wait from
// a queue on a slot.
func TestJobRunReportsWaitingOnTheDirectoryLock(t *testing.T) {
	isolateConfigEnv(t)
	config.InputCfgFile = ""
	t.Cleanup(func() { config.InputCfgFile = "" })
	jobConnOpts.server, jobConnOpts.token = "", ""
	t.Cleanup(func() { jobConnOpts.server, jobConnOpts.token = "", "" })
	t.Setenv("GOFER_LANG", "zh-CN")

	// G053: the helper binary is resolved before any timing starts.
	bin := testcmd.Path(t)
	root := t.TempDir()
	cfg := &config.Config{
		Server:  config.ServerConfig{AllowEmptyToken: true},
		Storage: config.StorageConfig{Root: root},
		Projects: map[string]config.ProjectConfig{
			"self": {HostPath: root, AllowedAgents: []string{"exec"}, AllowedRunners: []string{"local"}, AllowExec: true},
		},
	}
	st, err := jobstore.Open(filepath.Join(root, "gofer.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	projects := project.NewRegistry(cfg, "")
	agents := agent.NewRegistry(cfg)
	runners := map[string]runner.Runner{localrunner.Name: localrunner.New()}
	jobs := job.NewService(cfg, projects, agents, runners, st, nil)
	eng := workflow.NewEngine(jobs)
	jobs.SetWorkflow(eng)
	srv := httpapi.New(&cfg.Server, "", true, jobs, eng, projects, agents, nil, nil, nil, nil)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(func() {
		// G051: stop every job of this test before the store closes.
		list, _ := jobs.ListJobs(job.ListOpts{Project: "self"})
		for _, rec := range list {
			if job.IsTerminal(rec.Status) {
				continue
			}
			_ = jobs.Cancel(rec.ID)
			_, _ = jobs.Wait(rec.ID)
		}
		ts.Close()
		_ = st.Close()
	})

	// The HOLDER: a job that takes the directory lock and keeps it.
	holder, err := jobs.Submit(job.JobRequest{
		ProjectKey: "self", Agent: "exec", Runner: "local",
		Cmd: []string{bin, "sleep", "60s"}, Cwd: ".", LockPaths: []string{"."},
	})
	if err != nil {
		t.Fatalf("submit holder: %v", err)
	}
	wait.Until(t, wait.Timeout(t, 15*time.Second), "the holder job to take the directory lock", func() bool {
		res, ok := jobs.Get(holder.ID)
		return ok && res.Status == job.StatusRunning
	})

	// The WAITER: an exec job that declares the same lock, submitted through the CLI.
	out := captureOutput(t, func() {
		code := NewApp("test").Run([]string{
			"job", "run", "-p", "self", "-a", "exec", "--lock", ".", "--server", ts.URL,
			"--", bin, "sleep", "50ms",
		})
		if code != 0 {
			t.Errorf("job run exit code=%d", code)
		}
	})
	if !strings.Contains(out, "waiting_dir: holder="+holder.ID) {
		t.Errorf("submitted output does not name the lock holder %s:\n%s", holder.ID, out)
	}
	if !strings.Contains(out, "waiting_dir_help:") {
		t.Errorf("submitted output does not carry the waiting_dir suggestion:\n%s", out)
	}
}

// TestJobRunWaitingDirReadsBackOnlyWhileNotStarted pins the narrow read (gofer-rge0): the
// hint is decided from the submit snapshot plus a read-back bounded to the jobs that have
// not started yet — a running / finished / non-exclusive snapshot never triggers a request.
func TestJobRunWaitingDirReadsBackOnlyWhileNotStarted(t *testing.T) {
	isolateConfigEnv(t)
	config.InputCfgFile = ""
	t.Cleanup(func() { config.InputCfgFile = "" })
	jobConnOpts.server, jobConnOpts.token = "", ""
	t.Cleanup(func() { jobConnOpts.server, jobConnOpts.token = "", "" })

	calls := 0
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"job-w","project_key":"self","status":"waiting_dir","cwd":"/root","dir_exclusive":true,"waiting_on_job":"job-holder","lock_paths":["/root"]}`))
	}))
	defer ts.Close()

	cli, err := newClient("", ts.URL, "")
	if err != nil {
		t.Fatalf("client: %v", err)
	}
	cases := []struct {
		name    string
		res     job.JobResult
		wantOK  bool
		wantGet bool
	}{
		{name: "queued and exclusive", res: job.JobResult{ID: "job-w", Status: job.StatusQueued, DirExclusive: true}, wantOK: true, wantGet: true},
		{name: "queued and shared", res: job.JobResult{ID: "job-w", Status: job.StatusQueued}, wantOK: false, wantGet: false},
		{name: "running", res: job.JobResult{ID: "job-w", Status: job.StatusRunning, DirExclusive: true}, wantOK: false, wantGet: false},
		{name: "finished", res: job.JobResult{ID: "job-w", Status: job.StatusDone, DirExclusive: true}, wantOK: false, wantGet: false},
	}
	for _, tc := range cases {
		calls = 0
		got, ok := jobRunWaitingDir(cli, tc.res)
		if ok != tc.wantOK {
			t.Errorf("%s: ok=%v, want %v", tc.name, ok, tc.wantOK)
		}
		if (calls > 0) != tc.wantGet {
			t.Errorf("%s: %d read-back(s), want %v", tc.name, calls, tc.wantGet)
		}
		if ok && got.WaitingOnJob != "job-holder" {
			t.Errorf("%s: holder = %q, want the read-back's job-holder", tc.name, got.WaitingOnJob)
		}
	}
}
