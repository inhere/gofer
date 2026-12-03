package client

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/inhere/gofer/internal/stage"
)

// The flow surface of `gofer stage` (plan 2026-11-26-flow-progression-plan.md, F2). The
// shapes are internal/stage's own: the views and results are what the server answers, so
// the CLI and the handler cannot drift apart.

// stagePath is /v1/work-items/{id}/stage[/rest].
func stagePath(id string, rest ...string) string {
	p := "/v1/work-items/" + url.PathEscape(id) + "/stage"
	for _, r := range rest {
		p += "/" + r
	}
	return p
}

// StageStartOn starts a flow on a work item, linking issue to it when given. template is a
// built-in name (feature | small) or "" for the server default; sessionID, when set,
// becomes a current session of the item; repo is the nested git repository (a
// sub-directory of the project root) the flow's code lives in, "" = decided from the docs.
func (c *Client) StageStartOn(workItemID, issue, template, sessionID, repo string) (stage.View, error) {
	fields := map[string]any{"issue": issue}
	for k, v := range map[string]string{"template": template, "session_id": sessionID, "repo": repo} {
		if v != "" {
			fields[k] = v
		}
	}
	body, err := jsonBody(fields)
	if err != nil {
		return stage.View{}, err
	}
	var out stage.View
	err = c.doJSON(http.MethodPost, stagePath(workItemID), body, &out)
	return out, err
}

// StageStartByIssue starts a flow by issue: the open work item already linked to it, else
// a new item linked to it. projectKey / title are used only when the item is created.
func (c *Client) StageStartByIssue(issue, template, projectKey, title, sessionID, repo string) (stage.View, error) {
	fields := map[string]any{"issue": issue}
	for k, v := range map[string]string{"template": template, "project": projectKey, "title": title, "session_id": sessionID, "repo": repo} {
		if v != "" {
			fields[k] = v
		}
	}
	body, err := jsonBody(fields)
	if err != nil {
		return stage.View{}, err
	}
	var out stage.View
	err = c.doJSON(http.MethodPost, "/v1/work-items/stage", body, &out)
	return out, err
}

// GetStage reads a work item's flow with the current step's gate evaluated.
func (c *Client) GetStage(workItemID string) (stage.View, error) {
	return c.GetStageRun(workItemID, 0)
}

// GetStageRun is GetStage for run `run` of the flow (<= 0 = the current one); an earlier run
// is a read-only view without a gate.
func (c *Client) GetStageRun(workItemID string, run int) (stage.View, error) {
	p := stagePath(workItemID)
	if run > 0 {
		p += "?run=" + strconv.Itoa(run)
	}
	var out stage.View
	err := c.doJSON(http.MethodGet, p, nil, &out)
	return out, err
}

// StageBrief reads the task book of the flow's current step (step "" = the current one; the
// server answers 409 for any other step). The text is in the server's language for the
// request.
func (c *Client) StageBrief(workItemID, step string) (stage.Brief, error) {
	p := stagePath(workItemID, "brief")
	if s := strings.TrimSpace(step); s != "" {
		q := url.Values{}
		q.Set("step", s)
		p += "?" + q.Encode()
	}
	var out stage.Brief
	err := c.doJSON(http.MethodGet, p, nil, &out)
	return out, err
}

// StageDispatch hands the flow's current step to an agent (POST .../stage/dispatch). req is the
// request body (step, expect, text, to, job, session_id, again; see docs/reference/http-api.md)
// and the answer is its body (step, to, job_id, session_id, delivery, mail_id). A step the flow
// has left or a stale fingerprint is 409, an unfinished earlier dispatch too (the error names
// its job).
func (c *Client) StageDispatch(workItemID string, req map[string]any) (map[string]any, error) {
	body, err := jsonBody(req)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	err = c.doJSON(http.MethodPost, stagePath(workItemID, "dispatch"), body, &out)
	return out, err
}

// StageDone asks the server to evaluate the current step's gate and move on when it passes.
func (c *Client) StageDone(workItemID string) (stage.Result, error) {
	var out stage.Result
	err := c.doJSON(http.MethodPost, stagePath(workItemID, "done"), nil, &out)
	return out, err
}

// StageDoneVerified finishes a small flow's verify step with the agent's own note on what it ran
// and how that went (the server refuses a feature flow, the switch off, another step or a note
// that says too little).
func (c *Client) StageDoneVerified(workItemID, verified string) (stage.Result, error) {
	body, err := jsonBody(map[string]any{"verified": strings.TrimSpace(verified)})
	if err != nil {
		return stage.Result{}, err
	}
	var out stage.Result
	err = c.doJSON(http.MethodPost, stagePath(workItemID, "done"), body, &out)
	return out, err
}

// StageBack sends the flow one step back; a reason is required.
func (c *Client) StageBack(workItemID, reason string) (stage.View, error) {
	return c.stageWithReason(workItemID, "back", reason)
}

// StageBlocked marks the flow blocked on its current step; a reason is required.
func (c *Client) StageBlocked(workItemID, reason string) (stage.View, error) {
	return c.stageWithReason(workItemID, "blocked", reason)
}

// StageApprove records a person's approval of the current step (the server refuses a job
// credential and a request that names a live session).
func (c *Client) StageApprove(workItemID string) (stage.Result, error) {
	var out stage.Result
	err := c.doJSON(http.MethodPost, stagePath(workItemID, "approve"), nil, &out)
	return out, err
}

// StageSendFeedback sends the newest review round's unresolved annotations to whoever carries
// the flow on (the current session, else the review job) in the summary `back` sends, without
// moving the flow. A round with no unresolved annotation answers 409.
func (c *Client) StageSendFeedback(workItemID string) (stage.FeedbackResult, error) {
	var out stage.FeedbackResult
	err := c.doJSON(http.MethodPost, "/v1/work-items/"+url.PathEscape(workItemID)+"/review-feedback", nil, &out)
	return out, err
}

// StageDrop abandons the flow (the work item is untouched); the reason is optional.
func (c *Client) StageDrop(workItemID, reason string) (stage.View, error) {
	return c.stageWithReason(workItemID, "drop", reason)
}

// StageFinish ends the flow where it stands on a person's word (the server evaluates no gate and
// refuses anyone but a person); the reason is optional.
func (c *Client) StageFinish(workItemID, reason string) (stage.View, error) {
	return c.stageWithReason(workItemID, "finish", reason)
}

func (c *Client) stageWithReason(workItemID, action, reason string) (stage.View, error) {
	body, err := jsonBody(map[string]any{"reason": strings.TrimSpace(reason)})
	if err != nil {
		return stage.View{}, err
	}
	var out stage.View
	err = c.doJSON(http.MethodPost, stagePath(workItemID, action), body, &out)
	return out, err
}

// ListOpenStages lists the flows in progress (project "" = every project the caller sees).
func (c *Client) ListOpenStages(projectKey string) ([]stage.View, error) {
	return c.ListStages(projectKey, "")
}

// ListStages lists flows by status (open | done | dropped | all, "" = open); a finished status
// includes the earlier runs of flows that were started again, each row with its run.
func (c *Client) ListStages(projectKey, status string) ([]stage.View, error) {
	path := "/v1/work-items/stages"
	q := url.Values{}
	if k := strings.TrimSpace(projectKey); k != "" {
		q.Set("project", k)
	}
	if st := strings.TrimSpace(status); st != "" {
		q.Set("status", st)
	}
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	var out struct {
		Stages []stage.View `json:"stages"`
	}
	err := c.doJSON(http.MethodGet, path, nil, &out)
	return out.Stages, err
}

// StageSetLevel sets the autonomy level (record | remind) of a flow; the server accepts a
// person's credential only.
func (c *Client) StageSetLevel(workItemID, level string) (stage.View, error) {
	body, err := jsonBody(map[string]any{"level": strings.TrimSpace(level)})
	if err != nil {
		return stage.View{}, err
	}
	var out stage.View
	err = c.doJSON(http.MethodPost, stagePath(workItemID, "level"), body, &out)
	return out, err
}

// StageReport reads the consistency report of one flow (workItemID != "") or of a project
// (workItemID "" and projectKey != ""; both empty = every flow the caller sees).
func (c *Client) StageReport(workItemID, projectKey string) (stage.Report, error) {
	var out stage.Report
	if id := strings.TrimSpace(workItemID); id != "" {
		err := c.doJSON(http.MethodGet, stagePath(id, "report"), nil, &out)
		return out, err
	}
	path := "/v1/work-items/stages/report"
	if k := strings.TrimSpace(projectKey); k != "" {
		q := url.Values{}
		q.Set("project", k)
		path += "?" + q.Encode()
	}
	err := c.doJSON(http.MethodGet, path, nil, &out)
	return out, err
}
