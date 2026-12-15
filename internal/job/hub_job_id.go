package job

// HubJobID returns the hub's id of a job this service runs for a hub (a worker's
// dispatched job), or "" for a job that is not one / is unknown. It is known from the
// moment Submit publishes the job, so a caller that has not yet registered its own
// hub-to-local mapping can still name the job in what it reports upstream.
func (s *Service) HubJobID(localID string) string {
	if e := s.entry(localID); e != nil {
		return e.hubJobID
	}
	// Submit records some events (rules_skipped, worktree_links) after it allocated the
	// local id but BEFORE it publishes the entry; those find the hub id here.
	s.hubPendingMu.Lock()
	defer s.hubPendingMu.Unlock()
	return s.hubPending[localID]
}

// holdHubJobID names the hub job a local id belongs to from the moment Submit allocates
// the id until the returned release runs (Submit's return, by which time the entry has
// taken over on success and nothing should remain on failure). A request that is not a
// hub re-entry (hubID empty) registers nothing.
func (s *Service) holdHubJobID(localID, hubID string) (release func()) {
	if hubID == "" {
		return func() {}
	}
	s.hubPendingMu.Lock()
	if s.hubPending == nil {
		s.hubPending = make(map[string]string)
	}
	s.hubPending[localID] = hubID
	s.hubPendingMu.Unlock()
	return func() {
		s.hubPendingMu.Lock()
		delete(s.hubPending, localID)
		s.hubPendingMu.Unlock()
	}
}
