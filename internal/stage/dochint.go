package stage

import (
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/stage/note"
)

// A design / plan document that is written before its flow exists names the issue in its
// header (the same rule the design gate checks), and nobody starts the flow: the work then has
// no flow at all. A session that lives in the repository of such a document is told once, on
// its next turn, to start the flow — a hint only: nothing is started here.
//
// The check reads the repository's newest commits (a document nobody touched in a day is not
// news) and is cached, because the per-turn brief is built on every heartbeat.

const (
	// docHintCommits caps how many recent commits are looked at.
	docHintCommits = 20
	// docHintWindow is how far back a document must have been committed to be news.
	docHintWindow = "24 hours ago"
	// docHintTTL keeps one repository's answer (the per-turn brief is read on every beat).
	docHintTTL = 60 * time.Second
	// docHintSeenMax caps how many issues one session's record keeps.
	docHintSeenMax = 20
)

// docHintKey is the work_kv key of one session's "already told" record: the issue ids the
// session was told about, so a restart never repeats a hint.
func docHintKey(sid string) string { return "stage-doc-hint:" + sid }

// docHint is one document that names an issue with no flow in progress.
type docHint struct{ doc, issue string }

type cachedDocHints struct {
	at    time.Time
	found []docHint
}

type docHintCache struct {
	mu sync.Mutex
	m  map[string]cachedDocHints
}

// docHintFor returns the hint a session should read on its turn, if any: a committed design /
// plan document in the session's repository whose header names an issue that has no flow in
// progress, and which this session was not told about yet. Nothing is returned when the project
// does not run flows.
func (s *Service) docHintFor(sid, projectKey, cwd string) *stagenote.DocHint {
	if sid == "" || projectKey == "" || !s.Enabled(projectKey) {
		return nil
	}
	root := s.rootOf(projectKey)
	if root == "" {
		return nil
	}
	dir := repoDirOf(root, cwd)
	found := s.cachedDocHints(dir)
	if len(found) == 0 {
		return nil
	}
	seen, err := s.docHintSeen(sid)
	if err != nil {
		return nil
	}
	for _, h := range found {
		if seen[h.issue] || s.issueHasFlow(h.issue) {
			continue
		}
		seen[h.issue] = true
		s.markDocHintSeen(sid, seen)
		return &stagenote.DocHint{Doc: h.doc, Issue: h.issue}
	}
	return nil
}

// issueHasFlow reports whether the issue is linked to a work item whose flow is in progress.
func (s *Service) issueHasFlow(issue string) bool {
	items, err := s.store.WorkItemsLinkedToIssue(issue)
	if err != nil {
		return true // a store that cannot answer is not a reason to hint
	}
	for _, it := range items {
		if ws, ok, err := s.store.GetWorkStage(it.ID); err == nil && ok && ws.Open() {
			return true
		}
	}
	return false
}

// docHintSeen reads the issue ids this session was already told about.
func (s *Service) docHintSeen(sid string) (map[string]bool, error) {
	raw, err := s.store.GetWorkKV(docHintKey(sid))
	if err != nil {
		return nil, err
	}
	var ids []string
	if raw != "" {
		_ = json.Unmarshal([]byte(raw), &ids)
	}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		seen[id] = true
	}
	return seen, nil
}

// markDocHintSeen records the hint for the session (bounded: the record is a hint, not a log).
func (s *Service) markDocHintSeen(sid string, seen map[string]bool) {
	ids := make([]string, 0, len(seen))
	for id := range seen {
		if len(ids) >= docHintSeenMax {
			break
		}
		ids = append(ids, id)
	}
	raw, err := json.Marshal(ids)
	if err != nil {
		return
	}
	if err := s.store.SetWorkKV(docHintKey(sid), string(raw)); err != nil {
		slog.Warn("stage doc hint record", "session", sid, "err", err)
	}
}

// cachedDocHints is scanDocHints with a short-lived cache.
func (s *Service) cachedDocHints(dir string) []docHint {
	now := s.now()
	s.docHints.mu.Lock()
	if c, ok := s.docHints.m[dir]; ok && now.Sub(c.at) < docHintTTL {
		s.docHints.mu.Unlock()
		return c.found
	}
	s.docHints.mu.Unlock()
	// The beats of every session of the repository arrive together when the answer expires: they
	// share one scan (a git log plus a git show per candidate) instead of each running it.
	found, _ := s.hintFlight.do(dir, func() ([]docHint, error) { return s.scanDocHints(dir), nil })
	s.docHints.mu.Lock()
	if s.docHints.m == nil || len(s.docHints.m) > 256 {
		s.docHints.m = map[string]cachedDocHints{}
	}
	s.docHints.m[dir] = cachedDocHints{at: now, found: found}
	s.docHints.mu.Unlock()
	return found
}

// scanDocHints reads the design / plan documents the newest commits of the repository at dir
// added or changed, and the issue id each one names in its header.
func (s *Service) scanDocHints(dir string) []docHint {
	out, err := s.git(dir, gitOutCap, "log", "-n", strconv.Itoa(docHintCommits), "--since="+docHintWindow,
		"--diff-filter=AM", "--pretty=format:", "--name-only", "--", docDirOfRole(jobstore.WorkDocRoleDesign), docDirOfRole(jobstore.WorkDocRolePlan))
	if err != nil {
		return nil
	}
	var found []docHint
	seen := map[string]bool{}
	for _, line := range strings.Split(out, "\n") {
		rel := strings.TrimSpace(strings.ReplaceAll(line, "\\", "/"))
		if seen[rel] || !isDocOfRole(rel) {
			continue
		}
		seen[rel] = true
		body, err := s.git(dir, gitOutCap, "show", "HEAD:./"+rel)
		if err != nil {
			continue
		}
		for _, is := range issueIDToken.FindAllString(firstLines(body, docLinkScanLines), -1) {
			found = append(found, docHint{doc: rel, issue: is})
			break
		}
	}
	return found
}

// isDocOfRole reports whether rel is a document of a doc role: <docs/design|docs/plans>/x.md.
func isDocOfRole(rel string) bool {
	if !strings.HasSuffix(rel, ".md") {
		return false
	}
	for _, sub := range []string{docDirOfRole(jobstore.WorkDocRoleDesign), docDirOfRole(jobstore.WorkDocRolePlan)} {
		if rest, ok := strings.CutPrefix(rel, sub+"/"); ok && !strings.Contains(rest, "/") {
			return true
		}
	}
	return false
}

// repoDirOf is the git work tree the directory cwd sits in, looked up from cwd up to root (the
// answer when cwd is not inside one, or is not inside root at all).
func repoDirOf(root, cwd string) string {
	root, cwd = filepath.Clean(root), filepath.Clean(cwd)
	if rel, err := filepath.Rel(root, cwd); err != nil || strings.HasPrefix(rel, "..") {
		return root
	}
	for dir := cwd; ; dir = filepath.Dir(dir) {
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			return dir
		}
		if dir == root || filepath.Dir(dir) == dir {
			return root
		}
	}
}
