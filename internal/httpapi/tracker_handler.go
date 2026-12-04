package httpapi

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/gookit/rux/v2"
	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/job"
	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/today"
	"github.com/inhere/gofer/internal/tracker"
)

type trackerSyncRequest struct {
	TrackerID   string              `json:"tracker_id"`
	ProjectKey  string              `json:"project_key"`
	RelPath     string              `json:"rel_path"`
	Prefix      string              `json:"prefix"`
	SyncSummary string              `json:"sync_summary"`
	Issue       []trackerRecordBody `json:"issues"`
	Memory      []trackerRecordBody `json:"memories"`
	IssueSince  int64               `json:"issue_since"`
	MemorySince int64               `json:"memory_since"`
	// ClientHost is the syncing machine's hostname (per-machine sync record).
	ClientHost string `json:"client_host"`
}

func (s *Server) trackerIssueExists(trackerID, issueID string) bool {
	if s.trackerStore == nil || trackerID == "" || issueID == "" {
		return false
	}
	items, err := s.trackerStore.ListTrackerIssues(trackerID, 0)
	if err != nil {
		return false
	}
	for _, item := range items {
		if item.ID == issueID {
			return true
		}
	}
	return false
}

func (s *Server) LinkIssueStarted(snap job.JobResult) {
	if s.trackerStore == nil || snap.TrackerID == "" || snap.IssueID == "" {
		return
	}
	items, _ := s.trackerStore.ListTrackerIssues(snap.TrackerID, 0)
	for _, item := range items {
		if item.ID != snap.IssueID {
			continue
		}
		var issue tracker.Issue
		if json.Unmarshal(item.Body, &issue) != nil {
			return
		}
		issue.Status = "in_progress"
		issue.UpdatedAt = tracker.Now()
		body, _ := json.Marshal(issue)
		if err := s.trackerStore.UpsertTrackerIssue(jobstore.TrackerRecord{TrackerID: snap.TrackerID, ID: snap.IssueID, Body: body, Rev: item.Rev + 1, UpdatedAt: issue.UpdatedAt}); err != nil {
			slog.Error("tracker issue finish link failed", "issue_id", snap.IssueID, "error", err)
		}
		return
	}
}

func (s *Server) LinkIssueFinished(snap job.JobResult) {
	if s.trackerStore == nil || snap.TrackerID == "" || snap.IssueID == "" {
		return
	}
	items, _ := s.trackerStore.ListTrackerIssues(snap.TrackerID, 0)
	for _, item := range items {
		if item.ID != snap.IssueID {
			continue
		}
		var issue tracker.Issue
		if json.Unmarshal(item.Body, &issue) != nil {
			return
		}
		commits := make([]string, 0, len(snap.Commits))
		for _, c := range snap.Commits {
			commits = append(commits, c.SHA)
		}
		issue = tracker.LinkIssueToJob(issue, tracker.JobIssueEvent{JobID: snap.ID, Phase: "finished", Status: snap.Status, At: tracker.Now(), Commits: commits, Uncommitted: snap.UncommittedFiles})
		body, _ := json.Marshal(issue)
		if err := s.trackerStore.UpsertTrackerIssue(jobstore.TrackerRecord{TrackerID: snap.TrackerID, ID: snap.IssueID, Body: body, Rev: item.Rev + 1, UpdatedAt: issue.UpdatedAt}); err != nil {
			slog.Error("tracker issue finish link failed", "issue_id", snap.IssueID, "error", err)
		}
		return
	}
}

type trackerRecordBody struct {
	ID        string          `json:"id"`
	Body      json.RawMessage `json:"body"`
	Rev       int64           `json:"rev"`
	UpdatedAt string          `json:"updated_at"`
	Deleted   bool            `json:"deleted"`
	DeletedAt string          `json:"deleted_at"`
	DeletedBy string          `json:"deleted_by"`
}

func (s *Server) handleTrackerSync(c *rux.Context) {
	if s.trackerStore == nil {
		c.JSON(http.StatusServiceUnavailable, map[string]string{"error": "tracker mirror unavailable"})
		return
	}
	var req trackerSyncRequest
	if err := c.BindJSON(&req); err != nil || req.TrackerID == "" {
		c.JSON(http.StatusBadRequest, map[string]string{"error": "tracker_id required"})
		return
	}
	if callerFromCtx(c) == "" && c.Req.Header.Get("Authorization") == "" {
		c.JSON(http.StatusForbidden, map[string]string{"error": "authenticated caller required"})
		return
	}
	if !s.requireTrackerSyncScope(c, req.TrackerID, req.ProjectKey) {
		return
	}
	// TRK-05: a job credential may sync only the tracker its own job is associated
	// with (the server-dispatched `tracker-sync` job, or an issue-linked job); the
	// job's runner is also the best record of where this repository lives.
	sourceRunner := ""
	// gofer-j6qn: the global memory tracker holds memories only, and like the scoped
	// API it is read-only for a job credential (global memories reach every session):
	// a job may pull it, never push.
	global := jobstore.IsReservedTracker(req.TrackerID)
	if global && len(req.Issue) > 0 {
		writeError(c, http.StatusBadRequest, "the global memory tracker has no issues", "push memories only to tracker_id "+req.TrackerID)
		return
	}
	if _, isJob := jobCallerFromCtx(c); isJob && global {
		if len(req.Memory) > 0 {
			writeError(c, http.StatusForbidden, "job credential may not change global memories",
				"a job may pull the global memories but not push them")
			return
		}
	} else if jc, isJob := jobCallerFromCtx(c); isJob {
		snap, ok := job.JobResult{}, false
		if s.jobs != nil {
			snap, ok = s.jobs.Get(jc.JobID)
		}
		// DEPRECATED(v0.126): remove in v0.129 — after a legacy-id rename the job (bound to
		// the old UUID) syncs under the derived short id.
		if jc.isSteward() || !ok || snap.TrackerID == "" || (snap.TrackerID != req.TrackerID && tracker.ShortTrackerID(snap.TrackerID) != req.TrackerID) {
			writeError(c, http.StatusForbidden, "job credential may not sync this tracker",
				"a job may only sync the tracker it is associated with (tracker_id on the job)")
			return
		}
		sourceRunner = config.NormalizeRunnerName(snap.Runner)
	}
	// Each pushed record carries the server rev the client last saw (0 = never).
	// A stale rev is not written; the current record goes back under conflicts so
	// the client can merge and push again (no silent drop).
	acceptedIssues, acceptedMemories := map[string]int64{}, map[string]int64{}
	renamedIssues := []jobstore.TrackerRename{}
	// A client whose cursor is at or past a server-created issue has received it: it is
	// no longer 「not yet pulled」, and a same-id new issue from that client cannot occur.
	if !global {
		if err := s.trackerStore.ClearServerCreatedPulled(req.TrackerID, req.IssueSince); err != nil {
			slog.Warn("tracker sync: clear server-created marks", "tracker_id", req.TrackerID, "err", err)
		}
	}
	conflictIssues, conflictMemories := []jobstore.TrackerRecord{}, []jobstore.TrackerRecord{}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, item := range req.Issue {
		res, err := s.trackerStore.SyncTrackerIssue(jobstore.TrackerRecord{TrackerID: req.TrackerID, ID: item.ID, Body: item.Body, UpdatedAt: now}, item.Rev)
		if err != nil {
			c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if res.Conflict {
			conflictIssues = append(conflictIssues, res.Rec)
			continue
		}
		if res.Ahead {
			slog.Warn("tracker sync: client rev ahead of server, accepted", "tracker_id", req.TrackerID, "issue_id", item.ID, "client_rev", item.Rev, "rev", res.Rec.Rev)
		}
		acceptedIssues[item.ID] = res.Rec.Rev
		if res.Renamed != nil {
			slog.Warn("tracker sync: server-created issue renamed after an id collision", "tracker_id", req.TrackerID, "from", res.Renamed.From, "to", res.Renamed.To)
			renamedIssues = append(renamedIssues, *res.Renamed)
		}
	}
	if len(acceptedIssues) > 0 && s.work != nil {
		// A pushed issue may be the last one a finished flow was waiting on: let the work
		// service look now instead of at its next 30s tick.
		s.work.MarkDirty()
	}
	for _, item := range req.Memory {
		res, err := s.trackerStore.SyncTrackerMemory(jobstore.TrackerRecord{TrackerID: req.TrackerID, ID: item.ID, Body: item.Body, UpdatedAt: now, Deleted: item.Deleted, DeletedAt: item.DeletedAt, DeletedBy: item.DeletedBy}, item.Rev)
		if err != nil {
			c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if res.Conflict {
			conflictMemories = append(conflictMemories, res.Rec)
			continue
		}
		if res.Ahead {
			slog.Warn("tracker sync: client rev ahead of server, accepted", "tracker_id", req.TrackerID, "memory_key", item.ID, "client_rev", item.Rev, "rev", res.Rec.Rev)
		}
		acceptedMemories[item.ID] = res.Rec.Rev
	}
	issues, err := s.trackerStore.ListTrackerIssues(req.TrackerID, req.IssueSince)
	if err != nil {
		c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	memories, err := s.trackerStore.ListTrackerMemories(req.TrackerID, req.MemorySince)
	if err != nil {
		c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	var issueCursor, memoryCursor int64
	for _, item := range issues {
		if item.ChangedSeq > issueCursor {
			issueCursor = item.ChangedSeq
		}
	}
	for _, item := range memories {
		if item.ChangedSeq > memoryCursor {
			memoryCursor = item.ChangedSeq
		}
	}
	if issueCursor == 0 {
		all, _ := s.trackerStore.ListTrackerIssues(req.TrackerID, 0)
		for _, item := range all {
			if item.ChangedSeq > issueCursor {
				issueCursor = item.ChangedSeq
			}
		}
	}
	if memoryCursor == 0 {
		all, _ := s.trackerStore.ListTrackerMemories(req.TrackerID, 0)
		for _, item := range all {
			if item.ChangedSeq > memoryCursor {
				memoryCursor = item.ChangedSeq
			}
		}
	}
	relPath, projectKey, prefix := req.RelPath, req.ProjectKey, req.Prefix
	if global {
		relPath, projectKey, prefix = "", "", ""
	}
	if repos, listErr := s.trackerStore.ListTrackerRepos(); listErr == nil {
		for _, old := range repos {
			if old.TrackerID == req.TrackerID {
				if relPath == "" {
					relPath = old.RelPath
				}
				if projectKey == "" {
					projectKey = old.ProjectKey
				}
				if prefix == "" {
					prefix = old.Prefix
				}
				break
			}
		}
	}
	summary := req.SyncSummary
	if summary == "" {
		// Stored with the repo row: the project's language (else the server's).
		summary = i18n.T(s.textLanguage(projectKey), "httpapi.tracker_sync_done", "issues", len(issues), "memories", len(memories))
	}
	syncAt := time.Now().Unix()
	if err := s.trackerStore.UpsertTrackerRepo(jobstore.TrackerRepo{TrackerID: req.TrackerID, ProjectKey: projectKey, RelPath: relPath, Prefix: prefix, LastSyncAt: syncAt, SyncSummary: summary, SourceRunner: sourceRunner}); err != nil {
		c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	// Per-machine record (which host synced, as whom, when). Bookkeeping only: the
	// sync itself already succeeded, so a failure here is logged, not returned.
	// A job credential's caller id is the job id: every job that pulls (the global
	// memories at session start, say) would add a row. They are one caller here.
	syncCaller := callerFromCtx(c)
	if _, isJob := jobCallerFromCtx(c); isJob {
		syncCaller = syncClientJobCaller
	}
	if err := s.trackerStore.RecordTrackerSyncClient(jobstore.TrackerSyncClient{TrackerID: req.TrackerID, ClientHost: req.ClientHost, Caller: syncCaller, LastSyncAt: syncAt, Summary: summary}); err != nil {
		slog.Warn("tracker sync: record client", "tracker_id", req.TrackerID, "client_host", req.ClientHost, "err", err)
	}
	c.JSON(http.StatusOK, map[string]any{"issues": issues, "memories": memories, "issue_cursor": issueCursor, "memory_cursor": memoryCursor,
		"accepted":  map[string]any{"issues": acceptedIssues, "memories": acceptedMemories},
		"conflicts": map[string]any{"issues": conflictIssues, "memories": conflictMemories},
		"renamed":   map[string]any{"issues": renamedIssues}})
}

func (s *Server) handleTrackerIssues(c *rux.Context) {
	if s.trackerStore == nil {
		c.JSON(http.StatusServiceUnavailable, map[string]string{"error": "tracker mirror unavailable"})
		return
	}
	id := c.Req.URL.Query().Get("tracker_id")
	if id == "" {
		c.JSON(http.StatusBadRequest, map[string]string{"error": "tracker_id required"})
		return
	}
	items, err := s.trackerStore.ListTrackerIssues(id, 0)
	if err != nil {
		c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	status, typ, q := c.Req.URL.Query().Get("status"), c.Req.URL.Query().Get("type"), strings.ToLower(c.Req.URL.Query().Get("q"))
	tags := c.Req.URL.Query()["tag"]
	filtered := items[:0]
	for _, item := range items {
		var issue tracker.Issue
		if json.Unmarshal(item.Body, &issue) != nil {
			continue
		}
		if status != "" && issue.Status != status || typ != "" && issue.Type != typ {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(issue.Title+" "+issue.Description), q) {
			continue
		}
		ok := true
		for _, want := range tags {
			found := false
			for _, tag := range issue.Tags {
				if tag == want {
					found = true
				}
			}
			if !found {
				ok = false
			}
		}
		if ok {
			filtered = append(filtered, item)
		}
	}
	c.JSON(http.StatusOK, map[string]any{"issues": filtered})
}

func (s *Server) handleTrackerRepos(c *rux.Context) {
	if s.trackerStore == nil {
		c.JSON(503, map[string]string{"error": "tracker mirror unavailable"})
		return
	}
	repos, err := s.trackerStore.ListTrackerRepos()
	if err != nil {
		c.JSON(500, map[string]string{"error": err.Error()})
		return
	}
	repos = scopeRows(s, c, repos, func(r jobstore.TrackerRepo) string { return r.ProjectKey })
	c.JSON(http.StatusOK, map[string]any{"repos": repos})
}

// syncClientJobCaller is the caller recorded for every job credential's sync.
const syncClientJobCaller = "job"

// handleTrackerSyncClients lists the machines that synced one tracker (the global
// memory tracker included), most recent first.
func (s *Server) handleTrackerSyncClients(c *rux.Context) {
	if s.trackerStore == nil {
		c.JSON(http.StatusServiceUnavailable, map[string]string{"error": "tracker mirror unavailable"})
		return
	}
	id := c.Param("tracker_id")
	if id == "" {
		c.JSON(http.StatusBadRequest, map[string]string{"error": "tracker_id required"})
		return
	}
	clients, err := s.trackerStore.ListTrackerSyncClients(id)
	if err != nil {
		c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, map[string]any{"clients": clients})
}

func (s *Server) handleTrackerIssueGet(c *rux.Context) {
	id := c.Req.URL.Query().Get("tracker_id")
	if id == "" {
		c.JSON(http.StatusBadRequest, map[string]string{"error": "tracker_id required"})
		return
	}
	items, err := s.trackerStore.ListTrackerIssues(id, 0)
	if err != nil {
		c.JSON(500, map[string]string{"error": err.Error()})
		return
	}
	for _, item := range items {
		if item.ID == c.Param("id") {
			var issue tracker.Issue
			_ = json.Unmarshal(item.Body, &issue)
			c.JSON(http.StatusOK, issue)
			return
		}
	}
	c.JSON(http.StatusNotFound, map[string]string{"error": "issue not found"})
}

func (s *Server) handleTrackerIssueComment(c *rux.Context) {
	id := c.Req.URL.Query().Get("tracker_id")
	if id == "" {
		c.JSON(400, map[string]string{"error": "tracker_id required"})
		return
	}
	var in struct {
		Text string `json:"text"`
	}
	if c.BindJSON(&in) != nil || strings.TrimSpace(in.Text) == "" {
		c.JSON(400, map[string]string{"error": "text required"})
		return
	}
	items, err := s.trackerStore.ListTrackerIssues(id, 0)
	if err != nil {
		c.JSON(500, map[string]string{"error": err.Error()})
		return
	}
	for _, item := range items {
		if item.ID == c.Param("id") {
			var issue tracker.Issue
			if err := json.Unmarshal(item.Body, &issue); err != nil {
				c.JSON(500, map[string]string{"error": err.Error()})
				return
			}
			issue.Comments = append(issue.Comments, tracker.Comment{At: tracker.Now(), By: callerFromCtx(c), Text: in.Text})
			comments, _ := json.Marshal(issue.Comments)
			now := tracker.Now()
			if _, err := s.trackerStore.PatchTrackerIssue(id, item.ID, item.Rev, map[string]json.RawMessage{"comments": comments}, now, callerFromCtx(c)); err != nil {
				if errors.Is(err, jobstore.ErrTrackerConflict) {
					c.JSON(409, map[string]string{"error": err.Error()})
					return
				}
				c.JSON(500, map[string]string{"error": err.Error()})
				return
			}
			c.JSON(http.StatusOK, issue)
			return
		}
	}
	c.JSON(404, map[string]string{"error": "issue not found"})
}

func (s *Server) handleTrackerMemories(c *rux.Context) {
	if s.trackerStore == nil {
		c.JSON(http.StatusServiceUnavailable, map[string]string{"error": "tracker mirror unavailable"})
		return
	}
	id := c.Req.URL.Query().Get("tracker_id")
	if id == "" {
		c.JSON(http.StatusBadRequest, map[string]string{"error": "tracker_id required"})
		return
	}
	items, err := s.trackerStore.ListTrackerMemories(id, 0)
	if err != nil {
		c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	// P4: the server-side doctor flags per key (no path / commit checks: no checkout here).
	c.JSON(http.StatusOK, map[string]any{"memories": items, "doctor": today.DiagnoseMirror(items, time.Now())})
}

func (s *Server) handleTrackerIssueEdit(c *rux.Context) {
	if s.trackerStore == nil {
		c.JSON(http.StatusServiceUnavailable, map[string]string{"error": "tracker mirror unavailable"})
		return
	}
	id := c.Req.URL.Query().Get("tracker_id")
	if id == "" {
		c.JSON(http.StatusBadRequest, map[string]string{"error": "tracker_id required"})
		return
	}
	var body map[string]json.RawMessage
	if err := c.BindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, map[string]string{"error": "invalid body"})
		return
	}
	expected := int64(0)
	if raw := body["expected_rev"]; len(raw) > 0 {
		_ = json.Unmarshal(raw, &expected)
		delete(body, "expected_rev")
	}
	if raw := body["status"]; len(raw) > 0 {
		var v string
		_ = json.Unmarshal(raw, &v)
		if !tracker.ValidStatus(v) {
			c.JSON(http.StatusBadRequest, map[string]string{"error": "invalid status"})
			return
		}
	}
	if raw := body["priority"]; len(raw) > 0 {
		var v int
		if json.Unmarshal(raw, &v) != nil || v < 0 || v > 4 {
			c.JSON(http.StatusBadRequest, map[string]string{"error": "invalid priority"})
			return
		}
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := s.trackerStore.PatchTrackerIssue(id, c.Param("id"), expected, body, now, callerFromCtx(c)); err != nil {
		if errors.Is(err, jobstore.ErrTrackerConflict) {
			c.JSON(http.StatusConflict, map[string]string{"error": err.Error()})
			return
		}
		c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, map[string]string{"status": "ok"})
}

// trackerBatchRequest is POST /v1/tracker/issues/batch: one change applied to
// many issues; the reply lists each id's outcome so partial failures are visible.
type trackerBatchRequest struct {
	TrackerID string                   `json:"tracker_id"`
	IDs       []string                 `json:"ids"`
	Set       jobstore.TrackerBatchSet `json:"set"`
}

const maxTrackerBatch = 2000

func (s *Server) handleTrackerIssueBatch(c *rux.Context) {
	if s.trackerStore == nil {
		c.JSON(http.StatusServiceUnavailable, map[string]string{"error": "tracker mirror unavailable"})
		return
	}
	var req trackerBatchRequest
	if err := c.BindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, map[string]string{"error": "invalid body"})
		return
	}
	if req.TrackerID == "" {
		c.JSON(http.StatusBadRequest, map[string]string{"error": "tracker_id required"})
		return
	}
	if !s.requireResourceScope(c, "tracker_repo", req.TrackerID) {
		return
	}
	if len(req.IDs) == 0 || len(req.IDs) > maxTrackerBatch {
		c.JSON(http.StatusBadRequest, map[string]string{"error": fmt.Sprintf("ids must hold 1..%d entries", maxTrackerBatch)})
		return
	}
	if err := req.Set.Validate(); err != nil {
		c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	results := s.trackerStore.BatchPatchTrackerIssues(req.TrackerID, req.IDs, req.Set, now, callerFromCtx(c))
	ok := 0
	for _, r := range results {
		if r.OK {
			ok++
		}
	}
	c.JSON(http.StatusOK, map[string]any{"results": results, "ok": ok, "failed": len(results) - ok})
}

func (s *Server) handleTrackerMemoryEdit(c *rux.Context) {
	if s.trackerStore == nil {
		c.JSON(http.StatusServiceUnavailable, map[string]string{"error": "tracker mirror unavailable"})
		return
	}
	id := c.Req.URL.Query().Get("tracker_id")
	if id == "" {
		c.JSON(http.StatusBadRequest, map[string]string{"error": "tracker_id required"})
		return
	}
	var body map[string]json.RawMessage
	if err := c.BindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, map[string]string{"error": "invalid body"})
		return
	}
	expected := int64(0)
	if raw := body["expected_rev"]; len(raw) > 0 {
		_ = json.Unmarshal(raw, &expected)
		delete(body, "expected_rev")
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := s.trackerStore.PatchTrackerMemory(id, c.Param("id"), expected, body, now, callerFromCtx(c)); err != nil {
		if errors.Is(err, jobstore.ErrTrackerConflict) {
			c.JSON(http.StatusConflict, map[string]string{"error": err.Error()})
			return
		}
		c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, map[string]string{"status": "ok"})
}

// handleTrackerMemoryArchive archives one mirrored memory (the 「待整理」 archive): an archive
// tombstone, so every clone moves its copy into memories-archive.jsonl on its next sync
// (`memory restore` brings it back). Person only, like the other tracker memory writes.
func (s *Server) handleTrackerMemoryArchive(c *rux.Context) {
	if s.trackerStore == nil {
		c.JSON(http.StatusServiceUnavailable, map[string]string{"error": "tracker mirror unavailable"})
		return
	}
	if callerKindFromCtx(c) == callerKindJob {
		c.JSON(http.StatusForbidden, map[string]string{"error": "job caller may not archive tracker memories"})
		return
	}
	id := c.Req.URL.Query().Get("tracker_id")
	if id == "" {
		c.JSON(http.StatusBadRequest, map[string]string{"error": "tracker_id required"})
		return
	}
	var body struct {
		Reason      string `json:"reason"`
		ExpectedRev int64  `json:"expected_rev"`
	}
	_ = c.BindJSON(&body)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := s.trackerStore.ArchiveTrackerMemory(id, c.Param("id"), body.ExpectedRev, strings.TrimSpace(body.Reason), callerFromCtx(c), now); err != nil {
		if errors.Is(err, jobstore.ErrTrackerConflict) {
			c.JSON(http.StatusConflict, map[string]string{"error": "memory changed or is gone; reload and retry"})
			return
		}
		c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, map[string]string{"status": "archived"})
}

// handleTrackerMemoryUnflag clears the flags of a mirrored memory: the human review (keep),
// so a job credential may not.
func (s *Server) handleTrackerMemoryUnflag(c *rux.Context) {
	if s.trackerStore == nil {
		c.JSON(http.StatusServiceUnavailable, map[string]string{"error": "tracker mirror unavailable"})
		return
	}
	if callerKindFromCtx(c) == callerKindJob {
		c.JSON(http.StatusForbidden, map[string]string{"error": "job caller may not clear memory flags"})
		return
	}
	id := c.Req.URL.Query().Get("tracker_id")
	if id == "" {
		c.JSON(http.StatusBadRequest, map[string]string{"error": "tracker_id required"})
		return
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	patch := map[string]json.RawMessage{"flags": json.RawMessage("null")}
	if _, err := s.trackerStore.PatchTrackerMemory(id, c.Param("id"), 0, patch, now, callerFromCtx(c)); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			c.JSON(http.StatusNotFound, map[string]string{"error": "memory not found"})
			return
		}
		c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleTrackerMemoryDelete(c *rux.Context) {
	if s.trackerStore == nil {
		c.JSON(http.StatusServiceUnavailable, map[string]string{"error": "tracker mirror unavailable"})
		return
	}
	id := c.Req.URL.Query().Get("tracker_id")
	if id == "" {
		c.JSON(http.StatusBadRequest, map[string]string{"error": "tracker_id required"})
		return
	}
	rev := int64(1)
	if old, _ := s.trackerStore.ListTrackerMemories(id, 0); true {
		for _, item := range old {
			if item.Rev >= rev {
				rev = item.Rev + 1
			}
		}
	}
	if err := s.trackerStore.UpsertTrackerMemory(jobstore.TrackerRecord{TrackerID: id, ID: c.Param("id"), Body: json.RawMessage("{}"), Rev: rev, UpdatedAt: time.Now().UTC().Format(time.RFC3339Nano), Deleted: true, DeletedAt: time.Now().UTC().Format(time.RFC3339Nano), DeletedBy: callerFromCtx(c)}); err != nil {
		c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, map[string]string{"status": "deleted"})
}
