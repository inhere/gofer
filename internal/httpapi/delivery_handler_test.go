package httpapi

import (
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/gookit/goutil/x/assert"

	"github.com/inhere/gofer/internal/agent"
	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/job"
	"github.com/inhere/gofer/internal/job/workflow"
	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/project"
	"github.com/inhere/gofer/internal/runner"
	localrunner "github.com/inhere/gofer/internal/runner/local"
)

// newNotifyTestServer builds a server whose job service has an E14 notification
// config (one webhook subscribing the default trigger set) so a finished job
// enqueues a delivery the endpoint can return.
func newNotifyTestServer(t *testing.T) *Server {
	t.Helper()
	root := t.TempDir()
	cfg := &config.Config{
		Server: config.ServerConfig{
			Token: testToken,
			Notification: &config.NotificationConfig{
				Webhooks:   []config.WebhookConfig{{URL: "https://hooks.example.com/gofer"}},
				AllowHosts: []string{"hooks.example.com"},
			},
		},
		Storage: config.StorageConfig{Root: root},
		Projects: map[string]config.ProjectConfig{
			"self": {
				HostPath:       root,
				AllowedAgents:  []string{"exec"},
				AllowedRunners: []string{"local"},
				AllowExec:      true,
			},
		},
	}
	projects := project.NewRegistry(cfg, "")
	agents := agent.NewRegistry(cfg)
	runners := map[string]runner.Runner{localrunner.Name: localrunner.New()}
	jobs := drainOnCleanup(t, job.NewService(cfg, projects, agents, runners, openTestStore(t, root), nil))
	jobsEng := workflow.NewEngine(jobs)
	jobs.SetWorkflow(jobsEng)
	return New(&cfg.Server, testToken, false, jobs, jobsEng, projects, agents, nil, nil, nil, nil)
}

// TestListDeliveries asserts GET /v1/jobs/{id}/deliveries returns the enqueued
// webhook deliveries for a finished job.
func TestListDeliveries(t *testing.T) {
	t.Parallel()
	s := newNotifyTestServer(t)
	final := runExecJob(t, s, []string{"go", "version"})
	if final.Status != job.StatusDone {
		t.Fatalf("setup: status=%q, want done", final.Status)
	}

	resp := do(t, s, http.MethodGet, "/v1/jobs/"+final.ID+"/deliveries", testToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("deliveries status=%d, want 200", resp.StatusCode)
	}
	var body struct {
		Deliveries []jobstore.Delivery `json:"deliveries"`
	}
	decode(t, resp, &body)
	if len(body.Deliveries) != 1 {
		t.Fatalf("expected 1 delivery (job.terminal), got %d (%+v)", len(body.Deliveries), body.Deliveries)
	}
	d := body.Deliveries[0]
	if d.Status != jobstore.DeliveryPending {
		t.Errorf("delivery status=%q", d.Status)
	}
	if d.Target != "https://hooks.example.com/gofer" {
		t.Errorf("delivery target=%q", d.Target)
	}
}

// TestListDeliveriesEmpty asserts a job with no notification config yields an
// empty (non-nil) array, not null.
func TestListDeliveriesEmpty(t *testing.T) {
	t.Parallel()
	s := newTestServer(t, testToken, false)
	final := runExecJob(t, s, []string{"go", "version"})

	resp := do(t, s, http.MethodGet, "/v1/jobs/"+final.ID+"/deliveries", testToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d, want 200", resp.StatusCode)
	}
	var body struct {
		Deliveries []jobstore.Delivery `json:"deliveries"`
	}
	decode(t, resp, &body)
	if body.Deliveries == nil {
		t.Fatal("deliveries should be a non-nil empty array")
	}
	if len(body.Deliveries) != 0 {
		t.Fatalf("expected 0 deliveries, got %d", len(body.Deliveries))
	}
}

// TestListDeliveriesUnknownJob asserts an unknown id is a 404.
func TestListDeliveriesUnknownJob(t *testing.T) {
	t.Parallel()
	s := newTestServer(t, testToken, false)
	resp := do(t, s, http.MethodGet, "/v1/jobs/does-not-exist/deliveries", testToken, nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("status=%d, want 404", resp.StatusCode)
	}
}

func TestGetDeliveryByID(t *testing.T) {
	t.Parallel()
	s := newTestServerCfg(t, config.ServerConfig{
		Callers: []config.CallerConfig{
			{ID: "root", Token: testToken, CanAdmin: true},
			{ID: "no-config-read", Token: "tkn-nocfg"},
		},
	})
	st := s.jobs.Meta()
	// Revoke all seeded `users` grants so "no-config-read" has zero config.read permission.
	grants, err := st.ListAuthGrants()
	assert.NoErr(t, err)
	for _, g := range grants {
		_, _, err = st.RevokeAuthGrant(g.ID, "test")
		assert.NoErr(t, err)
	}
	s.invalidateDBGrants()

	// 1. Pre-rendered session notification targeting an event hook (no job_id, body must never leak).
	hookDelID, err := st.InsertDelivery(jobstore.Delivery{
		Target:      "hook:weixin-bridge",
		Status:      jobstore.DeliveryPending,
		NextRetryAt: 1735490000,
		CreatedAt:   1735489000,
		Body:        `{"text":"SUPER_SECRET_SESSION_MESSAGE_BODY"}`,
		EventType:   "session.awaiting_reply",
	})
	assert.NoErr(t, err)
	assert.NoErr(t, st.MarkRetry(hookDelID, 2, 1735490120, "exit status 1: bridge timeout", 1735489120))

	// 2. Webhook delivery with secret token in target URL and signed URL in last_error.
	webhookDelID, err := st.InsertDelivery(jobstore.Delivery{
		Target:      "https://oapi.dingtalk.com/robot/send?access_token=DING_SECRET_TOK",
		Status:      jobstore.DeliveryPending,
		NextRetryAt: 1735490300,
		CreatedAt:   1735489000,
		Body:        `{"markdown":{"text":"WORK_SECRET_BODY"}}`,
		EventType:   "work.remind",
	})
	assert.NoErr(t, err)
	assert.NoErr(t, st.MarkRetry(
		webhookDelID, 1, 1735490330,
		"webhook POST https://oapi.dingtalk.com/robot/send?access_token=DING_SECRET_TOK&sign=SIG999: status 429",
		1735489300,
	))

	t.Run("session_hook_delivery_without_body", func(t *testing.T) {
		resp := do(t, s, http.MethodGet, "/v1/notify/deliveries/"+strconv.FormatInt(hookDelID, 10), testToken, nil)
		assert.Eq(t, http.StatusOK, resp.StatusCode)
		raw, rerr := io.ReadAll(resp.Body)
		resp.Body.Close()
		assert.NoErr(t, rerr)
		rawStr := string(raw)
		assert.False(t, strings.Contains(rawStr, "SUPER_SECRET_SESSION_MESSAGE_BODY"))
		assert.False(t, strings.Contains(rawStr, `"body"`))

		var view DeliveryStatusView
		assert.NoErr(t, json.Unmarshal(raw, &view))
		assert.Eq(t, hookDelID, view.ID)
		assert.Eq(t, "session.awaiting_reply", view.EventType)
		assert.Eq(t, "", view.JobID)
		assert.Eq(t, "hook:weixin-bridge", view.Target)
		assert.Eq(t, jobstore.DeliveryPending, view.Status)
		assert.Eq(t, 2, view.Attempts)
		assert.Eq(t, int64(1735490120), view.NextRetryAt)
		assert.Eq(t, "exit status 1: bridge timeout", view.LastError)
	})

	t.Run("webhook_target_and_error_redacted", func(t *testing.T) {
		resp := do(t, s, http.MethodGet, "/v1/notify/deliveries/"+strconv.FormatInt(webhookDelID, 10), testToken, nil)
		assert.Eq(t, http.StatusOK, resp.StatusCode)
		raw, rerr := io.ReadAll(resp.Body)
		resp.Body.Close()
		assert.NoErr(t, rerr)
		rawStr := string(raw)
		assert.False(t, strings.Contains(rawStr, "DING_SECRET_TOK"))
		assert.False(t, strings.Contains(rawStr, "SIG999"))
		assert.False(t, strings.Contains(rawStr, "WORK_SECRET_BODY"))

		var view DeliveryStatusView
		assert.NoErr(t, json.Unmarshal(raw, &view))
		assert.Eq(t, "https://oapi.dingtalk.com", view.Target)
		assert.Eq(t, "webhook POST https://oapi.dingtalk.com: status 429", view.LastError)
	})

	t.Run("invalid_and_missing_id", func(t *testing.T) {
		for _, bad := range []string{"abc", "0", "-1"} {
			resp := do(t, s, http.MethodGet, "/v1/notify/deliveries/"+bad, testToken, nil)
			resp.Body.Close()
			assert.Eq(t, http.StatusBadRequest, resp.StatusCode)
		}
		resp := do(t, s, http.MethodGet, "/v1/notify/deliveries/999999", testToken, nil)
		resp.Body.Close()
		assert.Eq(t, http.StatusNotFound, resp.StatusCode)
	})

	t.Run("requires_config_read", func(t *testing.T) {
		resp := do(t, s, http.MethodGet, "/v1/notify/deliveries/"+strconv.FormatInt(hookDelID, 10), "tkn-nocfg", nil)
		resp.Body.Close()
		assert.Eq(t, http.StatusForbidden, resp.StatusCode)
	})
}
