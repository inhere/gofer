package commands

import (
	"strings"

	"github.com/inhere/gofer/internal/tracker"
)

// localIssueTitle is the title of issue in the tracker of the current directory's repository,
// in the form the server's own mirror lookup uses ("<id> <title>"). "" when the tracker cannot
// be read here or does not have the issue: the server then falls back as before.
func localIssueTitle(issue string) string {
	if issue == "" {
		return ""
	}
	store, err := tracker.Discover(".", "")
	if err != nil {
		return ""
	}
	items, err := store.ReadIssues()
	if err != nil {
		return ""
	}
	for _, it := range items {
		if it.ID == issue {
			if t := strings.TrimSpace(it.Title); t != "" {
				return issue + " " + t
			}
			return ""
		}
	}
	return ""
}
