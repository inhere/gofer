package client

import (
	"net/http"
	"net/url"
	"strconv"

	"github.com/inhere/gofer/internal/jobstore"
)

// External threads (design 2026-11-30 closed-loop backbone §4 / §5): read-only views of
// the threads a `thread:` trigger queues its events on. The row shape is jobstore's, so
// the CLI and the server read the same fields; the event view carries neither the raw
// payload nor the dedup key (the API does not send them, see GET /v1/threads/{id}).

// ThreadEvent is one queued event as the API shows it.
type ThreadEvent struct {
	Seq          int64  `json:"seq"`
	Kind         string `json:"kind,omitempty"`
	Summary      string `json:"summary,omitempty"`
	State        string `json:"state"`
	Batch        int64  `json:"batch,omitempty"`
	DispatchRef  string `json:"dispatch_ref,omitempty"`
	CreatedAt    int64  `json:"created_at"`
	DispatchedAt int64  `json:"dispatched_at,omitempty"`
	DoneAt       int64  `json:"done_at,omitempty"`
}

// ThreadDetail is GET /v1/threads/{id}: the thread, the id of its work item and its
// newest events, oldest first.
type ThreadDetail struct {
	Thread     jobstore.Thread `json:"thread"`
	WorkItemID string          `json:"work_item_id,omitempty"`
	Events     []ThreadEvent   `json:"events"`
}

// ThreadListOpts filters ListThreads. State is open / idle / closed (anything else is
// refused by the server with 400); Limit <= 0 keeps the server default (100, max 500).
type ThreadListOpts struct {
	Project string
	Owner   string
	State   string
	Source  string
	Limit   int
}

// ListThreads reads GET /v1/threads, newest activity first.
func (c *Client) ListThreads(o ThreadListOpts) ([]jobstore.Thread, error) {
	q := url.Values{}
	for k, v := range map[string]string{"project": o.Project, "owner": o.Owner, "state": o.State, "source": o.Source} {
		if v != "" {
			q.Set(k, v)
		}
	}
	if o.Limit > 0 {
		q.Set("limit", strconv.Itoa(o.Limit))
	}
	path := "/v1/threads"
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	var out struct {
		Threads []jobstore.Thread `json:"threads"`
	}
	if err := c.doJSON(http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return out.Threads, nil
}

// GetThread reads one thread with events of its newest events (<= 0 keeps the server
// default of 50, max 500).
func (c *Client) GetThread(id string, events int) (ThreadDetail, error) {
	path := "/v1/threads/" + url.PathEscape(id)
	if events > 0 {
		path += "?events=" + strconv.Itoa(events)
	}
	var out ThreadDetail
	err := c.doJSON(http.MethodGet, path, nil, &out)
	return out, err
}
