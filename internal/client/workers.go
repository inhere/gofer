package client

import (
	"net/http"
	"net/url"
)

// WorkerMeta is one worker returned by GET /v1/meta. It is deliberately a
// client-side wire type so commands can inspect the server without importing
// the HTTP API package.
type WorkerMeta struct {
	ID        string            `json:"id"`
	Labels    []string          `json:"labels,omitempty"`
	Projects  []string          `json:"projects,omitempty"`
	Agents    []string          `json:"agents,omitempty"`
	AgentCaps []RunnerAgentMeta `json:"agent_caps,omitempty"`
	// Rejected are the projects the worker's policy push could not apply; they stay in
	// Projects (its advertised caps) but every job sent for one fails on arrival.
	Rejected  []WorkerPolicyRejection `json:"rejected,omitempty"`
	Connected bool                    `json:"connected"`
}

// WorkerPolicyRejection is one project a worker reported as rejected by its policy
// projection, with the worker's own reason (e.g. path_outside_roots: the project's
// host_path maps to none of that machine's roots).
type WorkerPolicyRejection struct {
	Key    string `json:"key"`
	Reason string `json:"reason"`
}

type WorkerDetail struct {
	WorkerID  string              `json:"worker_id"`
	Connected bool                `json:"connected"`
	Worker    *RunnerWorkerDetail `json:"worker,omitempty"`
	// Upgrade is the latest remote-upgrade attempt (any state), nil when none.
	Upgrade        *WorkerUpgradeRecord  `json:"upgrade,omitempty"`
	UpgradeHistory []WorkerUpgradeRecord `json:"upgrade_history,omitempty"`
	// LastReplaced is the latest takeover of this worker_id by a process with a
	// different instance_id; nil when none was recorded.
	LastReplaced *WorkerReplaced `json:"last_replaced,omitempty"`
}

// WorkerReplaced is one worker.replaced observation.
type WorkerReplaced struct {
	At          int64  `json:"at"`
	OldInstance string `json:"old_instance,omitempty"`
	NewInstance string `json:"new_instance,omitempty"`
	OldRemote   string `json:"old_remote,omitempty"`
	NewRemote   string `json:"new_remote,omitempty"`
	Suppressed  int    `json:"suppressed,omitempty"`
}

type RunnerWorkerDetail struct {
	LastHeartbeat int64    `json:"last_heartbeat"`
	InFlight      int      `json:"in_flight"`
	Labels        []string `json:"labels,omitempty"`
	Projects      []string `json:"projects,omitempty"`
	Agents        []string `json:"agents,omitempty"`
	// Tools are the worker's declared external tools (nil = none declared).
	Tools           []RunnerTool `json:"tools,omitempty"`
	ProtocolVersion int          `json:"protocol_version,omitempty"`
	GoferVersion    string       `json:"gofer_version,omitempty"`
	OS              string       `json:"os,omitempty"`
	Arch            string       `json:"arch,omitempty"`
	Draining        bool         `json:"draining,omitempty"`
	MessengerStatus string       `json:"messenger_status,omitempty"`
	// MessengerDetail / Dirs come from the worker heartbeat (protocol v16); nil = the
	// worker never reported them.
	MessengerDetail *struct {
		Status string `json:"status"`
	} `json:"messenger_detail,omitempty"`
	Dirs *struct {
		Workspace *struct {
			Path   string `json:"path"`
			Exists bool   `json:"exists"`
		} `json:"workspace,omitempty"`
		// Projects is where each served project resolves on THIS node (the worker
		// reports it per heartbeat). The node-local `default` therefore carries the
		// worker's own workspace path here, not the server's host_path.
		Projects []struct {
			Key    string `json:"key"`
			Path   string `json:"path"`
			Exists bool   `json:"exists"`
		} `json:"projects,omitempty"`
	} `json:"dirs,omitempty"`
	PolicyPending  bool                    `json:"policy_pending,omitempty"`
	PolicyRev      int64                   `json:"policy_rev,omitempty"`
	AppliedRev     int64                   `json:"applied_rev,omitempty"`
	PolicyRejected []WorkerPolicyRejection `json:"policy_rejected,omitempty"`
	PolicyDegraded []struct {
		Key  string `json:"key"`
		Gate string `json:"gate"`
	} `json:"policy_degraded,omitempty"`
}

func (c *Client) GetWorker(id string) (WorkerDetail, error) {
	var out WorkerDetail
	err := c.doJSON(http.MethodGet, "/v1/workers/"+url.PathEscape(id), nil, &out)
	return out, err
}

func (c *Client) GetWorkerProjects(id string) (WorkerDetail, error) {
	var out WorkerDetail
	err := c.doJSON(http.MethodGet, "/v1/workers/"+url.PathEscape(id)+"/projects", nil, &out)
	return out, err
}

// ListWorkers fetches the server's worker registry from GET /v1/meta. This
// includes configured workers even when they are currently disconnected.
func (c *Client) ListWorkers() ([]WorkerMeta, error) {
	var resp struct {
		Workers []WorkerMeta `json:"workers"`
	}
	if err := c.doJSON(http.MethodGet, "/v1/meta", nil, &resp); err != nil {
		return nil, err
	}
	return resp.Workers, nil
}
