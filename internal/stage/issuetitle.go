package stage

import (
	"path/filepath"
	"strings"

	"github.com/inhere/gofer/internal/tracker"
)

// The tracker mirror only holds the repositories a client has synced, and a project root may
// hold nested repositories (the root repository does not track them) that keep a tracker of
// their own nobody may have synced. So an issue the mirror does not know is looked up on disk:
// in the project root's tracker first, then in those of the repositories nested below it.

// diskIssueTitle is the title of issue in the trackers on disk under the project's execution
// root; "" when the project is unknown here or no tracker there has the issue.
func (s *Service) diskIssueTitle(projectKey, issue string) string {
	root := s.rootOf(projectKey)
	if root == "" {
		return ""
	}
	if title := trackerTitle(filepath.Join(root, ".gofer", "tracker"), issue); title != "" {
		return title
	}
	for _, rel := range nestedRepos(root, "", 1) {
		dir := filepath.Join(root, filepath.FromSlash(rel), ".gofer", "tracker")
		if title := trackerTitle(dir, issue); title != "" {
			return title
		}
	}
	return ""
}

// trackerTitle is the title of issue in the tracker at dir; "" when it is not there (or has
// none).
func trackerTitle(dir, issue string) string {
	item, err := tracker.NewStore(dir).Issue(issue)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(item.Title)
}
