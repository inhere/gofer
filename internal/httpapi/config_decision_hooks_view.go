package httpapi

import (
	"slices"
	"strings"
	"time"

	"github.com/inhere/gofer/internal/config"
)

type decisionHookView struct {
	Name            string   `json:"name"`
	Points          []string `json:"points"`
	Command         []string `json:"command"`
	Projects        []string `json:"projects"`
	Dir             string   `json:"dir"`
	EnvKeys         []string `json:"env_keys"`
	TimeoutSec      int      `json:"timeout_sec"`
	Mode            string   `json:"mode"`
	AllowPersistent bool     `json:"allow_persistent"`
	OnError         string   `json:"on_error"`
	IncludeInternal bool     `json:"include_internal"`
	Enabled         bool     `json:"enabled"`
}

func decisionHookOnErrorView(h config.DecisionHookConfig) string {
	if strings.TrimSpace(h.OnError) != "" {
		return h.OnError
	}
	hasD1, hasD23 := false, false
	for _, p := range h.Points {
		switch p {
		case config.DecisionPointSubmit, config.DecisionPointDeliver:
			hasD1 = true
		case config.DecisionPointInteraction, config.DecisionPointSessionPermission:
			hasD23 = true
		}
	}
	switch {
	case hasD1 && hasD23:
		return "default"
	case hasD23:
		return config.DecisionOnErrorAsk
	default:
		return config.DecisionOnErrorDeny
	}
}

func decisionHookTimeoutSec(h config.DecisionHookConfig) int {
	if slices.Contains(h.Points, config.DecisionPointSessionPermission) {
		return int(h.EffectiveTimeoutFor(config.DecisionPointSessionPermission) / time.Second)
	}
	return int(h.EffectiveTimeout() / time.Second)
}

func buildDecisionHookViews(hooks []config.DecisionHookConfig) []decisionHookView {
	out := make([]decisionHookView, 0, len(hooks))
	for _, h := range hooks {
		out = append(out, decisionHookView{
			Name:            h.Name,
			Points:          nonNil(h.Points),
			Command:         nonNil(h.Command),
			Projects:        nonNil(h.Projects),
			Dir:             h.Dir,
			EnvKeys:         h.EnvKeys(),
			TimeoutSec:      decisionHookTimeoutSec(h),
			Mode:            h.EffectiveMode(),
			AllowPersistent: h.AllowPersistent,
			OnError:         decisionHookOnErrorView(h),
			IncludeInternal: h.IncludeInternal,
			Enabled:         h.IsEnabled(),
		})
	}
	return out
}
