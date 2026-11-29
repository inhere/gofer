package client

import (
	"net/http"
	"net/url"
)

// Config-into-db (P2, T7b): in a store deployment the entries live in the database and
// the SERVER merges them at load, so a command that reads its own config file answers
// from an incomplete table. These calls are the read/write side of that: GET /v1/config
// for the merged view, and the project API for the registry writes.
//
// Only the fields a store-mode CLI actually reads are typed here. The payload is much
// larger (the console's whole edit surface) and deliberately so — an unknown field is
// simply not decoded.

// ConfigView is the part of GET /v1/config a command reads in store mode.
type ConfigView struct {
	Server   ConfigViewServer    `json:"server"`
	Projects []ConfigViewProject `json:"projects"`
	Agents   []ConfigViewAgent   `json:"agents"`
	Memory   ConfigViewMemory    `json:"memory"`
	// Storage carries the deployment defaults the RESOLVED project subdirs are derived
	// from, so a caller that needs the raw values has them.
	Storage ConfigViewStorage `json:"storage"`
}

// ConfigViewServer is the server block: language plus the update source.
type ConfigViewServer struct {
	Addr     string                 `json:"addr"`
	Language string                 `json:"language"`
	Update   ConfigViewUpdateConfig `json:"update"`
}

// ConfigViewUpdateConfig is server.update — the release source `worker add` provisions
// a remote worker from.
type ConfigViewUpdateConfig struct {
	Enabled     bool   `json:"enabled"`
	Interval    string `json:"interval,omitempty"`
	Repo        string `json:"repo,omitempty"`
	LatestURL   string `json:"latest_url,omitempty"`
	URLTemplate string `json:"url_template,omitempty"`
}

// ConfigViewProject is one project entry of the merged registry.
type ConfigViewProject struct {
	Key               string   `json:"key"`
	HostPath          string   `json:"host_path"`
	ContainerPath     string   `json:"container_path,omitempty"`
	DefaultAgent      string   `json:"default_agent,omitempty"`
	AllowedAgents     []string `json:"allowed_agents,omitempty"`
	AllowedRunners    []string `json:"allowed_runners,omitempty"`
	AllowExec         bool     `json:"allow_exec"`
	AllowInteractive  bool     `json:"allow_interactive"`
	MaxConcurrentJobs int      `json:"max_concurrent_jobs,omitempty"`
	// Language is the project's OWN language ("" = inherits server.language).
	Language string `json:"language"`
	// ExchangeSubdir / ResultSubdir are already RESOLVED by the server.
	ExchangeSubdir string          `json:"exchange_subdir"`
	ResultSubdir   string          `json:"result_subdir"`
	CaptureDiff    *bool           `json:"capture_diff,omitempty"`
	NotifyEnabled  *bool           `json:"notify_enabled,omitempty"`
	Stage          ConfigViewStage `json:"stage"`
	Injected       bool            `json:"injected,omitempty"`
}

// ConfigViewStage is a project's resolved stage flow setting.
type ConfigViewStage struct {
	Enabled         bool     `json:"enabled"`
	VerifyTemplates []string `json:"verify_templates"`
}

// ConfigViewAgent is one agent entry of the merged registry, as `agent show` renders it.
type ConfigViewAgent struct {
	Key         string   `json:"key"`
	Type        string   `json:"type"`
	Interactive bool     `json:"interactive"`
	Command     string   `json:"command,omitempty"`
	Args        []string `json:"args"`
	GlobalArgs  []string `json:"global_args"`
	EnvKeys     []string `json:"env_keys"`
	// Env holds VALUES and is therefore never published by the API; a store-mode
	// `agent show` reports the keys and says the values are not readable over it.
	AllowRawCmd bool             `json:"allow_raw_cmd"`
	Detect      ConfigViewDetect `json:"detect"`
	Injected    bool             `json:"injected,omitempty"`
}

// ConfigViewDetect is an agent's detect command.
type ConfigViewDetect struct {
	Command string   `json:"command,omitempty"`
	Args    []string `json:"args"`
}

// ConfigViewMemory is the memory block.
type ConfigViewMemory struct {
	Synthesis ConfigViewSynthesis `json:"synthesis"`
}

// ConfigViewSynthesis controls the synthesis runner and the prime citation.
type ConfigViewSynthesis struct {
	Enabled       bool `json:"enabled"`
	PrimeCitation bool `json:"prime_citation"`
}

// ConfigViewStorage is the storage block.
type ConfigViewStorage struct {
	DefaultExchangeSubdir string `json:"default_exchange_subdir"`
	DefaultResultSubdir   string `json:"default_result_subdir"`
}

// Project returns the entry for key.
func (v ConfigView) Project(key string) (ConfigViewProject, bool) {
	for _, p := range v.Projects {
		if p.Key == key {
			return p, true
		}
	}
	return ConfigViewProject{}, false
}

// Agent returns the entry for key.
func (v ConfigView) Agent(key string) (ConfigViewAgent, bool) {
	for _, a := range v.Agents {
		if a.Key == key {
			return a, true
		}
	}
	return ConfigViewAgent{}, false
}

// Config fetches the server's merged configuration (GET /v1/config).
func (c *Client) Config() (ConfigView, error) {
	var out ConfigView
	err := c.doJSON(http.MethodGet, "/v1/config", nil, &out)
	return out, err
}

// DeleteProject removes one project from the server's registry (DELETE
// /v1/projects/{key}). The built-in `default` project is refused by the server with 409.
func (c *Client) DeleteProject(key string) error {
	return c.doJSON(http.MethodDelete, "/v1/projects/"+url.PathEscape(key), nil, nil)
}
