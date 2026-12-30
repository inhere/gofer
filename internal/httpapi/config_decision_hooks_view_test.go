package httpapi

import (
	"testing"

	"github.com/gookit/goutil/x/assert"

	"github.com/inhere/gofer/internal/config"
)

func TestConfigDecisionHooksView(t *testing.T) {
	t.Parallel()
	hooks := []config.DecisionHookConfig{
		{
			Name:    "d1-default",
			Points:  []string{config.DecisionPointSubmit},
			Command: []string{"policy.py"},
		},
		{
			Name:            "d23-shadow",
			Points:          []string{config.DecisionPointInteraction, config.DecisionPointSessionPermission},
			Command:         []string{"perm.py"},
			Mode:            config.DecisionModeShadow,
			AllowPersistent: true,
			TimeoutSec:      15,
		},
		{
			Name:       "mixed-default",
			Points:     []string{config.DecisionPointSubmit, config.DecisionPointSessionPermission},
			Command:    []string{"mix.py"},
			TimeoutSec: 25,
		},
		{
			Name:    "d23-explicit-deny",
			Points:  []string{config.DecisionPointInteraction},
			Command: []string{"deny.py"},
			OnError: config.DecisionOnErrorDeny,
		},
		{
			Name:       "d2-max-timeout",
			Points:     []string{config.DecisionPointInteraction},
			Command:    []string{"slow.py"},
			TimeoutSec: 30,
		},
	}

	views := buildDecisionHookViews(hooks)
	assert.Len(t, views, 5)

	assert.Eq(t, "deny", views[0].OnError)
	assert.Eq(t, "enforce", views[0].Mode)
	assert.False(t, views[0].AllowPersistent)
	assert.Eq(t, config.DefaultDecisionHookTimeoutSec, views[0].TimeoutSec)

	assert.Eq(t, "ask", views[1].OnError)
	assert.Eq(t, "shadow", views[1].Mode)
	assert.True(t, views[1].AllowPersistent)
	assert.Eq(t, 15, views[1].TimeoutSec)

	assert.Eq(t, "default", views[2].OnError)
	assert.Eq(t, config.MaxSessionPermissionHookTimeoutSec, views[2].TimeoutSec)

	assert.Eq(t, "deny", views[3].OnError)

	assert.Eq(t, "ask", views[4].OnError)
	assert.Eq(t, 30, views[4].TimeoutSec)
}
