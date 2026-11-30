package trigger

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/job"
	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/thread"
)

// triggerOf finds the trigger a thread's source names.
func triggerOf(cfg *config.Config, source string) (config.TriggerConfig, bool) {
	if cfg == nil {
		return config.TriggerConfig{}, false
	}
	for _, tc := range cfg.Server.Triggers {
		if tc.Name == source {
			return tc, true
		}
	}
	return config.TriggerConfig{}, false
}

// ThreadSettings returns the scheduler's per-thread rule lookup: the dispatch rules come
// from the `thread:` block of the trigger the thread belongs to, read from the live
// configuration on every call, so a reload applies to the next batch. A thread whose source
// is not a trigger (or has no block) gets the defaults.
func ThreadSettings(cfg func() *config.Config) func(jobstore.Thread) thread.Params {
	return func(t jobstore.Thread) thread.Params {
		tc, ok := triggerOf(cfg(), t.Source)
		if !ok || tc.Thread == nil {
			return thread.Params{}
		}
		th := tc.Thread
		return thread.Params{MergeWindowSec: th.MergeWindowSec, CooldownSec: th.CooldownSec, MaxDispatchPerDay: th.MaxDispatchPerDay, IdleCloseHours: th.IdleCloseHours}
	}
}

// ThreadsConfigured returns the check of whether any trigger of the live configuration has
// a `thread:` block (read on every call, so a reload applies to the next event).
func ThreadsConfigured(cfg func() *config.Config) func() bool {
	return func() bool {
		c := cfg()
		if c == nil {
			return false
		}
		for _, tc := range c.Server.Triggers {
			if tc.Thread != nil {
				return true
			}
		}
		return false
	}
}

// ThreadJobRequest returns the scheduler's builder of the one-off job of a batch: the
// thread's trigger template, the variables of the batch's newest event, the owner caller as
// the origin (admitted again here, as a trigger's own submit is), and the annotated batch
// text as the prompt that goes after the template body. The request id is left to the
// scheduler (its per-batch idempotency key).
func ThreadJobRequest(cfg func() *config.Config, store *jobstore.Store, adm *Admission) func(t jobstore.Thread, input string, batch int64) (job.JobRequest, error) {
	return func(t jobstore.Thread, input string, batch int64) (job.JobRequest, error) {
		tc, ok := triggerOf(cfg(), t.Source)
		if !ok || !tc.Enabled {
			return job.JobRequest{}, fmt.Errorf("thread %s: trigger %q is not available", t.ID, t.Source)
		}
		owner := strings.TrimSpace(tc.OwnerCaller)
		if err := adm.CheckOwner(owner); err != nil {
			return job.JobRequest{}, err
		}
		var vars map[string]string
		if evs, err := store.ListThreadEvents(t.ID, jobstore.ThreadEventDispatched); err == nil {
			for i := len(evs) - 1; i >= 0; i-- {
				if evs[i].Batch != batch {
					continue
				}
				var p struct {
					Vars map[string]string `json:"vars"`
				}
				if json.Unmarshal([]byte(evs[i].Payload), &p) == nil {
					vars = p.Vars
				}
				break
			}
		}
		return job.JobRequest{ProjectKey: tc.Project, Template: tc.Template, TemplateVars: vars, Prompt: input, OriginCaller: owner, Channel: "trigger"}, nil
	}
}
