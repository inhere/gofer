package job

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gookit/goutil/x/assert"

	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/delivery"
	"github.com/inhere/gofer/internal/testutil/testcmd"
)

// decideHook is a decision hook running the testcmd stand-in: it answers with answer
// and, when capture is set, saves its stdin there.
func decideHook(t *testing.T, name, answer, capture string, points ...string) config.DecisionHookConfig {
	t.Helper()
	if len(points) == 0 {
		points = []string{config.DecisionPointSubmit}
	}
	cmd := []string{testcmd.Path(t), "decide", answer}
	if capture != "" {
		cmd = append(cmd, capture)
	}
	return config.DecisionHookConfig{Name: name, Points: points, Command: cmd, TimeoutSec: 20}
}

func setDecisionHooks(s *Service, hooks ...config.DecisionHookConfig) {
	s.cfg.Load().Server.DecisionHooks = hooks
}

func plainExecJob() JobRequest {
	return JobRequest{ProjectKey: "repo", Agent: "exec", Runner: "local",
		Cmd: []string{"git", "status"}, Cwd: ".", TimeoutSec: 60, CallerID: "alice"}
}

func readHookInput(t *testing.T, path string) submitHookInput {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("the hook was not run: %v", err)
	}
	var in submitHookInput
	if err := json.Unmarshal(b, &in); err != nil {
		t.Fatalf("hook stdin %s: %v", b, err)
	}
	return in
}

func TestDecisionHookDeniesSubmit(t *testing.T) {
	t.Parallel()
	repo, _ := gitRepo(t)
	s := newWorktreeService(t, repo, t.TempDir())
	capture := filepath.Join(t.TempDir(), "in.json")
	setDecisionHooks(s, decideHook(t, "no-git", `{"decision":"deny","reason":"no git here"}`, capture))

	_, err := s.Submit(plainExecJob())
	if !errors.Is(err, ErrDecisionDenied) || !strings.Contains(err.Error(), "no-git: no git here") {
		t.Fatalf("submit: %v", err)
	}
	in := readHookInput(t, capture)
	if in.Version != 1 || in.Point != config.DecisionPointSubmit || in.Hook != "no-git" || in.Project != "repo" ||
		in.Caller.ID != "alice" || in.Job.Kind != "submit" || in.Job.Agent != "exec" ||
		!slices.Equal(in.Job.Cmd, []string{"git", "status"}) || in.Job.TimeoutSec != 60 {
		t.Fatalf("hook input = %+v", in)
	}
	list, _ := s.ListJobs(ListOpts{All: true})
	if len(list) != 0 {
		t.Fatalf("a denied submit created a job: %+v", list)
	}
}

func TestDecisionHookPatchTightensSubmit(t *testing.T) {
	t.Parallel()
	repo, _ := gitRepo(t)
	s := newWorktreeService(t, repo, t.TempDir())
	second := filepath.Join(t.TempDir(), "second.json")
	setDecisionHooks(s,
		decideHook(t, "night", `{"decision":"allow","reason":"after hours","patch":{"review":true,"tags_add":["night"],"timeout_sec":30,"title":"checked","acceptance_append":"- reviewed at night"}}`, ""),
		decideHook(t, "observer", `{"decision":"allow"}`, second),
	)
	j := submitAndWait(t, s, plainExecJob())
	if j.Status != StatusNeedsReview || !slices.Contains(j.Tags, "night") || j.TimeoutSec != 30 ||
		j.Title != "checked" || !strings.Contains(j.Acceptance, "- reviewed at night") {
		t.Fatalf("job = status %s tags %v timeout %d title %q acceptance %q", j.Status, j.Tags, j.TimeoutSec, j.Title, j.Acceptance)
	}
	// The second hook saw the first one's patch.
	if in := readHookInput(t, second); !in.Job.Review || !slices.Contains(in.Job.Tags, "night") || in.Job.TimeoutSec != 30 {
		t.Fatalf("second hook input = %+v", in.Job)
	}
	var decisions []string
	evs, _ := s.ListJobEvents(j.ID, 0)
	for _, e := range evs {
		if e.Type == EventJobDecisionHook {
			decisions = append(decisions, e.Detail)
		}
	}
	if len(decisions) != 2 || !strings.Contains(decisions[0], `"hook":"night"`) || !strings.Contains(decisions[0], `"review":true`) ||
		!strings.Contains(decisions[0], `"reason":"after hours"`) || !strings.Contains(decisions[1], `"hook":"observer"`) {
		t.Fatalf("decision events = %v", decisions)
	}
}

// Anything but a conservative answer is a failed run, handled by on_error.
func TestDecisionHookFailuresFollowOnError(t *testing.T) {
	t.Parallel()
	repo, _ := gitRepo(t)
	s := newWorktreeService(t, repo, t.TempDir())
	for name, hook := range map[string]config.DecisionHookConfig{
		"longer timeout":  decideHook(t, "h", `{"decision":"allow","patch":{"timeout_sec":99999}}`, ""),
		"review off":      decideHook(t, "h", `{"decision":"allow","patch":{"review":false}}`, ""),
		"other field":     decideHook(t, "h", `{"decision":"allow","patch":{"agent":"codex"}}`, ""),
		"unknown verdict": decideHook(t, "h", `{"decision":"maybe"}`, ""),
		"not json":        decideHook(t, "h", `allow`, ""),
		"deny with patch": decideHook(t, "h", `{"decision":"deny","patch":{"review":true}}`, ""),
		"exit 3":          {Name: "h", Points: []string{config.DecisionPointSubmit}, Command: []string{testcmd.Path(t), "exit", "3"}},
		"missing command": {Name: "h", Points: []string{config.DecisionPointSubmit}, Command: []string{filepath.Join(t.TempDir(), "nope")}},
	} {
		setDecisionHooks(s, hook)
		if _, err := s.Submit(plainExecJob()); !errors.Is(err, ErrDecisionDenied) || !strings.Contains(err.Error(), "the decision hook failed") {
			t.Errorf("%s with on_error deny: %v", name, err)
		}
		hook.OnError = config.DecisionOnErrorAllow
		setDecisionHooks(s, hook)
		j := submitAndWait(t, s, plainExecJob())
		if j.Status != StatusDone || j.TimeoutSec != 60 || j.RequireReview {
			t.Errorf("%s with on_error allow: status %s timeout %d review %v", name, j.Status, j.TimeoutSec, j.RequireReview)
		}
		if !hasSubsequence(eventTypes(t, s, j.ID), []string{EventJobSubmitted, EventJobDecisionHook}) {
			t.Errorf("%s: the failure was not recorded on the job", name)
		}
	}
}

// A hook may turn a job into a held one; the approval runs exactly that job without
// asking the hooks again.
func TestDecisionHookHoldsAndApprovalSkipsHooks(t *testing.T) {
	t.Parallel()
	repo, _ := gitRepo(t)
	s := newWorktreeService(t, repo, t.TempDir())
	setDecisionHooks(s, decideHook(t, "gate", `{"decision":"allow","patch":{"hold":true,"hold_reason":"needs a human","tags_add":["gated"]}}`, ""))
	held, err := s.Submit(plainExecJob())
	if err != nil {
		t.Fatal(err)
	}
	if held.Status != StatusAwaitingApproval || held.Hold == nil || held.Hold.Reason != "needs a human" {
		t.Fatalf("held = %s %+v", held.Status, held.Hold)
	}
	// Were the hooks asked again, this one would refuse the approved job.
	setDecisionHooks(s, decideHook(t, "gate", `{"decision":"deny","reason":"asked twice"}`, ""))
	if _, err := s.ApproveJob(held.ID, "bob", ""); err != nil {
		t.Fatalf("approve: %v", err)
	}
	j, _ := s.Wait(held.ID)
	if j.Status != StatusDone || !slices.Contains(j.Tags, "gated") {
		t.Fatalf("approved job = %s tags %v err %s", j.Status, j.Tags, j.Error)
	}
}

// gofer's own internal jobs only reach include_internal hooks.
func TestDecisionHookSkipsInternalJobs(t *testing.T) {
	t.Parallel()
	repo, _ := gitRepo(t)
	s := newWorktreeService(t, repo, t.TempDir())
	deny := decideHook(t, "strict", `{"decision":"deny","reason":"no"}`, "")
	setDecisionHooks(s, deny)
	internal := plainExecJob()
	internal.Tags = []string{TrackerSyncJobTag}
	if j := submitAndWait(t, s, internal); j.Status != StatusDone {
		t.Fatalf("internal job = %s %s", j.Status, j.Error)
	}
	// A worker re-entering a job the hub already decided does not ask again.
	reentry := plainExecJob()
	reentry.CredentialExternal = true
	if j := submitAndWait(t, s, reentry); j.Status != StatusDone {
		t.Fatalf("worker re-entry = %s %s", j.Status, j.Error)
	}
	deny.IncludeInternal = true
	setDecisionHooks(s, deny)
	if _, err := s.Submit(internal); !errors.Is(err, ErrDecisionDenied) {
		t.Fatalf("include_internal: %v", err)
	}
}

// job.deliver: a refusal fails the delivery (recorded, nothing merged); the hook is
// shown the plan and the job's commits.
func TestDecisionHookDeniesDelivery(t *testing.T) {
	t.Parallel()
	repo, _ := gitRepo(t)
	sha := payloadCommit(t, repo, "payload", "delivered.txt", "from the job\n")
	s := newWorktreeService(t, repo, t.TempDir())
	capture := filepath.Join(t.TempDir(), "in.json")
	setDecisionHooks(s, decideHook(t, "pr-check", `{"decision":"deny","reason":"body names an internal host"}`, capture, config.DecisionPointDeliver))
	j := submitAndWait(t, s, JobRequest{ProjectKey: "repo", Agent: "exec", Runner: "local", Deliver: "merge",
		Cmd: []string{"git", "-c", "user.email=t@e.x", "-c", "user.name=t", "cherry-pick", sha}, Cwd: ".", TimeoutSec: 60, Worktree: true,
		Title: "Deliver me"})
	s.WaitTerminalHooks(10 * time.Second)
	got, _ := s.Get(j.ID)
	if got.Delivery == nil || got.Delivery.State != "failed" || !strings.Contains(got.Delivery.Error, "pr-check: body names an internal host") {
		t.Fatalf("delivery = %+v", got.Delivery)
	}
	if _, err := os.Stat(filepath.Join(repo, "delivered.txt")); err == nil {
		t.Fatal("a refused delivery was merged")
	}
	b, err := os.ReadFile(capture)
	if err != nil {
		t.Fatal(err)
	}
	var in deliverHookInput
	if err := json.Unmarshal(b, &in); err != nil {
		t.Fatal(err)
	}
	if in.Point != config.DecisionPointDeliver || in.Delivery.JobID != j.ID || in.Delivery.Mode != "merge" ||
		in.Delivery.Title != "Deliver me" || len(in.Delivery.Commits) != 1 || in.Delivery.Remote != "origin" {
		t.Fatalf("hook input = %+v", in)
	}
	if !hasSubsequence(eventTypes(t, s, j.ID), []string{EventJobDecisionHook, EventJobDeliveryFailed}) {
		t.Fatalf("events = %v", eventTypes(t, s, j.ID))
	}
}

func TestDecisionHookRewritesDeliveryPlan(t *testing.T) {
	t.Parallel()
	repo, _ := gitRepo(t)
	s := newWorktreeService(t, repo, t.TempDir())
	setDecisionHooks(s,
		decideHook(t, "scrub", `{"decision":"allow","patch":{"body":"clean body","title":"Clean title","draft":true,"labels_add":["checked"]}}`, "", config.DecisionPointDeliver),
		decideHook(t, "bad", `{"decision":"allow","patch":{"remote_branch":"main"}}`, "", config.DecisionPointDeliver),
	)
	cfg := s.config()
	plan := delivery.Plan{Mode: "pr", Branch: "gofer/j", RemoteBranch: "gofer/j", Title: "t", Body: "secret 10.0.0.5", Labels: []string{"a"}}
	got, recs, err := s.decideDeliver(cfg, JobResult{ID: "j", ProjectKey: "repo"}, plan)
	// The second hook asked for something it may not change: on_error deny.
	if !errors.Is(err, ErrDecisionDenied) || len(recs) != 2 || recs[1].Error == "" {
		t.Fatalf("err=%v recs=%+v", err, recs)
	}
	s.cfg.Load().Server.DecisionHooks = s.cfg.Load().Server.DecisionHooks[:1]
	got, recs, err = s.decideDeliver(cfg, JobResult{ID: "j", ProjectKey: "repo"}, plan)
	if err != nil || got.Body != "clean body" || got.Title != "Clean title" || !got.Draft ||
		!slices.Equal(got.Labels, []string{"a", "checked"}) || got.RemoteBranch != "gofer/j" {
		t.Fatalf("plan = %+v err %v", got, err)
	}
	if !slices.Equal(plan.Labels, []string{"a"}) {
		t.Fatalf("the caller's plan was modified: %v", plan.Labels)
	}
	if recs[0].Patch["body"] != "rewritten" || recs[0].Patch["draft"] != true {
		t.Fatalf("record = %+v", recs[0])
	}
}

func TestTryDecisionHook(t *testing.T) {
	t.Parallel()
	capture := filepath.Join(t.TempDir(), "in.json")
	cfg := &config.Config{Server: config.ServerConfig{DecisionHooks: []config.DecisionHookConfig{
		decideHook(t, "ok", `{"decision":"allow","patch":{"review":true}}`, capture, config.DecisionPointSubmit, config.DecisionPointDeliver),
		decideHook(t, "loose", `{"decision":"allow","patch":{"draft":false}}`, "", config.DecisionPointDeliver),
	}}}
	tr, err := TryDecisionHook(cfg, "ok", "", []byte(`{"sample":1}`))
	if err != nil || tr.Point != config.DecisionPointSubmit || tr.Outcome != "allow" || tr.Error != "" || string(tr.Patch) != `{"review":true}` {
		t.Fatalf("trial = %+v err %v", tr, err)
	}
	if b, _ := os.ReadFile(capture); string(b) != `{"sample":1}` {
		t.Fatalf("the sample was not passed through: %s", b)
	}
	// review is not a delivery field.
	if tr, _ = TryDecisionHook(cfg, "ok", config.DecisionPointDeliver, []byte(`{}`)); tr.Outcome != "deny" || tr.Error == "" {
		t.Fatalf("deliver trial = %+v", tr)
	}
	if tr, _ = TryDecisionHook(cfg, "loose", "", []byte(`{}`)); tr.Outcome != "deny" || !strings.Contains(tr.Error, "draft") {
		t.Fatalf("loose trial = %+v", tr)
	}
	for _, bad := range []struct{ name, point, input string }{
		{"missing", "", `{}`}, {"loose", config.DecisionPointSubmit, `{}`}, {"ok", "", `not json`},
	} {
		if _, err := TryDecisionHook(cfg, bad.name, bad.point, []byte(bad.input)); err == nil {
			t.Errorf("%+v: no error", bad)
		}
	}
}

func TestDecisionHookSubmitShadow(t *testing.T) {
	t.Parallel()
	repo, _ := gitRepo(t)
	s := newWorktreeService(t, repo, t.TempDir())

	t.Run("deny and patch do not apply or short-circuit", func(t *testing.T) {
		second := filepath.Join(t.TempDir(), "second.json")
		deny := decideHook(t, "shadow-deny", `{"decision":"deny","reason":"would block"}`, "")
		deny.Mode = config.DecisionModeShadow
		patch := decideHook(t, "shadow-patch", `{"decision":"allow","reason":"would tighten","patch":{"review":true,"tags_add":["night"],"timeout_sec":30}}`, "")
		patch.Mode = config.DecisionModeShadow
		observer := decideHook(t, "observer", `{"decision":"allow"}`, second)
		setDecisionHooks(s, deny, patch, observer)

		j := submitAndWait(t, s, plainExecJob())
		assert.Eq(t, StatusDone, j.Status)
		assert.False(t, j.RequireReview)
		assert.False(t, slices.Contains(j.Tags, "night"))
		assert.Eq(t, 60, j.TimeoutSec)

		in := readHookInput(t, second)
		assert.False(t, in.Job.Review)
		assert.False(t, slices.Contains(in.Job.Tags, "night"))
		assert.Eq(t, 60, in.Job.TimeoutSec)

		var evDetails []map[string]any
		evs, err := s.ListJobEvents(j.ID, 0)
		assert.NoErr(t, err)
		for _, e := range evs {
			if e.Type == EventJobDecisionHook {
				var m map[string]any
				assert.NoErr(t, json.Unmarshal([]byte(e.Detail), &m))
				evDetails = append(evDetails, m)
			}
		}
		assert.Len(t, evDetails, 3)
		assert.Eq(t, "shadow-deny", evDetails[0]["hook"])
		assert.Eq(t, config.DecisionModeShadow, evDetails[0]["mode"])
		assert.Eq(t, config.DecisionModeShadow, evDetails[0]["decision"])
		assert.Eq(t, "deny", evDetails[0]["would_decide"])
		assert.Eq(t, "would block", evDetails[0]["reason"])
		assert.Eq(t, "shadow-patch", evDetails[1]["hook"])
		assert.Eq(t, config.DecisionModeShadow, evDetails[1]["mode"])
		assert.Eq(t, config.DecisionModeShadow, evDetails[1]["decision"])
		assert.Eq(t, "allow", evDetails[1]["would_decide"])
		patchMap, ok := evDetails[1]["patch"].(map[string]any)
		assert.True(t, ok)
		assert.Eq(t, true, patchMap["review"])
		assert.Eq(t, "observer", evDetails[2]["hook"])
		assert.Eq(t, "allow", evDetails[2]["decision"])
	})

	t.Run("errors and timeout with on_error deny never block", func(t *testing.T) {
		for name, hook := range map[string]config.DecisionHookConfig{
			"exit 3": {
				Name: "fail-exit", Points: []string{config.DecisionPointSubmit},
				Command: []string{testcmd.Path(t), "exit", "3"},
				Mode: config.DecisionModeShadow, OnError: config.DecisionOnErrorDeny,
			},
			"invalid patch": {
				Name: "fail-patch", Points: []string{config.DecisionPointSubmit},
				Command: []string{testcmd.Path(t), "decide", `{"decision":"allow","patch":{"review":false}}`},
				Mode: config.DecisionModeShadow, OnError: config.DecisionOnErrorDeny,
			},
			"timeout": {
				Name: "fail-timeout", Points: []string{config.DecisionPointSubmit},
				Command:    []string{testcmd.Path(t), "wait-file", filepath.Join(t.TempDir(), "never"), "10s"},
				TimeoutSec: 1, Mode: config.DecisionModeShadow, OnError: config.DecisionOnErrorDeny,
			},
		} {
			setDecisionHooks(s, hook)
			j := submitAndWait(t, s, plainExecJob())
			assert.Eq(t, StatusDone, j.Status, name)
			evs, err := s.ListJobEvents(j.ID, 0)
			assert.NoErr(t, err, name)
			found := false
			for _, e := range evs {
				if e.Type == EventJobDecisionHook {
					var m map[string]any
					assert.NoErr(t, json.Unmarshal([]byte(e.Detail), &m), name)
					assert.Eq(t, config.DecisionModeShadow, m["mode"], name)
					assert.Eq(t, config.DecisionModeShadow, m["decision"], name)
					assert.Eq(t, "deny", m["would_decide"], name)
					assert.NotEmpty(t, m["error"], name)
					found = true
				}
			}
			assert.True(t, found, name)
		}
	})
}

func TestDecisionHookDeliverShadow(t *testing.T) {
	t.Parallel()
	repo, _ := gitRepo(t)
	s := newWorktreeService(t, repo, t.TempDir())
	cfg := s.config()
	plan := delivery.Plan{Mode: "pr", Branch: "gofer/j", RemoteBranch: "gofer/j", Title: "Orig", Body: "orig body", Labels: []string{"a"}}

	deny := decideHook(t, "shadow-deny", `{"decision":"deny","reason":"blocked"}`, "", config.DecisionPointDeliver)
	deny.Mode = config.DecisionModeShadow
	patch := decideHook(t, "shadow-patch", `{"decision":"allow","patch":{"body":"new","title":"New","draft":true,"labels_add":["checked"]}}`, "", config.DecisionPointDeliver)
	patch.Mode = config.DecisionModeShadow
	bad := decideHook(t, "shadow-fail", `{"decision":"allow","patch":{"remote_branch":"main"}}`, "", config.DecisionPointDeliver)
	bad.Mode = config.DecisionModeShadow
	bad.OnError = config.DecisionOnErrorDeny
	exitErr := config.DecisionHookConfig{
		Name: "shadow-exit", Points: []string{config.DecisionPointDeliver},
		Command: []string{testcmd.Path(t), "exit", "2"},
		Mode: config.DecisionModeShadow, OnError: config.DecisionOnErrorDeny,
	}
	setDecisionHooks(s, deny, patch, bad, exitErr)

	got, recs, err := s.decideDeliver(cfg, JobResult{ID: "j1", ProjectKey: "repo"}, plan)
	assert.NoErr(t, err)
	assert.Eq(t, plan.Title, got.Title)
	assert.Eq(t, plan.Body, got.Body)
	assert.False(t, got.Draft)
	assert.True(t, slices.Equal(plan.Labels, got.Labels))
	assert.Len(t, recs, 4)

	assert.Eq(t, config.DecisionModeShadow, recs[0].Mode)
	assert.Eq(t, config.DecisionModeShadow, recs[0].Decision)
	assert.Eq(t, "deny", recs[0].WouldDecide)
	assert.Eq(t, "blocked", recs[0].Reason)

	assert.Eq(t, config.DecisionModeShadow, recs[1].Mode)
	assert.Eq(t, "allow", recs[1].WouldDecide)
	assert.Eq(t, "rewritten", recs[1].Patch["body"])
	assert.Eq(t, "rewritten", recs[1].Patch["title"])
	assert.Eq(t, true, recs[1].Patch["draft"])

	assert.Eq(t, config.DecisionModeShadow, recs[2].Mode)
	assert.Eq(t, "deny", recs[2].WouldDecide)
	assert.NotEmpty(t, recs[2].Error)

	assert.Eq(t, config.DecisionModeShadow, recs[3].Mode)
	assert.Eq(t, "deny", recs[3].WouldDecide)
	assert.NotEmpty(t, recs[3].Error)
}

func TestDecisionHookTextHelpers(t *testing.T) {
	t.Parallel()
	assert.Eq(t, "abc", clipDecisionText("abc", 10))
	assert.Eq(t, "你", clipDecisionText("你好", 4))
	long := strings.Repeat("x", decisionPromptMax+100)
	assert.Len(t, clipDecisionText(long, 0), decisionPromptMax)
	scrubbed := sanitizeDecisionText("token=sk-1234567890abcdefghijklmnop", 64)
	assert.False(t, strings.Contains(scrubbed, "sk-1234567890abcdefghijklmnop"))
}

func TestTryDecisionHookInteractionAndPermission(t *testing.T) {
	t.Parallel()
	interSample := []byte(`{"interaction":{"options":[{"id":"allow_once","value":"once","kind":"allow_once"},{"id":"allow_always","value":"always","kind":"allow_always"},{"id":"reject_once","value":"no","kind":"reject_once"}]}}`)
	permSample := []byte(`{"permission":{"suggestions":[{"index":0,"label":"Allow always"}]}}`)

	mkHook := func(name, point, resp string, mod func(*config.DecisionHookConfig)) config.DecisionHookConfig {
		h := decideHook(t, name, resp, "", point)
		if mod != nil {
			mod(&h)
		}
		return h
	}
	failHook := func(name, point string, mod func(*config.DecisionHookConfig)) config.DecisionHookConfig {
		h := config.DecisionHookConfig{Name: name, Points: []string{point}, Command: []string{testcmd.Path(t), "exit", "3"}, TimeoutSec: 5}
		if mod != nil {
			mod(&h)
		}
		return h
	}

	cfg := &config.Config{Server: config.ServerConfig{DecisionHooks: []config.DecisionHookConfig{
		mkHook("i-answer-id", config.DecisionPointInteraction, `{"decision":"answer","option_id":"allow_once","reason":"safe"}`, nil),
		mkHook("i-answer-val", config.DecisionPointInteraction, `{"decision":"answer","option_id":"once"}`, nil),
		mkHook("i-reject", config.DecisionPointInteraction, `{"decision":"reject","reason":"nope"}`, nil),
		mkHook("i-ask", config.DecisionPointInteraction, `{"decision":"ask"}`, nil),
		mkHook("i-bad-enum", config.DecisionPointInteraction, `{"decision":"allow"}`, nil),
		mkHook("i-empty-opt", config.DecisionPointInteraction, `{"decision":"answer"}`, nil),
		mkHook("i-unknown-opt", config.DecisionPointInteraction, `{"decision":"answer","option_id":"missing"}`, nil),
		mkHook("i-patch", config.DecisionPointInteraction, `{"decision":"ask","patch":{"review":true}}`, nil),
		mkHook("i-sugg", config.DecisionPointInteraction, `{"decision":"ask","suggestion_index":0}`, nil),
		mkHook("i-ask-opt", config.DecisionPointInteraction, `{"decision":"ask","option_id":"allow_once"}`, nil),
		mkHook("i-always-block", config.DecisionPointInteraction, `{"decision":"answer","option_id":"allow_always"}`, nil),
		mkHook("i-always-ok", config.DecisionPointInteraction, `{"decision":"answer","option_id":"allow_always"}`, func(h *config.DecisionHookConfig) { h.AllowPersistent = true }),
		mkHook("i-shadow-ok", config.DecisionPointInteraction, `{"decision":"answer","option_id":"allow_once"}`, func(h *config.DecisionHookConfig) { h.Mode = config.DecisionModeShadow }),
		mkHook("i-shadow-always", config.DecisionPointInteraction, `{"decision":"answer","option_id":"allow_always"}`, func(h *config.DecisionHookConfig) { h.Mode = config.DecisionModeShadow }),
		failHook("i-fail-default", config.DecisionPointInteraction, nil),
		failHook("i-fail-deny", config.DecisionPointInteraction, func(h *config.DecisionHookConfig) { h.OnError = config.DecisionOnErrorDeny }),
		failHook("i-shadow-fail-deny", config.DecisionPointInteraction, func(h *config.DecisionHookConfig) { h.Mode = config.DecisionModeShadow; h.OnError = config.DecisionOnErrorDeny }),

		mkHook("p-allow", config.DecisionPointSessionPermission, `{"decision":"allow","reason":"ok"}`, nil),
		mkHook("p-deny", config.DecisionPointSessionPermission, `{"decision":"deny","reason":"blocked"}`, nil),
		mkHook("p-ask", config.DecisionPointSessionPermission, `{"decision":"ask"}`, nil),
		mkHook("p-bad-opt", config.DecisionPointSessionPermission, `{"decision":"allow","option_id":"x"}`, nil),
		mkHook("p-bad-patch", config.DecisionPointSessionPermission, `{"decision":"allow","patch":{}}`, nil),
		mkHook("p-deny-sugg", config.DecisionPointSessionPermission, `{"decision":"deny","suggestion_index":0}`, nil),
		mkHook("p-neg-sugg", config.DecisionPointSessionPermission, `{"decision":"allow","suggestion_index":-1}`, nil),
		mkHook("p-always-block", config.DecisionPointSessionPermission, `{"decision":"allow","suggestion_index":0}`, nil),
		mkHook("p-always-ok", config.DecisionPointSessionPermission, `{"decision":"allow","suggestion_index":0}`, func(h *config.DecisionHookConfig) { h.AllowPersistent = true }),
		mkHook("p-always-oob", config.DecisionPointSessionPermission, `{"decision":"allow","suggestion_index":2}`, func(h *config.DecisionHookConfig) { h.AllowPersistent = true }),
		mkHook("p-shadow-ok", config.DecisionPointSessionPermission, `{"decision":"allow","suggestion_index":0}`, func(h *config.DecisionHookConfig) { h.AllowPersistent = true; h.Mode = config.DecisionModeShadow }),
		failHook("p-fail-default", config.DecisionPointSessionPermission, nil),
		failHook("p-shadow-fail-deny", config.DecisionPointSessionPermission, func(h *config.DecisionHookConfig) { h.Mode = config.DecisionModeShadow; h.OnError = config.DecisionOnErrorDeny }),

		mkHook("s-bad-opt", config.DecisionPointSubmit, `{"decision":"allow","option_id":"x"}`, nil),
		mkHook("s-bad-sugg", config.DecisionPointSubmit, `{"decision":"allow","suggestion_index":0}`, nil),
		mkHook("s-shadow-deny", config.DecisionPointSubmit, `{"decision":"deny","reason":"test"}`, func(h *config.DecisionHookConfig) { h.Mode = config.DecisionModeShadow }),
	}}}

	// job.interaction
	tr, err := TryDecisionHook(cfg, "i-answer-id", "", interSample)
	assert.NoErr(t, err)
	assert.Eq(t, "answer", tr.Outcome)
	assert.Eq(t, "allow_once", tr.OptionID)
	assert.Eq(t, config.DecisionModeEnforce, tr.Mode)
	assert.Empty(t, tr.Error)

	tr, err = TryDecisionHook(cfg, "i-answer-val", "", interSample)
	assert.NoErr(t, err)
	assert.Eq(t, "answer", tr.Outcome)
	assert.Eq(t, "once", tr.OptionID)

	for _, name := range []string{"i-reject", "i-ask"} {
		tr, err = TryDecisionHook(cfg, name, "", interSample)
		assert.NoErr(t, err, name)
		assert.Eq(t, strings.TrimPrefix(name, "i-"), tr.Outcome, name)
		assert.Empty(t, tr.Error, name)
	}
	for _, name := range []string{"i-bad-enum", "i-empty-opt", "i-unknown-opt", "i-patch", "i-sugg", "i-ask-opt", "i-always-block", "i-fail-default"} {
		tr, err = TryDecisionHook(cfg, name, "", interSample)
		assert.NoErr(t, err, name)
		assert.Eq(t, config.DecisionOnErrorAsk, tr.Outcome, name)
		assert.NotEmpty(t, tr.Error, name)
	}
	tr, err = TryDecisionHook(cfg, "i-always-ok", "", interSample)
	assert.NoErr(t, err)
	assert.Eq(t, "answer", tr.Outcome)
	assert.Empty(t, tr.Error)

	tr, err = TryDecisionHook(cfg, "i-fail-deny", "", interSample)
	assert.NoErr(t, err)
	assert.Eq(t, config.DecisionOnErrorDeny, tr.Outcome)
	assert.NotEmpty(t, tr.Error)

	tr, err = TryDecisionHook(cfg, "i-shadow-ok", "", interSample)
	assert.NoErr(t, err)
	assert.Eq(t, config.DecisionModeShadow, tr.Mode)
	assert.Eq(t, config.DecisionModeShadow, tr.Outcome)
	assert.Eq(t, "answer", tr.WouldDecide)
	assert.Eq(t, "allow_once", tr.OptionID)

	tr, err = TryDecisionHook(cfg, "i-shadow-always", "", interSample)
	assert.NoErr(t, err)
	assert.Eq(t, config.DecisionModeShadow, tr.Outcome)
	assert.Eq(t, config.DecisionOnErrorAsk, tr.WouldDecide)
	assert.NotEmpty(t, tr.Error)

	tr, err = TryDecisionHook(cfg, "i-shadow-fail-deny", "", interSample)
	assert.NoErr(t, err)
	assert.Eq(t, config.DecisionModeShadow, tr.Outcome)
	assert.Eq(t, config.DecisionOnErrorDeny, tr.WouldDecide)
	assert.NotEmpty(t, tr.Error)

	// session.permission
	for _, name := range []string{"p-allow", "p-deny", "p-ask"} {
		tr, err = TryDecisionHook(cfg, name, "", permSample)
		assert.NoErr(t, err, name)
		assert.Eq(t, strings.TrimPrefix(name, "p-"), tr.Outcome, name)
		assert.Empty(t, tr.Error, name)
	}
	for _, name := range []string{"p-bad-opt", "p-bad-patch", "p-deny-sugg", "p-neg-sugg", "p-always-block", "p-always-oob", "p-fail-default"} {
		tr, err = TryDecisionHook(cfg, name, "", permSample)
		assert.NoErr(t, err, name)
		assert.Eq(t, config.DecisionOnErrorAsk, tr.Outcome, name)
		assert.NotEmpty(t, tr.Error, name)
	}
	// allow_persistent: false blocks suggestion_index even when sample omits suggestions.
	tr, err = TryDecisionHook(cfg, "p-always-block", "", []byte(`{}`))
	assert.NoErr(t, err)
	assert.Eq(t, config.DecisionOnErrorAsk, tr.Outcome)
	assert.NotEmpty(t, tr.Error)

	// empty suggestions array rejects index 0 when allow_persistent: true.
	tr, err = TryDecisionHook(cfg, "p-always-ok", "", []byte(`{"permission":{"suggestions":[]}}`))
	assert.NoErr(t, err)
	assert.Eq(t, config.DecisionOnErrorAsk, tr.Outcome)
	assert.NotEmpty(t, tr.Error)

	tr, err = TryDecisionHook(cfg, "p-always-ok", "", permSample)
	assert.NoErr(t, err)
	assert.Eq(t, "allow", tr.Outcome)
	assert.Empty(t, tr.Error)
	assert.NotNil(t, tr.SuggestionIndex)
	assert.Eq(t, 0, *tr.SuggestionIndex)

	tr, err = TryDecisionHook(cfg, "p-shadow-ok", "", permSample)
	assert.NoErr(t, err)
	assert.Eq(t, config.DecisionModeShadow, tr.Mode)
	assert.Eq(t, config.DecisionModeShadow, tr.Outcome)
	assert.Eq(t, "allow", tr.WouldDecide)
	assert.NotNil(t, tr.SuggestionIndex)
	assert.Eq(t, 0, *tr.SuggestionIndex)

	tr, err = TryDecisionHook(cfg, "p-shadow-fail-deny", "", permSample)
	assert.NoErr(t, err)
	assert.Eq(t, config.DecisionModeShadow, tr.Outcome)
	assert.Eq(t, config.DecisionOnErrorDeny, tr.WouldDecide)
	assert.NotEmpty(t, tr.Error)

	// D1 rejects D2/D3 fields and supports shadow in TryDecisionHook.
	for _, name := range []string{"s-bad-opt", "s-bad-sugg"} {
		tr, err = TryDecisionHook(cfg, name, "", []byte(`{}`))
		assert.NoErr(t, err, name)
		assert.Eq(t, config.DecisionOnErrorDeny, tr.Outcome, name)
		assert.NotEmpty(t, tr.Error, name)
	}
	tr, err = TryDecisionHook(cfg, "s-shadow-deny", "", []byte(`{}`))
	assert.NoErr(t, err)
	assert.Eq(t, config.DecisionModeShadow, tr.Mode)
	assert.Eq(t, config.DecisionModeShadow, tr.Outcome)
	assert.Eq(t, "deny", tr.WouldDecide)
}
