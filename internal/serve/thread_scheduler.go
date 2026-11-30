package serve

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/core"
	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/job"
	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/thread"
	"github.com/inhere/gofer/internal/trigger"
)

// startThreadScheduler assembles the external-thread scheduler over the job service and the
// roster and starts its recovery scan: events left pending by an earlier run are picked up,
// batches whose job or session turn ended meanwhile are settled. It listens to the job
// service for the end of a job and of a session turn. The caller stops it before the store
// closes (the deferred Stop runs ahead of cr.Close). can answers whether a caller holds a
// permission (the owner admission of a thread's jobs).
func startThreadScheduler(cr *core.Core, can trigger.PermissionFunc) *thread.Scheduler {
	adm := trigger.NewAdmission(cr.Config, cr.Jobs, can)
	ts := thread.New(thread.Deps{
		Store:    cr.Store,
		Host:     cr.Jobs,
		Seats:    thread.StoreSeats{Store: cr.Store},
		Lang:     func(project string) i18n.Lang { return cr.Config().LanguageFor(project) },
		Settings: func(t jobstore.Thread) thread.Params { return threadParams(cr.Config(), t) },
		JobRequest: func(t jobstore.Thread, input string, batch int64) (job.JobRequest, error) {
			return threadJobRequest(cr, adm, t, input, batch)
		},
	})
	cr.Jobs.OnTerminal(ts.JobTerminal)
	cr.Jobs.AddEventObserver(ts.JobEvent)
	ts.Start()
	return ts
}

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

// threadParams reads the dispatch rules of a thread from its trigger's `thread:` block, on
// every call, so a reloaded configuration applies to the next batch.
func threadParams(cfg *config.Config, t jobstore.Thread) thread.Params {
	tc, ok := triggerOf(cfg, t.Source)
	if !ok || tc.Thread == nil {
		return thread.Params{}
	}
	th := tc.Thread
	return thread.Params{MergeWindowSec: th.MergeWindowSec, CooldownSec: th.CooldownSec, MaxDispatchPerDay: th.MaxDispatchPerDay, IdleCloseHours: th.IdleCloseHours}
}

// threadJobRequest builds the one-off job of a batch from the thread's trigger: its
// template, the variables of the batch's newest event, the owner caller as the origin, and
// the annotated batch text as the prompt appended after the template body. The owner is
// admitted again here (permission and ceiling), as a trigger's own submit is.
func threadJobRequest(cr *core.Core, adm *trigger.Admission, t jobstore.Thread, input string, batch int64) (job.JobRequest, error) {
	tc, ok := triggerOf(cr.Config(), t.Source)
	if !ok || !tc.Enabled {
		return job.JobRequest{}, fmt.Errorf("thread %s: trigger %q is not available", t.ID, t.Source)
	}
	owner := strings.TrimSpace(tc.OwnerCaller)
	if err := adm.CheckOwner(owner); err != nil {
		return job.JobRequest{}, err
	}
	var vars map[string]string
	if evs, err := cr.Store.ListThreadEvents(t.ID, jobstore.ThreadEventDispatched); err == nil {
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
