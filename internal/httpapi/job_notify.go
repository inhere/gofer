package httpapi

import (
	"strings"
	"time"

	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/job"
	"github.com/inhere/gofer/internal/sessionrelay"
)

// job_notify.go is the thin projection between a finished job and the session
// relay's end-notification (gofer-3db4). The DECISION (whether a job notifies at
// all, and which session it may name) is made at submit time by internal/job and
// the delivery is sessionrelay's; the assembly layer only maps the job's own
// fields onto the relay's notice, exactly as it does for the takeover release
// above it in server.go.

// jobNotifyTarget is the session a finished job must tell, or "" when this job
// never asked for an end notification. An explicit NotifySession wins over the
// source session (the CLI's env-detected session, a supervisor somewhere else, a
// continuation whose source link was dropped).
func jobNotifyTarget(r job.JobResult) string {
	if job.IsSkippedScheduleRun(r) {
		return "" // the run reported skip: nothing new to tell the sender
	}
	if !r.Notify && strings.TrimSpace(r.NotifySession) == "" {
		return ""
	}
	if sid := strings.TrimSpace(r.NotifySession); sid != "" {
		return sid
	}
	return strings.TrimSpace(r.SourceSessionID)
}

// jobNotifyDuration is the wall-clock run time the notice states: zero when the
// job never recorded a start (a job that ended without running), never negative.
func jobNotifyDuration(r job.JobResult) time.Duration {
	if r.StartedAt <= 0 || r.EndedAt < r.StartedAt {
		return 0
	}
	return time.Duration(r.EndedAt-r.StartedAt) * time.Second
}

// jobEndedNoticeOf projects a finished job onto the relay's notice for target.
func jobEndedNoticeOf(jobs *job.Service, r job.JobResult, target string) sessionrelay.JobEndedNotice {
	return sessionrelay.JobEndedNotice{
		TargetSession: target, JobID: r.ID, Title: r.Title, Status: r.Status,
		ExitCode: r.ExitCode, WrapUp: r.WrapUp, Duration: jobNotifyDuration(r),
		// 执行机：会话收到通知时要知道这个 job 在哪台机器上跑的（gofer-okz3 ④）。
		Runner:          config.RunnerDisplayName(r.Runner),
		FollowUpPending: jobs.PendingFollowUpCount(r.ID),
	}
}

// RecoverJobEndNotices re-arms, after a start, the end notices a restart interrupted:
// a watch whose job has already ended and that asked for a notice (notify /
// notify_session naming exactly that session) still owes the session its message.
// Watches of jobs still running, or of jobs that never asked, are left to the hook.
func (s *Server) RecoverJobEndNotices() int {
	if s.relay == nil || s.jobs == nil {
		return 0
	}
	return s.relay.RecoverJobEndNotices(func(sessionID, jobID string) (sessionrelay.JobEndedNotice, bool) {
		r, ok := s.jobs.Get(jobID)
		if !ok || !job.IsFinished(r.Status) || jobNotifyTarget(r) != sessionID {
			return sessionrelay.JobEndedNotice{}, false
		}
		return jobEndedNoticeOf(s.jobs, r, sessionID), true
	})
}

// jobEndRetryCloseTimeout bounds how long shutdown waits for an in-flight retry.
const jobEndRetryCloseTimeout = 3 * time.Second

// StopJobEndRetries stops the pending job-end retry timers (shutdown, G051). Nothing is
// lost: the unsent notices are still watch rows, re-armed by the next start.
func (s *Server) StopJobEndRetries() {
	if s.relay != nil {
		s.relay.CloseJobEndRetries(jobEndRetryCloseTimeout)
	}
}
