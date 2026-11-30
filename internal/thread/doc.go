// Package thread is the external-thread scheduler (design 2026-11-30-closed-loop-backbone
// §5): it turns the events queued on a thread (jobstore.Thread / ThreadEvent) into
// dispatches to the thread's owner — a one-off job, a resident session or a seat's session —
// with one dispatch in flight per thread, a merge window, a cooldown and a daily cap.
//
// Layering (G022): thread sits on jobstore; the job service is reached through the Host
// interface the assembly satisfies with *job.Service, so the scheduler holds no job state.
// All of the scheduler's state lives in the thread tables, so a restart resumes from them.
package thread
