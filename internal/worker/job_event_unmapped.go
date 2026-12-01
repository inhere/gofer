package worker

// hubJobIDer is the optional seam of the local job service that names the hub job a
// local job runs for, independent of the client's own hub-to-local mapping.
type hubJobIDer interface {
	HubJobID(localID string) string
}

// remoteJobIDForEvent resolves the hub job id of a local job for a mirrored event. The
// mapping is registered only after Submit returns, but the job is already running by
// then: an event raised in that window (job.waiting_dir when the directory is already
// held) found no mapping and was dropped for good, leaving the hub row at queued. The
// job itself knows its hub id, so ask it — accepted only while the dispatch is still
// in flight on this client, so a finished dispatch never mirrors anything late.
func (cl *Client) remoteJobIDForEvent(localID string) string {
	if id := cl.remoteJobID(localID); id != "" {
		return id
	}
	h, ok := cl.jobs.(hubJobIDer)
	if !ok {
		return ""
	}
	id := h.HubJobID(localID)
	if id == "" {
		return ""
	}
	cl.inflMu.Lock()
	defer cl.inflMu.Unlock()
	if cl.inflight[id] == nil {
		return ""
	}
	return id
}
