package worker

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/inhere/gofer/internal/job"
	"github.com/inhere/gofer/internal/testutil/testcmd"
	"github.com/inhere/gofer/internal/testutil/wait"
	"github.com/inhere/gofer/internal/wsproto"
)

// A dispatched job that parks on the directory lock BEFORE the client has registered its
// hub-to-local mapping still mirrors job.waiting_dir to the hub: the event used to find no
// mapping and be dropped for good, so the hub row stayed `queued` for as long as the
// job waited (gofer-yy3n). The seam holds the dispatch in that window until the local job
// has provably entered waiting_dir.
func TestWaitingDirRaisedBeforeMappingIsMirrored(t *testing.T) {
	jobs := newRealLocalJobs(t)
	yes := true
	holder, err := jobs.Submit(job.JobRequest{
		ProjectKey: "alpha", Agent: "exec", Runner: "local", Cmd: testcmd.Cmd(t, "sleep", "30s"),
		Cwd: ".", TimeoutSec: 60, ExclusiveDir: &yes,
	})
	if err != nil {
		t.Fatalf("submit holder: %v", err)
	}
	t.Cleanup(func() { _ = jobs.Cancel(holder.ID); waitLocalJobFinished(t, jobs, holder.ID) })
	waitLocalJobStatus(t, jobs, holder.ID, job.StatusRunning, 10*time.Second)

	frames := make(chan wsproto.Envelope, 64)
	sleepCmd := testcmd.Cmd(t, "sleep", "30s")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		conn, err := websocket.Accept(w, req, &websocket.AcceptOptions{InsecureSkipVerify: true, CompressionMode: websocket.CompressionDisabled})
		if err != nil {
			return
		}
		ctx := req.Context()
		var reg wsproto.Envelope
		if wsjson.Read(ctx, conn, &reg) != nil {
			return
		}
		_ = wsjson.Write(ctx, conn, wsproto.Envelope{Type: wsproto.TypeRegistered, Payload: mustRaw(wsproto.Registered{Accepted: true})})
		_ = wsjson.Write(ctx, conn, wsproto.Envelope{Type: wsproto.TypeDispatch, JobID: "d1", Payload: mustRaw(wsproto.Dispatch{
			JobID: "d1", ProjectKey: "alpha", Agent: "exec", Runner: "local",
			Cmd: sleepCmd, Cwd: ".", TimeoutSec: 60, ExclusiveDir: &yes,
		})})
		for {
			var env wsproto.Envelope
			if wsjson.Read(ctx, conn, &env) != nil {
				return
			}
			frames <- env
		}
	}))
	t.Cleanup(srv.Close)
	cl := New(Config{WorkerID: "w1", URLs: []string{"ws" + strings.TrimPrefix(srv.URL, "http") + "/v1/workers/connect"}, Token: "t"}, jobs)
	cl.pollInterval = 20 * time.Millisecond
	var localID string
	cl.beforeMapFn = func(_, id string) {
		localID = id
		wait.For(t, 30*time.Second, "the dispatched job parks on the directory lock", func() (bool, any) {
			r, _ := jobs.Get(id)
			return r.Status == job.StatusWaitingDir, r.Status
		})
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	t.Cleanup(func() { waitLocalJobFinished(t, jobs, localID) })
	StartClient(t, ctx, cl)

	wait.For(t, 30*time.Second, "job.waiting_dir mirrored to the hub", func() (bool, any) {
		for {
			select {
			case env := <-frames:
				if env.Type == wsproto.TypeJobEvent && env.JobID == "d1" {
					if ev, err := wsproto.As[wsproto.JobEvent](env); err == nil && ev.Type == job.EventJobWaitingDir {
						return true, nil
					}
				}
			default:
				return false, "no job_event frame yet"
			}
		}
	})
}
