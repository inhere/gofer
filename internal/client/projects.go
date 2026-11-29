package client

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/url"
)

// Config-into-db (P2, T7): `gofer project add` writes through this API in store mode.
// The registry lives in the database there, so a write to the config file would be
// shadowed by (or silently disagree with) what the server serves. The body mirrors
// projectWriteReq on the server side: every field is a POINTER, because the PUT
// MERGES over the stored project and an omitted field must keep its value.

// ProjectWrite is the PUT /v1/projects/{key} body.
type ProjectWrite struct {
	HostPath       *string   `json:"host_path,omitempty"`
	ContainerPath  *string   `json:"container_path,omitempty"`
	DefaultAgent   *string   `json:"default_agent,omitempty"`
	AllowedAgents  *[]string `json:"allowed_agents,omitempty"`
	AllowedRunners *[]string `json:"allowed_runners,omitempty"`
	AllowExec      *bool     `json:"allow_exec,omitempty"`
}

// ProjectWriteResult is the answer of a project write: the project as the server now
// stores it.
type ProjectWriteResult struct {
	Key          string `json:"key"`
	HostPath     string `json:"host_path"`
	DefaultAgent string `json:"default_agent,omitempty"`
}

// SaveProject creates or updates one project (PUT /v1/projects/{key}). An unknown key
// is created, which is what lets the CLI keep `project add` a single call.
func (c *Client) SaveProject(key string, body ProjectWrite) (ProjectWriteResult, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return ProjectWriteResult{}, err
	}
	var out ProjectWriteResult
	err = c.doJSON(http.MethodPut, "/v1/projects/"+url.PathEscape(key), bytes.NewReader(raw), &out)
	return out, err
}
