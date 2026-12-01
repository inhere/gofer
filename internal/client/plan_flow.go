package client

// PlanFlowOpts says which flow a plan being created belongs to: the issue or work item whose
// flow the server links the plan to, and whether to silence the "no flow yet" hint.
type PlanFlowOpts struct {
	Issue       string
	WorkItemID  string
	NoStageHint bool
}

// PlanFlowLink is the server's answer to PlanFlowOpts on a plan create: the work item the
// plan was linked to and the one-line hints to show.
type PlanFlowLink struct {
	WorkItemID string   `json:"work_item_id,omitempty"`
	Linked     bool     `json:"linked"`
	Step       string   `json:"step,omitempty"`
	Hints      []string `json:"hints,omitempty"`
}

// WithPlanFlow returns a copy of the client whose plan creates carry o.
func (c *Client) WithPlanFlow(o PlanFlowOpts) *Client {
	cp := *c
	cp.planFlow = o
	return &cp
}

func (o PlanFlowOpts) addTo(payload map[string]any) {
	if o.Issue != "" {
		payload["issue"] = o.Issue
	}
	if o.WorkItemID != "" {
		payload["work_item_id"] = o.WorkItemID
	}
	if o.NoStageHint {
		payload["no_stage_hint"] = true
	}
}
