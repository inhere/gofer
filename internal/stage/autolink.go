package stage

import (
	"log/slog"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/jobstore"
)

// A flow at its design / plan step wants that step's document linked (a doc link with role
// design / plan). Agents forget `gofer work link --doc`, while the document itself already
// names the flow's issue in its header — the very rule the design gate applies to a linked
// doc. So when the role has no link yet, the service looks in the flow's code repository
// (the repository the gates resolve, plus the repositories nested one level below it, the way
// diskIssueTitle looks up an issue) for a COMMITTED docs/design|docs/plans/*.md whose leading
// lines name one of the flow's issues, and links the most recently committed one. Only
// committed files count, exactly like the gates: a draft in the working tree is a mistake to
// be fixed, not a link. An existing link of the same role is never replaced.

const (
	// docLinkScanLines is how many leading lines of a candidate document must name the issue.
	docLinkScanLines = 15
	// docCandidatesMax caps how many candidate documents (those mentioning an issue id) of one
	// role are read per scan.
	docCandidatesMax = 50
	// autoLinkTTL keeps one scan's answer: without it every view of a design-step flow would
	// run git again (one grep plus one show per candidate).
	autoLinkTTL = 30 * time.Second
	// docScanParallel bounds how many repositories one scan reads at the same time.
	docScanParallel = 8
)

// AutoLinkBy is the journal actor of a link this server made on the flow's behalf.
const AutoLinkBy = "system:stage"

// docDirOfRole is the directory (relative to a repository) a doc link of role lives in.
func docDirOfRole(role string) string {
	if role == jobstore.WorkDocRolePlan {
		return "docs/plans"
	}
	return "docs/design"
}

// cachedDocScan is one scan's answer: the project-root-relative path of the document, the
// issue it named and the commit time that ranked it.
//
// The answer is kept per repository: head is the repository's HEAD it was read at (repoHead),
// which is its validity ("" when HEAD could not be read cheaply: then at ages it out after
// autoLinkTTL).
type cachedDocScan struct {
	at       time.Time
	head     string
	rel, iss string
	commitAt int64
}

// docScanCache keeps the per-repository answers of the auto-link document scan (autolink.go).
type docScanCache struct {
	mu sync.Mutex
	m  map[string]cachedDocScan
}

// autoLinkDocs links the document the flow's current step needs when nobody linked it yet: a
// design doc at the design step, a plan doc at the plan step of a template that asks for one.
// It runs where a gate is evaluated (never on the per-turn heartbeat), and every answer is
// cached (autoLinkTTL), so no view of a flow runs the same scan twice.
func (s *Service) autoLinkDocs(in *evalInput) {
	if !in.ws.Open() {
		return
	}
	role := ""
	switch in.ws.StepName() {
	case StepDesign:
		role = jobstore.WorkDocRoleDesign
	case StepPlan:
		if in.ws.PlanDoc {
			role = jobstore.WorkDocRolePlan
		}
	}
	if role != "" {
		s.autoLinkDoc(in, role)
	}
}

// autoLinkDoc links the newest committed document of role that names one of the flow's issues,
// when the flow has no doc link of that role yet; the link is appended to in.links. Every
// failure is a plain "nothing found" (the gate then reports what is missing as before).
func (s *Service) autoLinkDoc(in *evalInput, role string) {
	if in.repo == "" || in.codeRepo == "" || len(in.linksOf(jobstore.WorkLinkDoc, role)) > 0 {
		return
	}
	var ids []string
	for _, l := range in.linksOf(jobstore.WorkLinkIssue, "") {
		if ref := strings.TrimSpace(l.Ref); ref != "" {
			ids = append(ids, ref)
		}
	}
	if len(ids) == 0 {
		return
	}
	rel, issue := s.cachedDocScan(in.docScanRepos(s), role, ids)
	if rel == "" {
		return
	}
	link, err := s.store.AddWorkLinkRole(in.item.ID, jobstore.WorkLinkDoc, rel, role, AutoLinkBy)
	if err != nil {
		return
	}
	in.links = append(in.links, link)
	s.noteAutoLink(in.item, role, rel, issue)
}

// docScanRepos is where autoLinkDoc looks: the flow's code repository first, then (only when
// the flow named no repository of its own) the repositories nested one level below it.
func (in *evalInput) docScanRepos(s *Service) []scanRepo {
	out := []scanRepo{{dir: in.codeRepo, rel: in.codeRel}}
	if in.ws.Repo != "" {
		return out
	}
	for _, rel := range s.nestedReposOf(in.repo) {
		out = append(out, scanRepo{dir: filepath.Join(in.repo, filepath.FromSlash(rel)), rel: rel})
	}
	return out
}

// scanRepo is one repository the auto-link scan reads: its work tree and its directory
// relative to the project root ("" for the root itself).
type scanRepo struct{ dir, rel string }

// noteAutoLink records the link in the flow's journal, in the item's project language.
func (s *Service) noteAutoLink(item jobstore.WorkItem, role, ref, issue string) {
	key := "stage.doc.linked_design"
	if role == jobstore.WorkDocRolePlan {
		key = "stage.doc.linked_plan"
	}
	text := i18n.T(s.langOf(item.ProjectKey), key, "doc", ref, "issue", issue)
	if err := s.store.AppendStageJournal(item.ID, text, AutoLinkBy, jobstore.WorkLevelMilestone, jobstore.StageEvent{Kind: HistDocLinked}); err != nil {
		slog.Warn("stage auto link journal", "work_item", item.ID, "err", err)
	}
}

// cachedDocScan is scanDocLink over repos with a short-lived cache keyed by repository, role
// and issues. The newest commit wins across the repositories too.
func (s *Service) cachedDocScan(repos []scanRepo, role string, issues []string) (string, string) {
	key := role + "|" + strings.Join(issues, ",") + "|"
	for _, r := range repos {
		key += r.dir + ";"
	}
	// A scan only reads committed content (git grep / git show at HEAD, a path's commit time),
	// so one repository's answer holds until that repository's HEAD moves (scanRepoCached).
	// Concurrent views of the same scan share one run, and a cold scan reads its repositories in
	// parallel: a project root with dozens of nested repositories and worktrees otherwise costs
	// dozens of git processes in a row on every view of a design-step flow.
	res, _ := s.scanFlight.do(key, func() (docScanResult, error) {
		got := make([]cachedDocScan, len(repos))
		sem := make(chan struct{}, docScanParallel)
		var wg sync.WaitGroup
		for i, r := range repos {
			wg.Add(1)
			sem <- struct{}{}
			go func() {
				defer wg.Done()
				defer func() { <-sem }()
				got[i] = s.scanRepoCached(r, role, issues)
			}()
		}
		wg.Wait()
		out := docScanResult{}
		bestAt := int64(-1)
		for _, c := range got {
			if c.rel != "" && c.commitAt > bestAt {
				out.rel, out.issue, bestAt = c.rel, c.iss, c.commitAt
			}
		}
		return out, nil
	})
	return res.rel, res.issue
}

// docScanResult is the answer of one scan over all the repositories.
type docScanResult struct{ rel, issue string }

// scanRepoCached is scanDocLink over one repository, kept while the repository's HEAD stays the
// same (or, when HEAD cannot be read cheaply, for autoLinkTTL).
func (s *Service) scanRepoCached(r scanRepo, role string, issues []string) cachedDocScan {
	key := role + "|" + strings.Join(issues, ",") + "|" + r.dir
	head := repoHead(r.dir)
	now := s.now()
	s.docScan.mu.Lock()
	if c, ok := s.docScan.m[key]; ok && (head != "" && c.head == head || head == "" && now.Sub(c.at) < autoLinkTTL) {
		s.docScan.mu.Unlock()
		return c
	}
	s.docScan.mu.Unlock()
	rel, issue, at := s.scanDocLink(r, role, issues)
	c := cachedDocScan{at: now, head: head, rel: rel, iss: issue, commitAt: at}
	s.docScan.mu.Lock()
	if s.docScan.m == nil || len(s.docScan.m) > 1024 {
		s.docScan.m = map[string]cachedDocScan{}
	}
	s.docScan.m[key] = c
	s.docScan.mu.Unlock()
	return c
}

// scanDocLink finds the most recently committed tracked document of role in one repository whose
// first docLinkScanLines lines name one of issues — as its project-root-relative path, the issue
// it named and that commit time. "" when there is none.
//
// One `git grep` over HEAD picks the candidates (documents that mention an issue id anywhere);
// only those are read and checked against the header rule. Reading every document of the
// directory instead cost one git process per file on each scan, which made every 「等我」 view of
// a design-step flow in a repository with a hundred design docs take tens of seconds.
func (s *Service) scanDocLink(r scanRepo, role string, issues []string) (string, string, int64) {
	sub := docDirOfRole(role)
	args := []string{"grep", "-l", "-I", "-F"}
	for _, is := range issues {
		args = append(args, "-e", is)
	}
	args = append(args, "HEAD", "--", sub)
	out, err := s.git(r.dir, gitOutCap, args...)
	if err != nil {
		return "", "", 0 // exit 1 = nothing matched; any other failure is "nothing found" too
	}
	best, bestIssue, bestAt := "", "", int64(-1)
	read := 0
	for _, line := range strings.Split(out, "\n") {
		p := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "HEAD:"))
		if !strings.HasPrefix(p, sub+"/") || !strings.HasSuffix(p, ".md") {
			continue
		}
		if strings.Contains(strings.TrimPrefix(p, sub+"/"), "/") {
			continue // the pattern is <sub>/*.md: a sub-directory is not a doc of the flow
		}
		if read >= docCandidatesMax {
			break
		}
		read++
		body, err := s.git(r.dir, gitOutCap, "show", "HEAD:./"+p)
		if err != nil {
			continue
		}
		head := firstLines(body, docLinkScanLines)
		named := ""
		for _, is := range issues {
			if mentionsID(head, is) {
				named = is
				break
			}
		}
		if named == "" {
			continue
		}
		if at := s.commitTime(r.dir, p); at > bestAt {
			best, bestIssue, bestAt = projectRel(r.rel, p), named, at
		}
	}
	return best, bestIssue, bestAt
}

// projectRel is the project-root-relative form of a path inside the repository at rel (the
// form a doc link carries, and the one `gofer work link --doc` completes to).
func projectRel(repoRel, rel string) string {
	if repoRel == "" {
		return rel
	}
	return repoRel + "/" + rel
}

// commitTime is the unix time of the newest commit touching rel (0 when git cannot tell).
func (s *Service) commitTime(dir, rel string) int64 {
	out, err := s.git(dir, 1024, "log", "-1", "--format=%ct", "--", rel)
	if err != nil {
		return 0
	}
	at, err := strconv.ParseInt(strings.TrimSpace(out), 10, 64)
	if err != nil {
		return 0
	}
	return at
}

// mentionsID reports whether text names the issue id as a whole word: gofer-1 is not named by a
// doc that says gofer-12 or x-gofer-1.
func mentionsID(text, id string) bool {
	if id == "" {
		return false
	}
	for i := 0; ; {
		j := strings.Index(text[i:], id)
		if j < 0 {
			return false
		}
		start, end := i+j, i+j+len(id)
		if (start == 0 || !isIDByte(text[start-1])) && (end == len(text) || !isIDByte(text[end])) {
			return true
		}
		i = start + 1
	}
}

func isIDByte(b byte) bool {
	return b == '-' || b == '_' || b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}
