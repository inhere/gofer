package config

import (
	"testing"

	"github.com/gookit/goutil/x/assert"
)

// TestSetExecValueDecisionHooks writes server.decision_hooks through the exec path
// (PUT /v1/config/exec/server.decision_hooks), including the new mode /
// allow_persistent fields, and holds the resulting config to Validate's matrix.
func TestSetExecValueDecisionHooks(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string // error substring; "" means Validate must accept it
	}{
		{
			"d1 valid with mode and allow_persistent",
			`[{"name":"h1","points":["job.submit"],"command":["x"],"on_error":"allow","mode":"shadow","allow_persistent":true,"timeout_sec":10}]`,
			"",
		},
		{
			"d2 valid ask",
			`[{"name":"h2","points":["job.interaction"],"command":["x"],"on_error":"ask","timeout_sec":10}]`,
			"",
		},
		{
			"d3 valid at 15s",
			`[{"name":"h3","points":["session.permission"],"command":["x"],"timeout_sec":15}]`,
			"",
		},
		{
			"mixed default on_error",
			`[{"name":"h4","points":["job.submit","session.permission"],"command":["x"]}]`,
			"",
		},
		{
			"d1 ask rejected",
			`[{"name":"h5","points":["job.submit"],"command":["x"],"on_error":"ask"}]`,
			"on_error",
		},
		{
			"d2 allow rejected",
			`[{"name":"h6","points":["job.interaction"],"command":["x"],"on_error":"allow"}]`,
			"on_error",
		},
		{
			"mixed allow rejected",
			`[{"name":"h7","points":["job.submit","job.interaction"],"command":["x"],"on_error":"allow"}]`,
			"on_error",
		},
		{
			"mixed ask rejected",
			`[{"name":"h8","points":["job.deliver","session.permission"],"command":["x"],"on_error":"ask"}]`,
			"on_error",
		},
		{
			"mode rejected",
			`[{"name":"h9","points":["job.submit"],"command":["x"],"mode":"observe"}]`,
			"mode",
		},
		{
			"session.permission timeout rejected",
			`[{"name":"h10","points":["session.permission"],"command":["x"],"timeout_sec":16}]`,
			"timeout_sec",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &Config{}
			ApplyDefaults(cfg)
			assert.Require(t, assert.NoErr(t, SetExecValue(cfg, "server.decision_hooks", []byte(tc.raw))))
			err := Validate(cfg)
			if tc.want == "" {
				assert.NoErr(t, err)
				return
			}
			assert.Require(t, assert.Err(t, err))
			assert.StrContains(t, err.Error(), tc.want)
		})
	}

	t.Run("decoded fields survive SetExecValue", func(t *testing.T) {
		cfg := &Config{}
		ApplyDefaults(cfg)
		raw := `[{"name":"h1","points":["session.permission"],"command":["x"],"mode":"shadow","allow_persistent":true,"on_error":"deny","timeout_sec":12}]`
		assert.Require(t, assert.NoErr(t, SetExecValue(cfg, "server.decision_hooks", []byte(raw))))
		assert.Require(t, assert.Len(t, cfg.Server.DecisionHooks, 1))
		h := cfg.Server.DecisionHooks[0]
		assert.Eq(t, DecisionModeShadow, h.Mode)
		assert.True(t, h.AllowPersistent)
		assert.Eq(t, DecisionOnErrorDeny, h.OnError)
		assert.Eq(t, 12, h.TimeoutSec)
		assert.Eq(t, []string{DecisionPointSessionPermission}, h.Points)
		assert.NoErr(t, Validate(cfg))
	})
}
