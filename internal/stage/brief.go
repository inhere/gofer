package stage

import (
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/jobstore"
)

// The task book of one step (design 2026-12-03-flows-page-phase2 §4 / §6.1): what the person
// would otherwise have to write by hand before handing the step to a job or a session. It is
// generated from the stored flow — the step, the gate's own missing items and the links — so
// the console, the CLI and a session all read the same wording, and it is only ever made for
// the step the flow stands on (a brief for a step the flow has left would hand out stale work).

// ErrNotCurrentStep is returned by Brief when the asked step is not the flow's current one.
// The entry layer answers it with 409: read the flow's status and ask again.
var ErrNotCurrentStep = errors.New("the flow is not at that step any more; read its status and ask again")

// BriefWorkflow is the workflow run a step's brief tells the reader to start: the verify step
// only, and built from the same evalInput the verify gate judges a run with (verifycmd.go,
// verifyrepo.go, verifyrun.go), so a run started with these variables is the one that counts.
type BriefWorkflow struct {
	Template string            `json:"template"`
	Vars     map[string]string `json:"vars"`
}

// Brief is the task book of one step.
type Brief struct {
	Step string `json:"step"`
	// Text is the whole task book (what to deliver, what the gate still needs, the links, the
	// last back reason, the review annotations, the finish command).
	Text string `json:"text"`
	// Gate is the current step's gate as `stage status` shows it (a person's approval waives a
	// gate this server cannot judge, exactly as `done` does).
	Gate Gate `json:"gate"`
	// Expect is the flow's fingerprint: a dispatch made from this brief sends it back, so a
	// flow that moved meanwhile is refused instead of receiving stale work (fingerprint.go).
	Expect string `json:"expect"`
	// Workflow is set on the verify step when the flow's templates include the built-in
	// `verify` one: the template and the variables a run has to use to be counted.
	Workflow *BriefWorkflow `json:"workflow,omitempty"`
}

// Brief returns the task book of the flow of work item id for its current step (step "" = the
// current one; another step is ErrNotCurrentStep, a finished flow jobstore.ErrStageClosed).
// The text is in lang.
func (s *Service) Brief(id, step string, lang i18n.Lang) (Brief, error) {
	ws, item, err := s.load(id)
	if err != nil {
		return Brief{}, err
	}
	if !ws.Open() {
		return Brief{}, jobstore.ErrStageClosed
	}
	cur := ws.StepName()
	if want := strings.TrimSpace(step); want != "" && want != cur {
		return Brief{}, fmt.Errorf("%w: the flow is at %s, not %s", ErrNotCurrentStep, cur, want)
	}
	in, err := s.evalInputOf(ws, item)
	if err != nil {
		return Brief{}, err
	}
	g := s.evaluate(in)
	// A person's approval waives a gate this server cannot judge, exactly as `done` does
	// (service.go evalFor).
	if !g.OK && g.NeedsHuman && ws.ApprovedStep == ws.Step {
		g = Gate{Step: g.Step, OK: true, Missing: []string{}}
	}
	b := Brief{Step: cur, Gate: g, Expect: Fingerprint(ws)}
	if ws.StepName() == StepVerify {
		b.Workflow = in.briefWorkflow(item.ProjectKey, s.codeHead(in))
	}
	b.Text = s.briefText(lang, ws, item, in, b)
	return b, nil
}

// codeHead is the HEAD of the flow's code repository ("" when it cannot be read here): the
// commit a verification run started now would check out.
func (s *Service) codeHead(in evalInput) string {
	code := in.atCode()
	if code.repo == "" {
		return ""
	}
	out, err := s.git(code.repo, 1024, "rev-parse", "HEAD")
	if err != nil {
		return ""
	}
	sha := strings.TrimSpace(out)
	if !shaRe.MatchString(sha) {
		return ""
	}
	return sha
}

// briefWorkflow is the verify step's suggested run: the built-in verify template with the
// variables the gate judges a run by. A project that lists only its own templates gets none —
// their variables are the project's own declaration, which this package does not read.
func (in evalInput) briefWorkflow(projectKey, commit string) *BriefWorkflow {
	if in.ws.StepName() != StepVerify || !slices.Contains(in.verifyTemplates, builtinVerifyTemplate) {
		return nil
	}
	vars := map[string]string{}
	if projectKey != "" {
		vars["project"] = projectKey
	}
	if commit != "" {
		vars["commit"] = commit
	}
	if in.verifyCmd != "" {
		vars["cmd"] = in.verifyCmd
	}
	if in.codeRel != "" {
		vars["repo"] = in.codeRel
	}
	return &BriefWorkflow{Template: builtinVerifyTemplate, Vars: vars}
}

// lastBackReason is the reason the flow was last sent back to its current step ("" when it
// never was): the newest `stage back:` line of its journal that ended on this step.
func (s *Service) lastBackReason(ws jobstore.WorkStage) string {
	lines, err := s.store.StageHistoryLines(ws.WorkItemID, ws.Run)
	if err != nil {
		return ""
	}
	cur := ws.StepName()
	for i := len(lines) - 1; i >= 0; i-- {
		if e := ParseHistoryLine(lines[i]); e.Kind == HistBack && e.To == cur && e.Reason != "" {
			return e.Reason
		}
	}
	return ""
}

// briefText renders the task book. Every sentence comes from the `stage.brief` catalog, so the
// Chinese and the English wording are the same document in two languages.
func (s *Service) briefText(lang i18n.Lang, ws jobstore.WorkStage, item jobstore.WorkItem, in evalInput, b Brief) string {
	t := func(key string, args ...any) string { return i18n.T(lang, "stage.brief."+key, args...) }
	var sb strings.Builder
	line := func(text string) {
		if text = strings.TrimRight(text, "\n"); text != "" {
			sb.WriteString(text)
			sb.WriteString("\n")
		}
	}
	line(t("head", "work", item.ID, "title", item.Title))
	issues := make([]string, 0, 2)
	for _, l := range in.linksOf(jobstore.WorkLinkIssue, "") {
		issues = append(issues, l.Ref)
	}
	issueArg := t("no_issue")
	if len(issues) > 0 {
		issueArg = s.issueTitle(issues[0], item.ProjectKey)
		line(t("issue", "issue", issueArg))
	}
	if item.ProjectKey != "" {
		line(t("project", "project", item.ProjectKey))
	}
	if in.codeRel != "" {
		line(t("repo", "repo", in.codeRel))
	}
	line(t("step", "no", ws.Step+1, "total", len(ws.Steps), "step", ws.StepName(), "template", ws.Template))
	if ws.Status == jobstore.StageBlocked {
		line(t("blocked", "reason", ws.BlockedReason))
	}

	line(t("task_head"))
	line(t("task."+ws.StepName(), "work", item.ID, "issue", issueArg))
	if ws.StepName() == StepVerify {
		if in.selfVerify {
			line(t("task.verify_self", "work", item.ID))
		}
		if in.verifyCmd == "" && onlyBuiltinVerify(in.verifyTemplates) {
			line(t("task.verify_nocmd"))
		}
	}

	line(t("gate_head"))
	switch {
	case b.Gate.OK:
		line(t("gate_pass"))
	case b.Gate.NeedsHuman:
		line(t("gate_human"))
	}
	for _, m := range b.Gate.Missing {
		line("- " + m)
	}

	if lines := s.briefLinks(lang, in); len(lines) > 0 {
		line(t("links_head"))
		for _, l := range lines {
			line(l)
		}
	}
	if reason := s.lastBackReason(ws); reason != "" {
		line(t("back_head"))
		line(reason)
	}
	if a := s.annotationCount(ws.WorkItemID); a != nil {
		line(t("annotations", "round", a.Round, "total", a.Total, "open", a.Open))
	}
	// The reviewer reads the round's unresolved annotations here: the same summary `back` sends,
	// in the form docreview renders it (review.go builds both from one call).
	if ws.StepName() == StepReview {
		if summary, round := s.reviewFeedbackIn(lang, ws, item); summary != "" {
			line(t("annotations_head", "round", round))
			line(summary)
		}
	}
	if b.Workflow != nil {
		line(t("workflow_head"))
		for _, name := range briefVarOrder {
			if v, ok := b.Workflow.Vars[name]; ok {
				line(t("workflow_item", "name", name, "value", v))
			}
		}
	}

	line(t("finish_head"))
	if ws.StepName() == StepReview {
		line(t("finish_review"))
	} else {
		line(t("finish_done", "work", item.ID))
	}
	return sb.String()
}

// briefVarOrder is the order the verify variables are printed in (a map would print them in
// whatever order it likes, and the text is compared in tests and read by people).
var briefVarOrder = []string{"project", "commit", "repo", "cmd"}

// briefLinks lists the documents and plans linked to the work item as one line each, sorted so
// the text does not change between two reads of the same flow.
func (s *Service) briefLinks(lang i18n.Lang, in evalInput) []string {
	t := func(key string, args ...any) string { return i18n.T(lang, "stage.brief."+key, args...) }
	var out []string
	for _, l := range in.linksOf(jobstore.WorkLinkDoc, "") {
		out = append(out, t("doc_link", "role", l.Role, "path", l.Ref))
	}
	sort.Strings(out)
	plans := make([]string, 0, 2)
	for _, l := range in.runLinksOf(jobstore.WorkLinkPlan, "") {
		line := t("plan_link_bare", "plan", l.Ref)
		if p, ok, err := s.store.GetPlan(l.Ref); err == nil && ok && strings.TrimSpace(p.Title) != "" {
			line = t("plan_link", "plan", l.Ref, "title", strings.TrimSpace(p.Title))
		}
		plans = append(plans, line)
	}
	sort.Strings(plans)
	return append(out, plans...)
}
