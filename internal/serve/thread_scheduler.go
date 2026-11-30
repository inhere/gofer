package serve

import (
	"github.com/inhere/gofer/internal/core"
	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/thread"
)

// startThreadScheduler assembles the external-thread scheduler over the job service and the
// roster and starts its recovery scan: events left pending by an earlier run are picked up,
// batches whose job or session turn ended meanwhile are settled. It listens to the job
// service for the end of a job and of a session turn. The caller stops it before the store
// closes (the deferred Stop runs ahead of cr.Close).
func startThreadScheduler(cr *core.Core) *thread.Scheduler {
	ts := thread.New(thread.Deps{
		Store: cr.Store,
		Host:  cr.Jobs,
		Seats: thread.StoreSeats{Store: cr.Store},
		Lang:  func(project string) i18n.Lang { return cr.Config().LanguageFor(project) },
	})
	cr.Jobs.OnTerminal(ts.JobTerminal)
	cr.Jobs.AddEventObserver(ts.JobEvent)
	ts.Start()
	return ts
}
