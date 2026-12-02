package today

import (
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
			if rec == nil || rec.Status != job.StatusDone || rec.AutoResumedBy != "" {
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
		Summary: oneLine(summary, summaryRunes*2),
		Refs:    Refs{JobID: rec.ID, PlanID: p.PlanID, TodoID: t.TodoID},
		Actions: []Action{
			{ID: "todo_done", Label: b.tr("action.todo_done"), Style: "ok"},
			{ID: "todo_skip", Label: b.tr("action.todo_skip")},
			{ID: "open", Label: b.tr("action.open_plan"), Style: "link"},
		},
	}
	b.cards = append(b.cards, c)
}
