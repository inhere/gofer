package jobstore

import (
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
)

// Whether a work item's issues are all closed is read by two services (the flow's orphan card and
// the work item's automatic close), so the rule lives here once, next to the link and mirror rows
// it reads.

// LinkedIssueIDs returns the distinct issue ids a work item links (in link order).
func (s *Store) LinkedIssueIDs(id string) ([]string, error) {
	links, err := s.ListWorkLinks(id)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(links))
	out := make([]string, 0, len(links))
	for _, l := range links {
		ref := strings.TrimSpace(l.Ref)
		if l.Kind != WorkLinkIssue || ref == "" || seen[ref] {
			continue
		}
		seen[ref] = true
		out = append(out, ref)
	}
	return out, nil
}

// Issue mirror states (LinkedIssueStates).
const (
	// IssueMirrorClosed: every mirror row of the issue says closed.
	IssueMirrorClosed = "closed"
	// IssueMirrorOpen: the mirror holds the issue and it is not closed. A row without a status
	// counts here too — an unknown state is not "closed" (the same reading as
	// AllLinkedIssuesClosed).
	IssueMirrorOpen = "open"
	// IssueMirrorMissing: no mirror row holds the issue at all, so the repository that owns it
	// never pushed it (its tracker auto_sync may be off, leaving the mirror stale).
	IssueMirrorMissing = "missing"
)

// LinkedIssueState is one issue a work item links, as the server's tracker mirror knows it.
// TrackerID and LastSyncAt name the mirrored repository the issue id's prefix belongs to (the
// longest matching one), when a repository claims it: they say where a sync has to run and how
// old that mirror is.
type LinkedIssueState struct {
	IssueID    string `json:"issue_id"`
	State      string `json:"state"`
	TrackerID  string `json:"tracker_id,omitempty"`
	LastSyncAt int64  `json:"last_sync_at,omitempty"`
}

// LinkedIssueStates judges the mirror state of every issue the item links, in link order. It is
// a read-only report next to AllLinkedIssuesClosed and changes nothing of what that one closes:
// a missing issue stays "not closed" there.
func (s *Store) LinkedIssueStates(id string) ([]LinkedIssueState, error) {
	issues, err := s.LinkedIssueIDs(id)
	if err != nil || len(issues) == 0 {
		return nil, err
	}
	var repos []TrackerRepo
	loaded := false
	out := make([]LinkedIssueState, 0, len(issues))
	for _, issue := range issues {
		st := LinkedIssueState{IssueID: issue, State: IssueMirrorMissing}
		rows, err := s.FindTrackerIssues(issue)
		if err != nil {
			return nil, err
		}
		if len(rows) > 0 {
			st.State, st.TrackerID = IssueMirrorClosed, rows[0].TrackerID
			for _, r := range rows {
				var is struct {
					Status string `json:"status"`
				}
				if json.Unmarshal(r.Body, &is) != nil || is.Status != "closed" {
					st.State = IssueMirrorOpen
					break
				}
			}
		} else {
			if !loaded {
				if repos, err = s.ListTrackerRepos(); err != nil {
					return nil, err
				}
				loaded = true
			}
			if repo, ok := repoOfIssue(repos, issue); ok {
				st.TrackerID, st.LastSyncAt = repo.TrackerID, repo.LastSyncAt
			}
		}
		out = append(out, st)
	}
	return out, nil
}

// repoOfIssue picks the mirrored repository an issue id belongs to: the one whose prefix the id
// carries ("gofer-geyl" → prefix "gofer"), the longest prefix when several do.
func repoOfIssue(repos []TrackerRepo, issue string) (TrackerRepo, bool) {
	var best TrackerRepo
	found := false
	for _, r := range repos {
		p := strings.TrimSpace(r.Prefix)
		if p == "" || !(issue == p || strings.HasPrefix(issue, p+"-")) {
			continue
		}
		if !found || len(p) > len(strings.TrimSpace(best.Prefix)) {
			best, found = r, true
		}
	}
	return best, found
}

// MirrorMissingItem is one open, auto-status work item whose flow reached done but which the
// automatic close cannot settle, because at least one linked issue is absent from the tracker
// mirror (closeIfFlowSettled returns on exactly the same judgement).
type MirrorMissingItem struct {
	WorkItemID string
	Title      string
	ProjectKey string
	// Issues are the linked issues the mirror does not hold.
	Issues []string
	// Repos are the mirrored repositories those issues' prefixes name, oldest sync first: they
	// are where a sync has to run.
	Repos []TrackerRepo
	// Since is the item's last activity (the card's time).
	Since int64
}

// MirrorMissingItems lists those items, newest activity first, up to limit (0 = the default).
func (s *Store) MirrorMissingItems(limit int) ([]MirrorMissingItem, error) {
	if limit <= 0 {
		limit = 200
	}
	rows, err := s.db.Query(`SELECT w.id,w.title,w.project_key,w.last_activity_at FROM work_items w
JOIN work_stages s ON s.work_item_id=w.id
WHERE s.status=? AND w.status_source=? AND w.status NOT IN (?,?,?) AND COALESCE(w.merged_into,'')=''
ORDER BY w.last_activity_at DESC LIMIT ?`,
		StageDone, WorkSourceAuto, WorkDone, WorkDropped, WorkCaptured, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type cand struct {
		id, title, project string
		since              int64
	}
	var cands []cand
	for rows.Next() {
		var c cand
		if err := rows.Scan(&c.id, &c.title, &c.project, &c.since); err != nil {
			return nil, err
		}
		cands = append(cands, c)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var out []MirrorMissingItem
	for _, c := range cands {
		states, err := s.LinkedIssueStates(c.id)
		if err != nil {
			return nil, err
		}
		item := MirrorMissingItem{WorkItemID: c.id, Title: c.title, ProjectKey: c.project, Since: c.since}
		seen := map[string]bool{}
		for _, st := range states {
			if st.State != IssueMirrorMissing {
				continue
			}
			item.Issues = append(item.Issues, st.IssueID)
			if st.TrackerID == "" || seen[st.TrackerID] {
				continue
			}
			seen[st.TrackerID] = true
			repo, err := s.getTrackerRepo(st.TrackerID)
			if err != nil {
				return nil, err
			}
			item.Repos = append(item.Repos, repo)
		}
		if len(item.Issues) == 0 {
			continue // everything it links is in the mirror: nothing strands it
		}
		out = append(out, item)
	}
	slices.SortStableFunc(out, func(a, b MirrorMissingItem) int { return int(b.Since - a.Since) })
	return out, nil
}

// getTrackerRepo reads one mirrored repository row (the zero row when it is gone).
func (s *Store) getTrackerRepo(trackerID string) (TrackerRepo, error) {
	r := TrackerRepo{TrackerID: trackerID}
	err := s.db.QueryRow(`SELECT project_key,rel_path,prefix,last_sync_at,sync_summary FROM tracker_repos WHERE tracker_id=?`, trackerID).
		Scan(&r.ProjectKey, &r.RelPath, &r.Prefix, &r.LastSyncAt, &r.SyncSummary)
	if errors.Is(err, sql.ErrNoRows) {
		return r, nil
	}
	return r, err
}

// AllLinkedIssuesClosed reports the item's linked issues and whether it has any and every one of
// them is closed in the tracker mirror. all=false when the item links no issue, and when one of
// them cannot be judged here (absent from the mirror, or mirrored without a status): an unknown
// state is not "closed". Two mirror rows of the same id (two repositories) must agree.
func (s *Store) AllLinkedIssuesClosed(id string) (issues []string, all bool) {
	issues, err := s.LinkedIssueIDs(id)
	if err != nil || len(issues) == 0 {
		return nil, false
	}
	for _, issue := range issues {
		rows, err := s.FindTrackerIssues(issue)
		if err != nil || len(rows) == 0 {
			return issues, false
		}
		known := false
		for _, r := range rows {
			var is struct {
				Status string `json:"status"`
			}
			if json.Unmarshal(r.Body, &is) != nil {
				continue
			}
			known = true
			if is.Status != "closed" {
				return issues, false
			}
		}
		if !known {
			return issues, false
		}
	}
	return issues, true
}
