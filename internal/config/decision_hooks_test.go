package config

import (
	"strings"
	"testing"
	"time"

	yaml "github.com/goccy/go-yaml"
	"github.com/gookit/goutil/x/assert"
)

func TestDecisionHooksDecodeDefaultsAndMatch(t *testing.T) {
	const src = `
server:
  decision_hooks:
    - name: no-push
      points: [job.submit]
      command: ["python3", "policy.py"]
      projects: [proj-a]
      env: {POLICY: x}
    - name: pr-check
      points: [job.deliver, job.submit]
      command: [check]
      timeout_sec: 20
      on_error: allow
      include_internal: true
    - name: paused
      points: [job.submit]
      command: [x]
      enabled: false
`
	cfg := &Config{}
	assert.Require(t, assert.NoErr(t, yaml.Unmarshal([]byte(src), cfg)))
	ApplyDefaults(cfg)
	assert.Require(t, assert.NoErr(t, validate(cfg)))
	assert.Require(t, assert.Len(t, cfg.Server.DecisionHooks, 3))

	h := cfg.Server.DecisionHooks[0]
	assert.Eq(t, 5*time.Second, h.EffectiveTimeout())
	assert.Eq(t, DecisionOnErrorDeny, h.EffectiveOnError())
	assert.Eq(t, []string{"POLICY"}, h.EnvKeys())
	assert.Eq(t, 20*time.Second, cfg.Server.DecisionHooks[1].EffectiveTimeout())
	assert.Eq(t, DecisionOnErrorAllow, cfg.Server.DecisionHooks[1].EffectiveOnError())

	names := func(hs []DecisionHookConfig) []string {
		var out []string
		for _, h := range hs {
			out = append(out, h.Name)
		}
		return out
	}
	// Config order, project filter, disabled hooks skipped.
	assert.Eq(t, []string{"no-push", "pr-check"}, names(cfg.DecisionHooksFor(DecisionPointSubmit, "proj-a", false)))
	assert.Eq(t, []string{"pr-check"}, names(cfg.DecisionHooksFor(DecisionPointSubmit, "proj-b", false)))
	assert.Eq(t, []string{"pr-check"}, names(cfg.DecisionHooksFor(DecisionPointDeliver, "proj-a", false)))
	// Internal jobs only reach include_internal hooks.
	assert.Eq(t, []string{"pr-check"}, names(cfg.DecisionHooksFor(DecisionPointSubmit, "proj-a", true)))

	// Clone is deep.
	c := cfg.Clone()
	c.Server.DecisionHooks[0].Command[0] = "changed"
	c.Server.DecisionHooks[0].Env["POLICY"] = "changed"
	assert.Eq(t, "python3", cfg.Server.DecisionHooks[0].Command[0])
	assert.Eq(t, "x", cfg.Server.DecisionHooks[0].Env["POLICY"])
}

func TestDecisionHooksValidation(t *testing.T) {
	for _, tc := range []struct {
		hook DecisionHookConfig
		want string
	}{
		{DecisionHookConfig{Name: "bad name", Points: []string{DecisionPointSubmit}, Command: []string{"x"}}, "name"},
		{DecisionHookConfig{Name: "a", Points: []string{DecisionPointSubmit}}, "command is required"},
		{DecisionHookConfig{Name: "a", Command: []string{"x"}}, "points is required"},
		{DecisionHookConfig{Name: "a", Points: []string{"job.unknown"}, Command: []string{"x"}}, "unknown point"},
		{DecisionHookConfig{Name: "a", Points: []string{DecisionPointSubmit}, Command: []string{"x"}, TimeoutSec: 31}, "timeout_sec"},
		{DecisionHookConfig{Name: "a", Points: []string{DecisionPointSubmit}, Command: []string{"x"}, OnError: "ask"}, "on_error"},
		{DecisionHookConfig{Name: "a", Points: []string{DecisionPointSubmit}, Command: []string{"x"}, Env: map[string]string{"A=B": "1"}}, "env"},
	} {
		err := validateDecisionHooks([]DecisionHookConfig{tc.hook})
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%+v: err = %v, want %q", tc.hook, err, tc.want)
		}
	}
	dup := DecisionHookConfig{Name: "a", Points: []string{DecisionPointSubmit}, Command: []string{"x"}}
	if err := validateDecisionHooks([]DecisionHookConfig{dup, dup}); err == nil || !strings.Contains(err.Error(), "duplicated") {
		t.Errorf("duplicate: %v", err)
	}
}

// TestDecisionHooksOnErrorMatrix covers every point combination against every
// on_error value (design §1 table).
func TestDecisionHooksOnErrorMatrix(t *testing.T) {
	type combo struct {
		name   string
		points []string
		allow  map[string]bool
	}
	d1 := map[string]bool{"": true, DecisionOnErrorDeny: true, DecisionOnErrorAllow: true}
	d23 := map[string]bool{"": true, DecisionOnErrorAsk: true, DecisionOnErrorDeny: true}
	mixed := map[string]bool{"": true, DecisionOnErrorDeny: true}
	combos := []combo{
		{"d1-submit", []string{DecisionPointSubmit}, d1},
		{"d1-deliver", []string{DecisionPointDeliver}, d1},
		{"d2-interaction", []string{DecisionPointInteraction}, d23},
		{"d3-permission", []string{DecisionPointSessionPermission}, d23},
		{"mixed-submit-permission", []string{DecisionPointSubmit, DecisionPointSessionPermission}, mixed},
		{"mixed-deliver-interaction", []string{DecisionPointDeliver, DecisionPointInteraction}, mixed},
		{"mixed-all", []string{DecisionPointSubmit, DecisionPointDeliver, DecisionPointInteraction, DecisionPointSessionPermission}, mixed},
	}
	values := []string{"", DecisionOnErrorDeny, DecisionOnErrorAllow, DecisionOnErrorAsk, "bogus"}
	for _, c := range combos {
		for _, v := range values {
			t.Run(c.name+"/"+v, func(t *testing.T) {
				h := DecisionHookConfig{Name: "a", Points: c.points, Command: []string{"x"}, OnError: v}
				err := validateDecisionHooks([]DecisionHookConfig{h})
				if c.allow[v] {
					assert.NoErr(t, err)
					return
				}
				assert.Require(t, assert.Err(t, err))
				assert.StrContains(t, err.Error(), "on_error")
			})
		}
	}
}

func TestDecisionHooksModeAndPersistent(t *testing.T) {
	for _, mode := range []string{"", DecisionModeEnforce, DecisionModeShadow} {
		h := DecisionHookConfig{Name: "a", Points: []string{DecisionPointSubmit}, Command: []string{"x"}, Mode: mode}
		assert.NoErr(t, validateDecisionHooks([]DecisionHookConfig{h}))
	}
	bad := DecisionHookConfig{Name: "a", Points: []string{DecisionPointSubmit}, Command: []string{"x"}, Mode: "observe"}
	err := validateDecisionHooks([]DecisionHookConfig{bad})
	assert.Require(t, assert.Err(t, err))
	assert.StrContains(t, err.Error(), "mode")

	const src = `
server:
  decision_hooks:
    - name: shadow-perm
      points: [session.permission]
      command: [x]
      mode: shadow
      allow_persistent: true
      on_error: ask
`
	cfg := &Config{}
	assert.Require(t, assert.NoErr(t, yaml.Unmarshal([]byte(src), cfg)))
	ApplyDefaults(cfg)
	assert.Require(t, assert.NoErr(t, validate(cfg)))
	h := cfg.Server.DecisionHooks[0]
	assert.Eq(t, DecisionModeShadow, h.Mode)
	assert.True(t, h.AllowPersistent)
	assert.Eq(t, DecisionOnErrorAsk, h.OnError)
	assert.True(t, h.IsShadow())
}

func TestDecisionHooksTimeoutBounds(t *testing.T) {
	cases := []struct {
		name    string
		point   string
		timeout int
		wantErr bool
	}{
		{"d1 0 ok", DecisionPointSubmit, 0, false},
		{"d1 30 ok", DecisionPointSubmit, MaxDecisionHookTimeoutSec, false},
		{"d1 31 err", DecisionPointSubmit, MaxDecisionHookTimeoutSec + 1, true},
		{"d1 -1 err", DecisionPointSubmit, -1, true},
		{"d2 30 ok", DecisionPointInteraction, MaxDecisionHookTimeoutSec, false},
		{"d2 31 err", DecisionPointInteraction, MaxDecisionHookTimeoutSec + 1, true},
		{"d3 15 ok", DecisionPointSessionPermission, MaxSessionPermissionHookTimeoutSec, false},
		{"d3 16 err", DecisionPointSessionPermission, MaxSessionPermissionHookTimeoutSec + 1, true},
		{"mixed 15 ok", DecisionPointSubmit, 15, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			points := []string{tc.point}
			if tc.name == "mixed 15 ok" {
				points = append(points, DecisionPointSessionPermission)
			}
			h := DecisionHookConfig{Name: "a", Points: points, Command: []string{"x"}, TimeoutSec: tc.timeout}
			err := validateDecisionHooks([]DecisionHookConfig{h})
			if tc.wantErr {
				assert.Require(t, assert.Err(t, err))
				assert.StrContains(t, err.Error(), "timeout_sec")
				return
			}
			assert.NoErr(t, err)
		})
	}
	// session.permission mixed with D1 still enforces the 15s ceiling.
	mixed := DecisionHookConfig{Name: "a", Points: []string{DecisionPointSubmit, DecisionPointSessionPermission}, Command: []string{"x"}, TimeoutSec: 16}
	err := validateDecisionHooks([]DecisionHookConfig{mixed})
	assert.Require(t, assert.Err(t, err))
	assert.StrContains(t, err.Error(), "timeout_sec")
}

func TestDecisionHooksEffectiveHelpers(t *testing.T) {
	var h DecisionHookConfig
	assert.Eq(t, DecisionModeEnforce, h.EffectiveMode())
	assert.False(t, h.IsShadow())
	assert.Eq(t, DecisionModeShadow, DecisionHookConfig{Mode: DecisionModeShadow}.EffectiveMode())
	assert.True(t, DecisionHookConfig{Mode: DecisionModeShadow}.IsShadow())
	assert.Eq(t, DecisionModeEnforce, DecisionHookConfig{Mode: DecisionModeEnforce}.EffectiveMode())
	assert.False(t, DecisionHookConfig{Mode: DecisionModeEnforce}.IsShadow())

	// Empty on_error defaults per point: D1 deny, D2/D3 ask.
	assert.Eq(t, DecisionOnErrorDeny, h.EffectiveOnErrorFor(DecisionPointSubmit))
	assert.Eq(t, DecisionOnErrorDeny, h.EffectiveOnErrorFor(DecisionPointDeliver))
	assert.Eq(t, DecisionOnErrorAsk, h.EffectiveOnErrorFor(DecisionPointInteraction))
	assert.Eq(t, DecisionOnErrorAsk, h.EffectiveOnErrorFor(DecisionPointSessionPermission))
	assert.Eq(t, DecisionOnErrorDeny, h.EffectiveOnError())
	// Explicit on_error wins for every point.
	for _, oe := range []string{DecisionOnErrorDeny, DecisionOnErrorAsk} {
		set := DecisionHookConfig{OnError: oe}
		assert.Eq(t, oe, set.EffectiveOnErrorFor(DecisionPointSubmit))
		assert.Eq(t, oe, set.EffectiveOnErrorFor(DecisionPointInteraction))
		assert.Eq(t, oe, set.EffectiveOnErrorFor(DecisionPointSessionPermission))
	}
	assert.Eq(t, DecisionOnErrorAllow, DecisionHookConfig{OnError: DecisionOnErrorAllow}.EffectiveOnErrorFor(DecisionPointSubmit))

	// EffectiveTimeoutFor defaults, point ceiling and cap.
	assert.Eq(t, 5*time.Second, h.EffectiveTimeoutFor(DecisionPointSubmit))
	assert.Eq(t, 5*time.Second, h.EffectiveTimeoutFor(DecisionPointSessionPermission))
	twenty := DecisionHookConfig{TimeoutSec: 20}
	assert.Eq(t, 20*time.Second, twenty.EffectiveTimeoutFor(DecisionPointSubmit))
	assert.Eq(t, 20*time.Second, twenty.EffectiveTimeoutFor(DecisionPointDeliver))
	assert.Eq(t, 20*time.Second, twenty.EffectiveTimeoutFor(DecisionPointInteraction))
	assert.Eq(t, 15*time.Second, twenty.EffectiveTimeoutFor(DecisionPointSessionPermission))
	forty := DecisionHookConfig{TimeoutSec: 40}
	assert.Eq(t, 30*time.Second, forty.EffectiveTimeoutFor(DecisionPointSubmit))
	assert.Eq(t, 30*time.Second, forty.EffectiveTimeoutFor(DecisionPointInteraction))
	assert.Eq(t, 15*time.Second, forty.EffectiveTimeoutFor(DecisionPointSessionPermission))
	assert.Eq(t, 30*time.Second, forty.EffectiveTimeout())
}

func TestDecisionHooksCloneKeepsNewFields(t *testing.T) {
	on := true
	src := &Config{Server: ServerConfig{DecisionHooks: []DecisionHookConfig{{
		Name: "a", Points: []string{DecisionPointInteraction}, Command: []string{"x", "y"},
		Mode: DecisionModeShadow, AllowPersistent: true, TimeoutSec: 10,
		OnError: DecisionOnErrorAsk, Enabled: &on,
	}}}}
	cl := src.Clone()
	assert.Require(t, assert.Len(t, cl.Server.DecisionHooks, 1))
	h := cl.Server.DecisionHooks[0]
	assert.Eq(t, DecisionModeShadow, h.Mode)
	assert.True(t, h.AllowPersistent)
	assert.Eq(t, DecisionOnErrorAsk, h.OnError)
	assert.Eq(t, 10, h.TimeoutSec)
	// Slices stay independent of the source.
	cl.Server.DecisionHooks[0].Points[0] = DecisionPointSubmit
	cl.Server.DecisionHooks[0].Command[0] = "changed"
	*cl.Server.DecisionHooks[0].Enabled = false
	orig := src.Server.DecisionHooks[0]
	assert.Eq(t, DecisionPointInteraction, orig.Points[0])
	assert.Eq(t, "x", orig.Command[0])
	assert.True(t, orig.IsEnabled())
}
