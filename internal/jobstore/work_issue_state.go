package jobstore

import (
	"encoding/json"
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
