package stage

import (
	"errors"
	"fmt"
	"os/exec"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/jobstore"
)

// Gate is the answer of one step's gate. Missing is written so it tells the agent what to
// do next. NeedsHuman means the gate cannot be judged here (or only a person can pass it):
// the flow stays on the step and the item belongs in the person's queue — never an error.
type Gate struct {
	Step       string   `json:"step"`
	OK         bool     `json:"ok"`
	Missing    []string `json:"missing"`
	NeedsHuman bool     `json:"needs_human"`
}

func (g Gate) fail(msg string) Gate {
	g.OK = false
	g.Missing = append(g.Missing, msg)
	return g
}

func (g Gate) human(msg string) Gate {
	g = g.fail(msg)
	g.NeedsHuman = true
	return g
}

func (g Gate) finish() Gate {
	g.OK = len(g.Missing) == 0
	if g.OK {
		g.NeedsHuman = false
	}
	if g.Missing == nil {
		g.Missing = []string{}
	}
	return g
}

const (
	// designIssueLines is how many leading lines of the design doc must name the issue.
	designIssueLines = 20
	gitOutCap        = 256 * 1024
	// maxListed caps how many unfinished todos / runs a Missing line spells out.
	maxListed = 5
)

var shaRe = regexp.MustCompile(`^[0-9a-fA-F]{7,64}$`)

// fullShaRe is a complete commit id (sha1 or sha256): the only form whose meaning cannot change
// later (an abbreviation may become ambiguous), so the only one an answer is kept for.
var fullShaRe = regexp.MustCompile(`^([0-9a-fA-F]{40}|[0-9a-fA-F]{64})$`)

// evalInput is what a gate looks at, read once per evaluation.
type evalInput struct {
	ws    jobstore.WorkStage
	item  jobstore.WorkItem
	links []jobstore.WorkLink
	// verifyTemplates are the workflow templates the verify gate looks for.
	verifyTemplates []string
	// repo is the project's execution root; "" when the project is unknown here.
	repo string
	// codeRepo is the git work tree the flow's code lives in (the project root unless the
	// flow names a nested repository or its docs sit in one); codeRel is its sub-directory
	// relative to repo, "" for the root.
	codeRepo, codeRel string
	// verifyCmd is the project's check command ("" = none): stage.verify_cmd of the server
	// configuration, else the code repository's .gofer/stage.yaml as of the flow's start
	// commit. verifyCmdSource says which ("config" or "<repo>/.gofer/stage.yaml@<commit>").
	verifyCmd, verifyCmdSource string
	// selfVerify is true when the flow is a small one of a project that lets the agent finish
	// the verify step itself (stage.small_self_verify, default on): then a finished run of a
	// template kept in the project's own repository counts too, and nothing on that step needs
	// a person.
	selfVerify bool
}

func (in evalInput) linksOf(kind, role string) []jobstore.WorkLink {
	var out []jobstore.WorkLink
	for _, l := range in.links {
		if l.Kind == kind && (role == "" || l.Role == role) {
			out = append(out, l)
		}
	}
	return out
}

// runLinksOf is linksOf limited to the links the flow's current run made (a plan or a job
// belongs to one run; documents and issues are the work item's and use linksOf).
func (in evalInput) runLinksOf(kind, role string) []jobstore.WorkLink {
	var out []jobstore.WorkLink
	for _, l := range in.linksOf(kind, role) {
		if jobstore.RunMatches(l.StageRun, in.ws.Run) {
			out = append(out, l)
		}
	}
	return out
}

func (in evalInput) hasStep(name string) bool {
	for _, s := range in.ws.Steps {
		if s == name {
			return true
		}
	}
	return false
}

// evalInputOf reads what a gate of ws looks at: the item's links, the project's verify
// templates and the project's execution root.
func (s *Service) evalInputOf(ws jobstore.WorkStage, item jobstore.WorkItem) (evalInput, error) {
	return s.evalInputWith(ws, item, true)
}

// evalInputWith is evalInputOf with optional verifyCmd resolution: gate checks for
// non-verify steps (design / review / plan / doing) never inspect verifyCmd, so skipping
// flowVerifyCmd avoids spawning git subprocesses on every stage.Waiting() poll (gofer-9bhs).
func (s *Service) evalInputWith(ws jobstore.WorkStage, item jobstore.WorkItem, needVerifyCmd bool) (evalInput, error) {
	links, err := s.store.ListWorkLinksRole(ws.WorkItemID, "")
	if err != nil {
		return evalInput{}, err
	}
	in := evalInput{ws: ws, item: item, links: links, verifyTemplates: slices.Clone(config.DefaultStageVerifyTemplates), repo: s.repoOf(item)}
	in.selfVerify = ws.Template == TemplateSmall
	if c := s.config(); c != nil {
		in.verifyTemplates = c.StageVerifyTemplatesFor(item.ProjectKey)
		in.selfVerify = in.selfVerify && c.StageSmallSelfVerifyFor(item.ProjectKey)
	}
	in.codeRepo, in.codeRel = in.resolveCodeRepo()
	if needVerifyCmd {
		in.verifyCmd, in.verifyCmdSource = s.flowVerifyCmd(item.ProjectKey, &ws, in.repo, in.codeRepo, in.codeRel)
	}
	// A doc this step needs and nobody linked: the flow may find it itself (autolink.go).
	s.autoLinkDocs(&in)
	return in, nil
}

// repoOf is the execution root of the item's project; "" when the project is unknown here.
func (s *Service) repoOf(item jobstore.WorkItem) string {
	c := s.config()
	if c == nil || item.ProjectKey == "" {
		return ""
	}
	p, ok := c.Projects[item.ProjectKey]
	if !ok {
		return ""
	}
	return c.ExecPath(p)
}

// evaluate runs the gate of the flow's current step.
func (s *Service) evaluate(in evalInput) Gate {
	g := Gate{Step: in.ws.StepName(), Missing: []string{}}
	switch g.Step {
	case StepDesign:
		return s.designGate(in, g)
	case StepReview:
		return s.reviewGate(in, g)
	case StepPlan:
		return s.planGate(in, g)
	case StepDoing:
		return s.doingGate(in, g)
	case StepVerify:
		return s.verifyGate(in, g)
	default: // done: no gate
		return g.finish()
	}
}

// gitOut runs a read-only git command in the project root.
func (s *Service) gitOut(in evalInput, args ...string) (string, error) {
	return s.gitAt(in.repo, args...)
}

// gitAt runs a read-only git command in dir (a work tree under the project root).
func (s *Service) gitAt(dir string, args ...string) (string, error) {
	if dir == "" {
		return "", errors.New("the work item's project is not registered on this server")
	}
	return s.git(dir, gitOutCap, args...)
}

// gitReady checks that the project root is a git work tree this server can read; the reason
// is the needs_human text.
func (s *Service) gitReady(in evalInput) error { return s.gitReadyAt(in.repo) }

// gitReadyAt is gitReady for the work tree dir.
func (s *Service) gitReadyAt(dir string) error {
	out, err := s.gitAt(dir, "rev-parse", "--is-inside-work-tree")
	if err != nil || strings.TrimSpace(out) != "true" {
		reason := "not a git work tree"
		if err != nil {
			reason = err.Error()
		}
		return fmt.Errorf("git is not readable in the project root from this server (%s)", reason)
	}
	return nil
}

// cleanDocPath validates a doc link's repository-relative path.
func cleanDocPath(p string) (string, bool) {
	p = strings.TrimSpace(strings.ReplaceAll(p, "\\", "/"))
	if p == "" || strings.HasPrefix(p, "/") || strings.Contains(p, ":") {
		return "", false
	}
	c := path.Clean(p)
	if c == "." || c == ".." || strings.HasPrefix(c, "../") {
		return "", false
	}
	return c, true
}

// docCommitted reports whether git has a commit touching rel on HEAD. A git failure is
// returned as an error (needs_human), not as "not committed".
func (s *Service) docCommitted(dir, rel string) (bool, error) {
	out, err := s.gitAt(dir, "log", "-1", "--format=%H", "--", rel)
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(out) != "", nil
}

func (s *Service) designGate(in evalInput, g Gate) Gate {
	docs := in.linksOf(jobstore.WorkLinkDoc, jobstore.WorkDocRoleDesign)
	issues := in.linksOf(jobstore.WorkLinkIssue, "")
	if len(docs) == 0 {
		g = g.fail("link the design doc to the work item (a doc link with role design, a repository-relative path)")
	}
	if len(issues) == 0 {
		g = g.fail("link the issue the design is about to the work item; the design doc must name it in its first 20 lines")
	}
	if len(docs) == 0 || len(issues) == 0 {
		return g.finish()
	}
	ready := map[string]bool{}
	for _, d := range docs {
		rel, ok := cleanDocPath(d.Ref)
		if !ok {
			g = g.fail(fmt.Sprintf("design doc %q must be a repository-relative path inside the project", d.Ref))
			continue
		}
		dir, relIn, _ := in.docRepoOf(d.Ref)
		if !ready[dir] {
			if err := s.gitReadyAt(dir); err != nil {
				return g.human(err.Error()).finish()
			}
			ready[dir] = true
		}
		committed, err := s.docCommitted(dir, relIn)
		if err != nil {
			return g.human("cannot read git history of the design doc: " + err.Error()).finish()
		}
		if !committed {
			g = g.fail(fmt.Sprintf("design doc %s is not committed on the project's current branch: commit it", rel))
			continue
		}
		body, err := s.gitAt(dir, "show", "HEAD:./"+relIn)
		if err != nil {
			return g.human("cannot read the committed design doc: " + err.Error()).finish()
		}
		head := firstLines(body, designIssueLines)
		named := false
		ids := make([]string, 0, len(issues))
		for _, is := range issues {
			ids = append(ids, is.Ref)
			if strings.Contains(head, is.Ref) {
				named = true
			}
		}
		if !named {
			g = g.fail(fmt.Sprintf("design doc %s must name the issue (%s) in its first %d lines: put the issue id in the header, then commit", rel, strings.Join(ids, " or "), designIssueLines))
		}
	}
	return g.finish()
}

func firstLines(s string, n int) string {
	lines := strings.SplitN(s, "\n", n+1)
	if len(lines) > n {
		lines = lines[:n]
	}
	return strings.Join(lines, "\n")
}

func (s *Service) reviewGate(in evalInput, g Gate) Gate {
	if in.ws.ApprovedStep == in.ws.Step {
		return g.finish()
	}
	reviewMax := in.ws.ReviewMax
	if reviewMax <= 0 {
		reviewMax = DefaultReviewMax
	}
	var rounds []jobstore.WorkLink
	for _, l := range in.runLinksOf(jobstore.WorkLinkJob, jobstore.WorkJobRoleReview) {
		if l.CreatedAt >= in.ws.StepEnteredAt {
			rounds = append(rounds, l)
		}
	}
	sort.SliceStable(rounds, func(i, j int) bool { return rounds[i].CreatedAt < rounds[j].CreatedAt })
	ids := make([]string, 0, len(rounds))
	for _, l := range rounds {
		ids = append(ids, l.Ref)
	}
	jobs, err := s.store.GetJobsByIDs(ids)
	if err != nil {
		return g.human("cannot read the review jobs: " + err.Error()).finish()
	}
	var notes []string
	pending := false
	for i, l := range rounds {
		if i >= reviewMax {
			break
		}
		rec, found := jobs[l.Ref]
		switch {
		case !found:
			notes = append(notes, fmt.Sprintf("review job %s does not exist", l.Ref))
		case rec.ResultDecision == "pass":
			return g.finish()
		case rec.ResultDecision == "":
			pending = true
			notes = append(notes, fmt.Sprintf("review job %s has not reported a result yet", l.Ref))
		default:
			notes = append(notes, fmt.Sprintf("review job %s decided %s", l.Ref, rec.ResultDecision))
		}
	}
	if len(rounds) >= reviewMax && !pending {
		g = g.human(fmt.Sprintf("review rounds are used up (max %d, %s): only a person can approve now", reviewMax, strings.Join(notes, "; ")))
		return g.finish()
	}
	for _, n := range notes {
		g = g.fail(n)
	}
	if pending {
		return g.finish()
	}
	return g.fail(fmt.Sprintf("get a review job to pass: link a job with role review whose result decision is pass (round %d of max %d), or ask a person to approve", len(rounds)+1, reviewMax)).finish()
}

func (s *Service) planGate(in evalInput, g Gate) Gate {
	plans := in.runLinksOf(jobstore.WorkLinkPlan, "")
	if len(plans) == 0 {
		g = g.fail("link a gofer plan to the work item (create it with gofer plan create, then link it)")
		if in.ws.Run > 1 {
			g = g.fail(fmt.Sprintf("this is run %d of the flow: plans linked in an earlier run do not count, create a plan or link the earlier one again", in.ws.Run))
		}
	}
	for _, l := range plans {
		_, found, err := s.store.GetPlan(l.Ref)
		if err != nil {
			return g.human("cannot read plan " + l.Ref + ": " + err.Error()).finish()
		}
		if !found {
			g = g.fail(fmt.Sprintf("plan %s does not exist: link an existing plan", l.Ref))
			continue
		}
		todos, err := s.store.ListTodosByPlan(l.Ref)
		if err != nil {
			return g.human("cannot read the todos of plan " + l.Ref + ": " + err.Error()).finish()
		}
		if len(todos) == 0 {
			g = g.fail(fmt.Sprintf("plan %s has no todo: add at least one with gofer plan add-todo", l.Ref))
		}
	}
	if !in.ws.PlanDoc {
		return g.finish()
	}
	docs := in.linksOf(jobstore.WorkLinkDoc, jobstore.WorkDocRolePlan)
	if len(docs) == 0 {
		return g.fail("link the plan doc to the work item (a doc link with role plan, a repository-relative path) and commit it").finish()
	}
	ready := map[string]bool{}
	for _, d := range docs {
		rel, ok := cleanDocPath(d.Ref)
		if !ok {
			g = g.fail(fmt.Sprintf("plan doc %q must be a repository-relative path inside the project", d.Ref))
			continue
		}
		dir, relIn, _ := in.docRepoOf(d.Ref)
		if !ready[dir] {
			if err := s.gitReadyAt(dir); err != nil {
				return g.human(err.Error()).finish()
			}
			ready[dir] = true
		}
		committed, err := s.docCommitted(dir, relIn)
		if err != nil {
			return g.human("cannot read git history of the plan doc: " + err.Error()).finish()
		}
		if !committed {
			g = g.fail(fmt.Sprintf("plan doc %s is not committed on the project's current branch: commit it", rel))
		}
	}
	return g.finish()
}

func (s *Service) doingGate(in evalInput, g Gate) Gate {
	plans := in.runLinksOf(jobstore.WorkLinkPlan, "")
	if len(plans) == 0 {
		if in.hasStep(StepPlan) {
			g = g.fail("link a gofer plan to the work item: the doing step is judged by its todos")
		}
		return g.finish()
	}
	unfinished := 0
	var listed []string
	for _, l := range plans {
		todos, err := s.store.ListTodosByPlan(l.Ref)
		if err != nil {
			return g.human("cannot read the todos of plan " + l.Ref + ": " + err.Error()).finish()
		}
		for _, t := range todos {
			// A sent-back item (revision) is history: its replacements carry the work, so it
			// is not unfinished, and it is not done either.
			if t.Status == jobstore.TodoDone || t.Status == jobstore.TodoSkipped || t.Status == jobstore.TodoRevision {
				continue
			}
			unfinished++
			if len(listed) < maxListed {
				listed = append(listed, fmt.Sprintf("todo %s (%s) of plan %s", t.TodoID, t.Status, l.Ref))
			}
		}
	}
	if unfinished > 0 {
		msg := "finish or skip every todo of the linked plan: " + strings.Join(listed, ", ")
		if unfinished > len(listed) {
			msg += fmt.Sprintf(" and %d more", unfinished-len(listed))
		}
		g = g.fail(msg)
	}
	return g.finish()
}

func (s *Service) verifyGate(in evalInput, g Gate) Gate {
	in = in.atCode()
	if in.ws.DoingDoneSHA == "" {
		return g.human("the commit the doing step finished on was not recorded (git was not readable then): a person has to confirm the verification").finish()
	}
	if !shaRe.MatchString(in.ws.DoingDoneSHA) {
		return g.human("the recorded doing commit is not a valid commit id: a person has to confirm the verification").finish()
	}
	if err := s.gitReady(in); err != nil {
		return g.human(err.Error()).finish()
	}
	templates := in.verifyTemplates
	short := in.ws.DoingDoneSHA
	if len(short) > 8 {
		short = short[:8]
	}
	var after, undecided, otherCmd, otherRepo, repoTpl int
	for _, tpl := range templates {
		f := jobstore.WorkflowListFilter{Status: jobstore.WorkflowDone, Template: tpl}
		if in.item.ProjectKey != "" {
			f.ProjectKeys = []string{in.item.ProjectKey}
		}
		runs, _, err := s.store.ListWorkflowsPage(f, 50, 0)
		if err != nil {
			return g.human("cannot read the workflow runs: " + err.Error()).finish()
		}
		for _, w := range runs {
			if w.CreatedAt < in.ws.StepEnteredAt {
				continue
			}
			if kind := verifyRunKindOf(in, w); kind != verifyRunJudged {
				switch kind {
				case verifyRunUndecided:
					undecided++
				case verifyRunOtherCmd:
					otherCmd++
				case verifyRunOtherRepo:
					otherRepo++
				case verifyRunRepoTpl:
					repoTpl++
				}
				continue
			}
			contains, err := s.runContains(in, w.ID, in.ws.DoingDoneSHA)
			if err != nil {
				undecided++
				continue
			}
			after++
			if contains {
				return g.finish()
			}
		}
	}
	want := strings.Join(templates, ", ")
	if in.selfVerify {
		return g.selfVerifyUnmet(in, want, short, verifyCounts{undecided, otherCmd, otherRepo, after}).finish()
	}
	if in.verifyCmd == "" && onlyBuiltinVerify(templates) {
		return g.human(noVerifyCmdMessage(in.ws)).finish()
	}
	if undecided > 0 {
		return g.human(fmt.Sprintf("%d finished run(s) of workflow template(s) [%s] could not be matched to commit %s (no recorded base commit, or git cannot compare it here): a person has to confirm", undecided, want, short)).finish()
	}
	if otherCmd > 0 {
		g = g.fail(fmt.Sprintf("%d finished run(s) of the built-in verify template did not run the project's check command (from %s): run `gofer wf run --template verify` without --var cmd", otherCmd, in.verifyCmdSource))
	}
	if otherRepo > 0 {
		g = g.fail(fmt.Sprintf("%d finished run(s) of the built-in verify template checked out another repository than the flow's code repository (%s): run `gofer wf run --template verify --var repo=%s`", otherRepo, in.codeRepoLabel(), in.codeRel))
	}
	if repoTpl > 0 {
		g = g.fail(fmt.Sprintf("%d finished run(s) of a template kept in the repository (.gofer/workflows) are not counted by the gate (the agent can edit it): put the template in the server's global template directory", repoTpl))
	}
	if after > 0 {
		g = g.fail(fmt.Sprintf("%d finished run(s) of [%s] ran on commits that do not contain %s (where doing finished): run it again on the current HEAD", after, want, short))
	} else if otherCmd == 0 && otherRepo == 0 && repoTpl == 0 {
		g = g.fail(fmt.Sprintf("no finished run of workflow template(s) [%s] started after doing finished: run one on the commit that contains %s (gofer wf run --template <name>)", want, short))
	}
	return g.finish()
}

// runContains reports whether the workflow run runID started on a commit that contains sha:
// the verify gate's "this run verifies that flow" criterion, and the one the 「等我」 verify
// card uses too. An error means the run cannot be matched here (no recorded base commit, git
// cannot compare it), which the gate counts as undecided.
func (s *Service) runContains(in evalInput, runID, sha string) (bool, error) {
	jobs, err := s.store.ListWorkflowJobs(runID)
	if err != nil {
		return false, fmt.Errorf("cannot read the jobs of workflow run %s: %w", runID, err)
	}
	base := ""
	for _, j := range jobs {
		if j.BaseSHA != "" {
			base = j.BaseSHA
			break
		}
	}
	if !shaRe.MatchString(base) {
		return false, fmt.Errorf("workflow run %s recorded no base commit", runID)
	}
	return s.isAncestor(in, sha, base)
}

// isAncestor runs `git merge-base --is-ancestor <anc> <desc>`: true when desc is anc or a
// descendant of it. Exit status 1 is a plain "no"; anything else (an unknown commit, git
// missing) is an error, which the caller counts as undecidable.
func (s *Service) isAncestor(in evalInput, anc, desc string) (bool, error) {
	// Ancestry between two full commit ids never changes once both exist, so an answer is kept:
	// every 「等我」 view of a flow at its verify step asks it again for each recent run.
	key := ancestryKey{dir: in.repo, anc: anc, desc: desc}
	memoable := fullShaRe.MatchString(anc) && fullShaRe.MatchString(desc)
	if memoable {
		if ok, hit := s.ancestry.get(key, time.Time{}, 0); hit {
			return ok, nil
		}
	}
	_, err := s.gitOut(in, "merge-base", "--is-ancestor", anc, desc)
	if err == nil {
		if memoable {
			s.ancestry.put(key, true, time.Time{})
		}
		return true, nil
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) && ee.ExitCode() == 1 {
		if memoable {
			s.ancestry.put(key, false, time.Time{})
		}
		return false, nil
	}
	return false, err
}
