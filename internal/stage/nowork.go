package stage

import (
	"log/slog"

	"github.com/inhere/gofer/internal/jobstore"
)

// A session that loses its work item — the item was marked done / dropped, so the store moved the
// session to the item's history — is told that on its next turn, once: 「当前没有工作项」. Nothing is
// created for it (a work item is explicit, design 2026-11-01 §4.2); the line only says how new work
// starts. The final write of the item leaves the marker (jobstore.WorkNoWorkHintKey); this side
// consumes it, the same way the document hint is consumed (dochint.go) — the answer a hook reads,
// never a web page reading the session.
//
// It reads the stored marker only, so it is safe on every heartbeat, like the flow brief.

// takeNoWork reports whether the session has just lost its work item, consuming the marker so the
// line is said once.
func (s *Service) takeNoWork(sid string) bool {
	if s == nil || s.store == nil || sid == "" {
		return false
	}
	key := jobstore.WorkNoWorkHintKey(sid)
	v, err := s.store.GetWorkKV(key)
	if err != nil || v == "" {
		return false
	}
	if err := s.store.SetWorkKV(key, ""); err != nil {
		// An un-cleared marker repeats the line on the next turn; say it once rather than never.
		slog.Warn("stage no-work hint clear", "session", sid, "err", err)
	}
	return true
}
