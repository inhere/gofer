package job

// HubJobID returns the hub's id of a job this service runs for a hub (a worker's
// dispatched job), or "" for a job that is not one / is unknown. It is known from the
// moment Submit publishes the job, so a caller that has not yet registered its own
// hub-to-local mapping can still name the job in what it reports upstream.
func (s *Service) HubJobID(localID string) string {
	if e := s.entry(localID); e != nil {
		return e.hubJobID
	}
	return ""
}
