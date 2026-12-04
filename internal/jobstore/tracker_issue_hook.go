package jobstore

import (
	"encoding/json"
	"strings"
)

// TrackerIssueClosedHook is told that a mirrored issue was written in the closed state: a
// repository pushed it (repo sync), or a person closed it on the server. It is how the work
// items that link the issue (WorkItemsLinkedToIssue) learn the issue is over. Like ChangeHook
// it runs from a defer, after the store's write lock was released, on the writer's goroutine,
// so it may write to the store but must not block for long.
type TrackerIssueClosedHook func(issueID string)

// SetTrackerIssueClosedHook installs (nil clears) the observer. It is wired once at serve
// assembly; reads of the pointer on every write are lock-free.
func (s *Store) SetTrackerIssueClosedHook(h TrackerIssueClosedHook) {
	if h == nil {
		s.trackerClosedHook.Store(nil)
		return
	}
	s.trackerClosedHook.Store(&h)
}

// notifyTrackerIssue reports a written issue body when its status is closed.
func (s *Store) notifyTrackerIssue(issueID string, body []byte) {
	if s == nil || strings.TrimSpace(issueID) == "" {
		return
	}
	h := s.trackerClosedHook.Load()
	if h == nil {
		return
	}
	var is struct {
		Status string `json:"status"`
	}
	if json.Unmarshal(body, &is) != nil || is.Status != "closed" {
		return
	}
	(*h)(issueID)
}
