package httpapi

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/gookit/rux/v2"

	"github.com/inhere/gofer/internal/jobstore"
)

// External threads (design 2026-11-30 closed-loop backbone §4): read-only views of the
// threads triggers queue. The text of an event comes from outside (IM chat, webhooks), so the
// views need thread.read and a job credential is refused, as for the trigger views.

// threadEventView is one event as the API shows it: no raw payload, no dedup key.
type threadEventView struct {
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

// defaultThreadEvents is how many recent events GET /v1/threads/{id} returns.
const defaultThreadEvents = 50

func (s *Server) threadReadAllowed(c *rux.Context) bool {
	if callerKindFromCtx(c) == callerKindJob {
		s.writeErrorKey(c, http.StatusForbidden, "thread read refused", "thread_read_job_credential")
		return false
	}
	if s.jobs == nil || s.jobs.Meta() == nil {
		writeError(c, http.StatusServiceUnavailable, "threads unavailable", "no job store wired on this server")
		return false
	}
	return true
}

// handleListThreads is GET /v1/threads?project=&owner=&state=&source=&limit=.
func (s *Server) handleListThreads(c *rux.Context) {
	if !s.threadReadAllowed(c) {
		return
	}
	f := jobstore.ThreadFilter{
		ProjectKey: strings.TrimSpace(c.Query("project")), Owner: strings.TrimSpace(c.Query("owner")),
		State: strings.TrimSpace(c.Query("state")), Source: strings.TrimSpace(c.Query("source")),
	}
	if f.State != "" && f.State != jobstore.ThreadOpen && f.State != jobstore.ThreadIdle && f.State != jobstore.ThreadClosed {
		writeError(c, http.StatusBadRequest, "invalid state", "state must be open, idle or closed")
		return
	}
	if raw := c.Query("limit"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			f.Limit = n
		}
	}
	list, err := s.jobs.Meta().ListThreads(f)
	if err != nil {
		writeError(c, http.StatusInternalServerError, "list threads", err.Error())
		return
	}
	list = scopeRows(s, c, list, func(t jobstore.Thread) string { return t.ProjectKey })
	if list == nil {
		list = []jobstore.Thread{}
	}
	c.JSON(http.StatusOK, map[string]any{"threads": list})
}

// handleGetThread is GET /v1/threads/{id}?events=N: the thread, its newest N events (default
// 50, max 500, oldest first) and the id of its work item.
func (s *Server) handleGetThread(c *rux.Context) {
	if !s.threadReadAllowed(c) {
		return
	}
	st := s.jobs.Meta()
	th, ok, err := st.GetThread(c.Param("id"))
	if err != nil {
		writeError(c, http.StatusInternalServerError, "get thread", err.Error())
		return
	}
	if !ok {
		writeError(c, http.StatusNotFound, "thread not found", c.Param("id"))
		return
	}
	n := defaultThreadEvents
	if raw := c.Query("events"); raw != "" {
		if v, err := strconv.Atoi(raw); err == nil && v > 0 {
			n = v
		}
	}
	evs, err := st.ListRecentThreadEvents(th.ID, n)
	if err != nil {
		writeError(c, http.StatusInternalServerError, "get thread events", err.Error())
		return
	}
	views := make([]threadEventView, 0, len(evs))
	for _, e := range evs {
		views = append(views, threadEventView{Seq: e.Seq, Kind: e.Kind, Summary: e.Summary, State: e.State, Batch: e.Batch,
			DispatchRef: e.DispatchRef, CreatedAt: e.CreatedAt, DispatchedAt: e.DispatchedAt, DoneAt: e.DoneAt})
	}
	c.JSON(http.StatusOK, map[string]any{"thread": th, "work_item_id": th.WorkItemID, "events": views})
}

// threadProjects is the Resource("thread") resolver: the project of a thread.
func threadProjects(s *Server, id string) ([]string, bool, error) {
	if s.jobs == nil || s.jobs.Meta() == nil || id == "" {
		return nil, false, nil
	}
	t, ok, err := s.jobs.Meta().GetThread(id)
	if err != nil || !ok {
		return nil, false, err
	}
	return []string{t.ProjectKey}, true, nil
}
