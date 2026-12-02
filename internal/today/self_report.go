package today

import (
	"encoding/json"
	"slices"

	"github.com/inhere/gofer/internal/job"
	"github.com/inhere/gofer/internal/jobstore"
)

// ---------------------------------------------------------------- self-reported human / rework

// selfReports lists the todos of open plans that a job's own report keeps open: the todo's
// latest job ended done, nothing continues it, and its agent reported human or rework
// through gofer_submit_result. Everything is read from the store (the job row); the card
// goes away when the todo moves (done / skipped / ready) or a later run replaces the job.
func (b *builder) selfReports() error {
	plans, err := b.store().ListPlans(jobstore.PlanFilter{Status: jobstore.PlanOpen, Limit: jobstore.PlanListMaxLimit})
	if err != nil {
		return err
	}
	for _, p := range plans {
		todos, err := b.planTodos(p.PlanID)
		if err != nil {
			return err
		}
		for _, t := range todos {
			if t.Status != jobstore.TodoDoing || t.JobID == "" {
				continue
			}
			rec, err := b.job(t.JobID)
			if err != nil {
				return err
			}
			if rec == nil || rec.AutoResumedBy != "" {
				continue
			}
			if b.stalledUnconfirmed(*rec) {
				b.addStalledUnconfirmedCard(p, t, *rec)
				continue
			}
			if rec.Status != job.StatusDone {
				continue
			}
			if rec.ResultDecision != job.ResultHuman && rec.ResultDecision != job.ResultRework {
				continue
			}
			b.addSelfReportCard(p, t, *rec)
		}
	}
	return nil
}

func (b *builder) addSelfReportCard(p jobstore.Plan, t jobstore.PlanTodo, rec jobstore.JobRecord) {
	waited := rec.EndedAt
	if waited == 0 {
		waited = rec.UpdatedAt
	}
	summary := b.tr("card.self_report."+rec.ResultDecision, "job", rec.ID, "reason", rec.ResultReason)
	var rep job.SelfResultInput
	if job.DecodeSelfResultReport(rec.ResultReportJSON, &rep) && rep.ActionRequired != "" {
		summary += " " + b.tr("card.self_report.action", "action", rep.ActionRequired)
	}
	c := Card{
		Key: KindTodoSelfReport + ":" + t.TodoID, Kind: KindTodoSelfReport, Tag: b.tr("tag.self_report"),
		Title:      oneLine(firstNonEmpty(p.Title, p.PlanID)+" · "+firstNonEmpty(t.Title, t.TodoID), titleRunes),
		ProjectKey: firstNonEmpty(t.ProjectKey, p.ProjectKey, rec.ProjectKey), Agent: rec.Agent,
		WaitingSince: waited, ActivityAt: rec.UpdatedAt, Subtype: rec.ResultDecision,
		Summary:     oneLine(summary, summaryRunes*2),
		Refs:        Refs{JobID: rec.ID, PlanID: p.PlanID, TodoID: t.TodoID},
		Fingerprint: jobstore.TodoFingerprint(t),
		Actions: []Action{
			{ID: "todo_done", Label: b.tr("action.todo_done"), Style: "ok"},
			{ID: "todo_skip", Label: b.tr("action.todo_skip")},
			{ID: "open", Label: b.tr("action.open_plan"), Style: "link"},
		},
	}
	b.cards = append(b.cards, c)
}

// stalledUnconfirmed reports whether rec is a stalled-confirm round (job/stalled_confirm.go)
// that ended without a conclusion: it did not end done, or ended done reporting nothing.
func (b *builder) stalledUnconfirmed(rec jobstore.JobRecord) bool {
	var tags []string
	if rec.TagsJSON == "" || json.Unmarshal([]byte(rec.TagsJSON), &tags) != nil || !slices.Contains(tags, job.StalledConfirmJobTag) {
		return false
	}
	switch rec.Status {
	case job.StatusFailed, job.StatusTimeout, job.StatusCancelled, job.StatusRejected:
		return true
	case job.StatusDone:
		return rec.ResultDecision == ""
	}
	return false
}

// addStalledUnconfirmedCard is the card of a todo whose stalled job had committed and whose
// confirmation round gave no answer: the todo stays open until a person decides.
func (b *builder) addStalledUnconfirmedCard(p jobstore.Plan, t jobstore.PlanTodo, rec jobstore.JobRecord) {
	waited := rec.EndedAt
	if waited == 0 {
		waited = rec.UpdatedAt
	}
	src, commits := rec.ID, 0
	if rec.ResumedFrom != "" {
		src = rec.ResumedFrom
		if orig, err := b.job(rec.ResumedFrom); err == nil && orig != nil {
			var cs []json.RawMessage
			if json.Unmarshal([]byte(orig.CommitsJSON), &cs) == nil {
				commits = len(cs)
			}
		}
	}
	c := Card{
		Key: KindTodoSelfReport + ":" + t.TodoID, Kind: KindTodoSelfReport, Tag: b.tr("tag.self_report"),
		Title:      oneLine(firstNonEmpty(p.Title, p.PlanID)+" · "+firstNonEmpty(t.Title, t.TodoID), titleRunes),
		ProjectKey: firstNonEmpty(t.ProjectKey, p.ProjectKey, rec.ProjectKey), Agent: rec.Agent,
		WaitingSince: waited, ActivityAt: rec.UpdatedAt, Subtype: SubtypeStalledUnconfirmed,
		Summary:     oneLine(b.tr("card.self_report.stalled_unconfirmed", "job", src, "commits", commits), summaryRunes*2),
		Refs:        Refs{JobID: src, PlanID: p.PlanID, TodoID: t.TodoID},
		Fingerprint: jobstore.TodoFingerprint(t),
		Actions: []Action{
			{ID: "todo_done", Label: b.tr("action.todo_done"), Style: "ok"},
			{ID: "todo_skip", Label: b.tr("action.todo_skip")},
			{ID: "open", Label: b.tr("action.open_plan"), Style: "link"},
		},
	}
	b.cards = append(b.cards, c)
}
