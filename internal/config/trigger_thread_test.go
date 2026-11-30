package config

import (
	"strings"
	"testing"
)

func TestTriggerThreadValidation(t *testing.T) {
	gen := func(th TriggerThreadConfig) *Config {
		return validTrigger(func(tc *TriggerConfig) { tc.Thread = &th })
	}
	im := func(th TriggerThreadConfig) *Config {
		return validTrigger(func(tc *TriggerConfig) {
			tc.Provider = TriggerProviderDingTalk
			tc.Thread = &th
		})
	}
	gh := func(th TriggerThreadConfig) *Config {
		return validTrigger(func(tc *TriggerConfig) {
			tc.Provider = TriggerProviderGitHub
			tc.GitHub.Events = []string{"issue_comment"}
			tc.Thread = &th
		})
	}
	good := map[string]*Config{
		"generic with key":     gen(TriggerThreadConfig{Key: "{{body.id}}"}),
		"generic header ref":   gen(TriggerThreadConfig{Key: "x-{{ header.X-Id }}"}),
		"seat owner":           gen(TriggerThreadConfig{Key: "k", Owner: "seat:reviewer"}),
		"session owner":        gen(TriggerThreadConfig{Key: "k", Owner: "session:s-1"}),
		"explicit job":         gen(TriggerThreadConfig{Key: "k", Owner: "job"}),
		"im default key":       im(TriggerThreadConfig{}),
		"github default key":   gh(TriggerThreadConfig{}),
		"github explicit":      gh(TriggerThreadConfig{Key: "{{github.number}}"}),
		"switches off":         gen(TriggerThreadConfig{Key: "k", MergeWindowSec: -1, MaxDispatchPerDay: -1}),
		"numbers at the bound": gen(TriggerThreadConfig{Key: "k", IdleCloseHours: MaxThreadIdleCloseHours, MergeWindowSec: MaxThreadMergeWindowSec, CooldownSec: MaxThreadCooldownSec, MaxDispatchPerDay: MaxThreadDispatchPerDay}),
	}
	for name, cfg := range good {
		if err := validateTriggers(cfg); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	bad := map[string]struct {
		cfg  *Config
		want string
	}{
		"generic without key": {gen(TriggerThreadConfig{}), "thread.key is required"},
		"owner shape":         {gen(TriggerThreadConfig{Key: "k", Owner: "team:x"}), "thread.owner"},
		"seat without name":   {gen(TriggerThreadConfig{Key: "k", Owner: "seat:"}), "thread.owner"},
		"seat with space":     {gen(TriggerThreadConfig{Key: "k", Owner: "seat:a b"}), "thread.owner"},
		"idle negative":       {gen(TriggerThreadConfig{Key: "k", IdleCloseHours: -1}), "idle_close_hours"},
		"idle over":           {gen(TriggerThreadConfig{Key: "k", IdleCloseHours: MaxThreadIdleCloseHours + 1}), "idle_close_hours"},
		"window below -1":     {gen(TriggerThreadConfig{Key: "k", MergeWindowSec: -2}), "merge_window_sec"},
		"window over":         {gen(TriggerThreadConfig{Key: "k", MergeWindowSec: MaxThreadMergeWindowSec + 1}), "merge_window_sec"},
		"cooldown negative":   {gen(TriggerThreadConfig{Key: "k", CooldownSec: -1}), "cooldown_sec"},
		"cap over":            {gen(TriggerThreadConfig{Key: "k", MaxDispatchPerDay: MaxThreadDispatchPerDay + 1}), "max_dispatch_per_day"},
		"bad generic ref":     {gen(TriggerThreadConfig{Key: "{{nope}}"}), "thread.key"},
		"github foreign ref":  {gh(TriggerThreadConfig{Key: "{{body.number}}"}), "github.<field>"},
		"im foreign ref":      {im(TriggerThreadConfig{Key: "{{body.x}}"}), "im.<field>"},
		"unbalanced braces":   {gen(TriggerThreadConfig{Key: "{{body.id"}), "unbalanced"},
		"key too long":        {gen(TriggerThreadConfig{Key: strings.Repeat("a", MaxThreadKeyBytes+1)}), "longer than"},
	}
	for name, c := range bad {
		err := validateTriggers(c.cfg)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want containing %q", name, err, c.want)
		}
		if err != nil && !strings.Contains(err.Error(), "server.triggers[0].thread") {
			t.Errorf("%s: error does not name the path: %v", name, err)
		}
	}
}

func TestTriggerThreadDefaults(t *testing.T) {
	var th TriggerThreadConfig
	if th.ThreadOwner() != "job" || th.ThreadIdleCloseHours() != DefaultThreadIdleCloseHours {
		t.Fatalf("defaults: %q %d", th.ThreadOwner(), th.ThreadIdleCloseHours())
	}
	tc := TriggerConfig{Provider: TriggerProviderFeishu, Thread: &th}
	if tc.ThreadKeyTemplate() != DefaultIMThreadKey {
		t.Fatalf("im key = %q", tc.ThreadKeyTemplate())
	}
	tc.Provider = TriggerProviderGitHub
	if tc.ThreadKeyTemplate() != DefaultGitHubThreadKey {
		t.Fatalf("github key = %q", tc.ThreadKeyTemplate())
	}
	tc.Provider = ""
	if tc.ThreadKeyTemplate() != "" {
		t.Fatalf("generic default key = %q", tc.ThreadKeyTemplate())
	}
	tc.Thread = nil
	if tc.ThreadKeyTemplate() != "" {
		t.Fatal("no thread block must have no key")
	}
}

func TestTriggerCloneCopiesThread(t *testing.T) {
	tc := TriggerConfig{Name: "a", Thread: &TriggerThreadConfig{Key: "k"}}
	cl := tc.Clone()
	cl.Thread.Key = "changed"
	if tc.Thread.Key != "k" {
		t.Fatal("Clone shares the thread block")
	}
}

func TestTriggerThreadFieldsFollowTheTriggersEntry(t *testing.T) {
	for _, p := range []string{"server.triggers.*.thread", "server.triggers.*.thread.key", "server.triggers.*.thread.owner", "server.triggers.*.thread.max_dispatch_per_day"} {
		fp, _, ok := FieldPlacementFor(p)
		if !ok {
			t.Fatalf("%s has no placement", p)
		}
		parent, _, _ := FieldPlacementFor("server.triggers")
		if fp.Owner != parent.Owner || fp.Timing != parent.Timing {
			t.Errorf("%s placement %+v differs from server.triggers %+v", p, fp, parent)
		}
	}
}
