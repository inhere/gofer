package httpapi

import (
	"net/http"
	"testing"

	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/job"
	"github.com/inhere/gofer/internal/jobstore"
)

// TestPlanLeaderToggleWarningFollowsWakeOn: the note a leader-on PATCH returns describes
// what the jobs already in flight will actually do, so it must read the resolved
// `leader.wake_on` — with `exceptions` a normal middle item hands the chain over instead of
// waking a round (gofer-wxz1, plan_leader_warning.go). The `all` wording is the historical
// one and stays for the absent / explicit `all` setting.
func TestPlanLeaderToggleWarningFollowsWakeOn(t *testing.T) {
	t.Parallel()
	type leaderResp struct {
		PlanID   string   `json:"plan_id"`
		Leader   string   `json:"leader"`
		Warnings []string `json:"warnings"`
	}
	for _, tc := range []struct {
		name   string
		wakeOn string
		want   string
	}{
		{
			name:   "absent reads as all",
			wakeOn: "",
			want:   "1 running job(s) will wake the leader when they finish",
		},
		{
			name:   "exceptions promises only the anomalies and the last item",
			wakeOn: config.LeaderWakeOnExceptions,
			want:   "1 running job(s) will wake the leader only if they fail, need review, or finish the plan's last open item",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newLeaderPlanServerWakeOn(t, tc.wakeOn)
			resp := do(t, s, http.MethodPost, "/v1/plans", testToken, map[string]any{"plan_id": "plan-wakeon"})
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("create plan status=%d, want 200 (body: %s)", resp.StatusCode, bodyString(t, resp))
			}
			// A member job that stays in flight while the switch is turned on.
			resp = do(t, s, http.MethodPost, "/v1/jobs", testToken, map[string]any{
				"project_key": "self", "agent": "exec", "runner": "local",
				"cmd": []string{"sleep", "30s"}, "cwd": ".", "timeout_sec": 60,
				"plan_id": "plan-wakeon", "title": "member job",
			})
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("submit member status=%d, want 200 (body: %s)", resp.StatusCode, bodyString(t, resp))
			}
			var member job.JobResult
			decode(t, resp, &member)
			waitRunning(t, s, member.ID)

			var updated leaderResp
			resp = do(t, s, http.MethodPatch, "/v1/plans/plan-wakeon", testToken, map[string]any{"leader": "on"})
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("patch leader on status=%d, want 200 (body: %s)", resp.StatusCode, bodyString(t, resp))
			}
			decode(t, resp, &updated)
			if updated.Leader != jobstore.PlanLeaderOn {
				t.Fatalf("leader = %q, want %q", updated.Leader, jobstore.PlanLeaderOn)
			}
			if len(updated.Warnings) != 1 || updated.Warnings[0] != tc.want {
				t.Fatalf("warnings = %v, want [%q]", updated.Warnings, tc.want)
			}
		})
	}
}
