// Package client is a thin HTTP client for the gofer control plane.
// It mirrors the /v1/jobs API (plan §7) and reuses the job package's
// JobRequest/JobResult structs as the wire types so the CLI (P6) and the MCP
// server (P8) share one transport.
package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/job"
	"github.com/inhere/gofer/internal/job/workflow"
	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/runner"
	"github.com/inhere/gofer/internal/stage/note"
	"github.com/inhere/gofer/internal/template"
	"github.com/inhere/gofer/internal/tunnel"
)

// TunnelError reports an HTTP tunnel refusal.
type TunnelError struct {
	Status int
	Msg    string
}

func (e *TunnelError) Error() string { return fmt.Sprintf("tunnel: HTTP %d: %s", e.Status, e.Msg) }

// TunnelStatus exposes the connect endpoint's HTTP status, which the SOCKS listener
// maps onto its reply codes (tunnel.ProxyFailure).
func (e *TunnelError) TunnelStatus() int { return e.Status }

type TunnelInfo struct {
	ID           string    `json:"id"`
	CallerID     string    `json:"caller_id"`
	WorkerID     string    `json:"worker_id"`
	Target       string    `json:"target"`
	ClientRemote string    `json:"client_remote"`
	StartedAt    time.Time `json:"started_at"`
	BytesUp      int64     `json:"bytes_up"`
	BytesDown    int64     `json:"bytes_down"`
}
type TunnelConn struct {
	Conn     *websocket.Conn
	TunnelID string
}

// DialTunnel opens a worker TCP tunnel websocket.
func (c *Client) DialTunnel(ctx context.Context, workerID, target string, networks ...string) (TunnelConn, error) {
	u, err := url.Parse(c.baseURL)
	if err != nil {
		return TunnelConn{}, err
	}
	if u.Scheme == "http" {
		u.Scheme = "ws"
	} else if u.Scheme == "https" {
		u.Scheme = "wss"
	}
	u.Path = tunnel.ConnectPath
	q := u.Query()
	q.Set("worker", workerID)
	q.Set("target", target)
	if len(networks) > 0 && networks[0] != "" {
		q.Set("network", networks[0])
	}
	u.RawQuery = q.Encode()
	h := http.Header{}
	c.applyAuth(h)
	start := time.Now()
	ws, resp, err := websocket.Dial(ctx, u.String(), &websocket.DialOptions{HTTPHeader: h, CompressionMode: websocket.CompressionDisabled})
	if err != nil {
		if resp != nil {
			c.logRequest(http.MethodGet, tunnel.ConnectPath, resp.StatusCode, start, err)
			b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
			resp.Body.Close()
			return TunnelConn{}, &TunnelError{Status: resp.StatusCode, Msg: strings.TrimSpace(string(b))}
		}
		c.logRequest(http.MethodGet, tunnel.ConnectPath, 0, start, err)
		return TunnelConn{}, err
	}
	c.logRequest(http.MethodGet, tunnel.ConnectPath, http.StatusSwitchingProtocols, start, nil)
	ws.SetReadLimit(tunnel.ReadLimit)
	return TunnelConn{Conn: ws, TunnelID: resp.Header.Get(tunnel.HeaderTunnelID)}, nil
}

// ListTunnels lists active tunnels.
func (c *Client) ListTunnels() ([]TunnelInfo, error) {
	var out struct {
		Tunnels []TunnelInfo `json:"tunnels"`
	}
	err := c.doJSON(http.MethodGet, "/v1/tunnels", nil, &out)
	return out.Tunnels, err
}

// Client talks to a running gofer server. It is safe for sequential use;
// the zero value is not usable — construct it with New.
type Client struct {
	baseURL string
	token   string
	// sessionID is the terminal agent session every request of this client names
	// (design §4「会话 id 的携带」), resolved from the environment by NewWithTimeout
	// (SessionIDFromEnv) and attached to every request by applyAuth. "" means the
	// environment named no session — a client is useful without one.
	sessionID     string
	sessionSource string
	http          *http.Client
	// planFlow rides every plan create of this client (see WithPlanFlow).
	planFlow PlanFlowOpts
}

// BaseURL exposes the normalized endpoint for narrow extension APIs such as
// repository tracker sync; request authentication remains owned by Client.
func (c *Client) BaseURL() string {
	if c == nil {
		return ""
	}
	return c.baseURL
}
func (c *Client) Token() string {
	if c == nil {
		return ""
	}
	return c.token
}

// New builds a Client for baseURL with an optional bearer token. baseURL is
// normalised (scheme added, 0.0.0.0 rewritten to 127.0.0.1) via NormalizeBaseURL
// so callers may pass a bare `host:port`. When token is empty no Authorization
// header is sent (the server must then allow empty-token auth).
func New(baseURL, token string) *Client {
	return NewWithTimeout(baseURL, token, 30*time.Second)
}

// NewWithTimeout is New with a caller-selected HTTP deadline, used by
// best-effort session-prime lookups so an unreachable server cannot delay a hook.
//
// Construction is also where the session header is decided: the process environment
// names at most one terminal agent session (SessionIDFromEnv), and every request of
// the returned client carries it.
func NewWithTimeout(baseURL, token string, timeout time.Duration) *Client {
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	sessionID, sessionSource := SessionIDFromEnv(os.Getenv)
	return &Client{
		baseURL:       NormalizeBaseURL(baseURL),
		token:         token,
		sessionID:     sessionID,
		sessionSource: sessionSource,
		http:          &http.Client{Timeout: timeout},
	}
}

// NormalizeBaseURL makes a user-supplied server address connectable:
//   - a bare `host:port` (or `host`) gets an `http://` scheme;
//   - a `0.0.0.0` host (the default listen address, not a connectable address)
//     is rewritten to `127.0.0.1`;
//   - a trailing slash is trimmed.
func NormalizeBaseURL(addr string) string {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return ""
	}
	if !strings.Contains(addr, "://") {
		addr = "http://" + addr
	}
	if u, err := url.Parse(addr); err == nil {
		if u.Hostname() == "0.0.0.0" {
			port := u.Port()
			u.Host = "127.0.0.1"
			if port != "" {
				u.Host += ":" + port
			}
			addr = u.String()
		}
	}
	return strings.TrimRight(addr, "/")
}

// SubmitResult wraps the create-job response. Async is true when the server
// could not finish a synchronous submit within its wait cap and returned 202 +
// X-Gofer-Async (the job keeps running); the caller should poll. For a plain
// async submit (no sync requested) the server returns 200 and Async is false.
type SubmitResult struct {
	Job   job.JobResult
	Async bool
	// ApproveURL is the console page a held job (status awaiting_approval, gofer-9b1b)
	// is approved on, as the server reported it; empty when the server has no
	// web_base_url (use ApprovalURL to fall back to the address this client talks to).
	ApproveURL string
}

// ApprovalURL is where a person approves the held job id: the server-reported
// approve_url when there is one, else the console page on the server address this
// client talks to.
func (c *Client) ApprovalURL(id, reported string) string {
	if strings.TrimSpace(reported) != "" {
		return reported
	}
	return c.BaseURL() + "/jobs/" + url.PathEscape(id)
}

// SubmitJob POSTs a JobRequest to /v1/jobs and returns the initial JobResult
// (with the assigned id and queued/running status). It ignores the 202/async
// distinction; use SubmitJobSync when that matters.
func (c *Client) SubmitJob(req job.JobRequest) (job.JobResult, error) {
	out, err := c.SubmitJobSync(req)
	return out.Job, err
}

// SubmitJobSync POSTs a JobRequest as JSON and reports whether the server fell
// back to async (202 + X-Gofer-Async) so a sync caller can switch to polling.
func (c *Client) SubmitJobSync(req job.JobRequest) (SubmitResult, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return SubmitResult{}, fmt.Errorf("encode job request: %w", err)
	}
	return c.submit("application/json", bytes.NewReader(body), submitTimeout(req))
}

// submitSyncMargin is the headroom a synchronous submit's HTTP deadline keeps above
// the server's wait cap, so the server's own 202/async fallback (sent at the cap)
// arrives before the client gives up on the headers.
const submitSyncMargin = 30 * time.Second

// submitTimeout returns the HTTP deadline override for a submit, or 0 to keep the
// client default. A sync submit is held open server-side for up to the wait cap
// (default 30s, the same as the client default), so a job that outlived the cap made
// the client fail with "Client.Timeout exceeded while awaiting headers" although the
// job had been created and was running (gofer-5foz).
func submitTimeout(req job.JobRequest) time.Duration {
	if !req.Sync {
		return 0
	}
	return job.SyncWaitDuration(req.WaitTimeoutSec) + submitSyncMargin
}

// SubmitMarkdown POSTs a md+yaml document (frontmatter + prose) to /v1/jobs with
// Content-Type text/markdown so the server parses it into a JobRequest (design
// §6.2). Like SubmitJobSync it surfaces the 202/async fallback.
func (c *Client) SubmitMarkdown(body []byte) (SubmitResult, error) {
	return c.submit("text/markdown", bytes.NewReader(body), 0)
}

// submit performs the create-job POST with an explicit content type and decodes
// the JobResult, flagging the 202 async-fallback case.
func (c *Client) submit(contentType string, body io.Reader, timeout time.Duration) (SubmitResult, error) {
	req, err := http.NewRequest(http.MethodPost, c.baseURL+"/v1/jobs", body)
	if err != nil {
		return SubmitResult{}, fmt.Errorf("build request: %w", err)
	}
	c.applyAuth(req.Header)
	req.Header.Set("Content-Type", contentType)
	hc := c.http
	if timeout > c.http.Timeout {
		clone := *c.http
		clone.Timeout = timeout
		hc = &clone
	}
	start := time.Now()
	resp, err := hc.Do(req)
	if err != nil {
		c.logRequest(http.MethodPost, "/v1/jobs", 0, start, err)
		return SubmitResult{}, fmt.Errorf("request POST /v1/jobs: %w", err)
	}
	c.logRequest(http.MethodPost, "/v1/jobs", resp.StatusCode, start, nil)
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return SubmitResult{}, fmt.Errorf("read response: %w", err)
	}
	if err := errorFor(resp.StatusCode, data); err != nil {
		return SubmitResult{}, err
	}
	var out SubmitResult
	if err := json.Unmarshal(data, &out.Job); err != nil {
		return SubmitResult{}, fmt.Errorf("decode response: %w", err)
	}
	var extra struct {
		ApproveURL string `json:"approve_url"`
	}
	if json.Unmarshal(data, &extra) == nil {
		out.ApproveURL = extra.ApproveURL
	}
	out.Async = resp.StatusCode == http.StatusAccepted || resp.Header.Get("X-Gofer-Async") == "1"
	return out, nil
}

// GetJob fetches the current snapshot of a job by id.
func (c *Client) GetJob(id string) (job.JobResult, error) {
	var res job.JobResult
	err := c.doJSON(http.MethodGet, "/v1/jobs/"+url.PathEscape(id), nil, &res)
	return res, err
}

// SetJobTitle updates or clears a job's human-readable title.
func (c *Client) SetJobTitle(id, title string) (job.JobResult, error) {
	body, err := json.Marshal(map[string]string{"title": title})
	if err != nil {
		return job.JobResult{}, fmt.Errorf("encode job title: %w", err)
	}
	var res job.JobResult
	err = c.doJSON(http.MethodPatch, "/v1/jobs/"+url.PathEscape(id), bytes.NewReader(body), &res)
	return res, err
}

// SubmitJobResult reports the outcome of the job the caller's credential belongs to
// (gofer_submit_result): a job credential may only report its own job, once.
func (c *Client) SubmitJobResult(id string, in job.SelfResultInput) (job.JobResult, error) {
	body, err := json.Marshal(in)
	if err != nil {
		return job.JobResult{}, fmt.Errorf("encode job result: %w", err)
	}
	var res job.JobResult
	err = c.doJSON(http.MethodPost, "/v1/jobs/"+url.PathEscape(id)+"/result", bytes.NewReader(body), &res)
	return res, err
}

// GetJobDiagnosis fetches a job's diagnosis (R10): the derived termination reason, the
// continuation chain with its earliest failure, the stage timeline and the next steps.
// Same visibility as GetJob; an unknown id is an error (the server 404s).
func (c *Client) GetJobDiagnosis(id string) (job.Diagnosis, error) {
	var res job.Diagnosis
	err := c.doJSON(http.MethodGet, "/v1/jobs/"+url.PathEscape(id)+"/diagnosis", nil, &res)
	return res, err
}

// GetJobWorktree fetches the live state of a job's WT-01 managed worktree (branch,
// HEAD, commits ahead of the base, uncommitted changes, merged-into-base). A job
// without a managed worktree is a 404 from the server.
func (c *Client) GetJobWorktree(id string) (job.WorktreeStatus, error) {
	var st job.WorktreeStatus
	err := c.doJSON(http.MethodGet, "/v1/jobs/"+url.PathEscape(id)+"/worktree", nil, &st)
	return st, err
}

// RemoveJobWorktree runs `git worktree remove` for a job's managed worktree on the
// machine serving the request. A worktree with uncommitted changes is refused (409)
// unless force is set; deleteBranch also deletes the branch (the deliverable, so it
// is opt-in). The returned status has Exists=false on success.
func (c *Client) RemoveJobWorktree(id string, force, deleteBranch bool) (job.WorktreeStatus, error) {
	var st job.WorktreeStatus
	q := url.Values{}
	if force {
		q.Set("force", "1")
	}
	if deleteBranch {
		q.Set("delete_branch", "1")
	}
	path := "/v1/jobs/" + url.PathEscape(id) + "/worktree"
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	err := c.doJSON(http.MethodDelete, path, nil, &st)
	return st, err
}

// MergeJobWorktree merges a local managed worktree branch into its main checkout;
// cleanupOthers also removes the sibling fan worktrees of the same workflow step.
// ConfigReload is the receipt of POST /v1/config/reload.
type ConfigReload struct {
	Status          string   `json:"status"`
	Reloaded        bool     `json:"reloaded"`
	Rev             int64    `json:"rev"`
	Path            string   `json:"path"`
	Changed         []string `json:"changed"`
	RestartRequired []string `json:"restart_required"`
}

// ReloadConfig asks the server to re-read its config file (POST /v1/config/reload).
func (c *Client) ReloadConfig() (ConfigReload, error) {
	var out ConfigReload
	err := c.doJSON(http.MethodPost, "/v1/config/reload", nil, &out)
	return out, err
}

// DeliverJob hands a done worktree job's branch over now (POST /v1/jobs/{id}/deliver).
func (c *Client) DeliverJob(id, mode string, draft *bool, branch string) (job.DeliveryResult, error) {
	in := map[string]any{}
	if mode != "" {
		in["mode"] = mode
	}
	if draft != nil {
		in["draft"] = *draft
	}
	if branch != "" {
		in["branch"] = branch
	}
	body, err := json.Marshal(in)
	if err != nil {
		return job.DeliveryResult{}, err
	}
	var out job.DeliveryResult
	err = c.doJSON(http.MethodPost, "/v1/jobs/"+url.PathEscape(id)+"/deliver", bytes.NewReader(body), &out)
	return out, err
}

// PreviewDelivery returns the planned delivery without executing it.
func (c *Client) PreviewDelivery(id, mode string, draft *bool, branch string) (job.DeliveryPreview, error) {
	in := map[string]any{"dry_run": true}
	if mode != "" {
		in["mode"] = mode
	}
	if draft != nil {
		in["draft"] = *draft
	}
	if branch != "" {
		in["branch"] = branch
	}
	body, err := json.Marshal(in)
	if err != nil {
		return job.DeliveryPreview{}, err
	}
	var out job.DeliveryPreview
	err = c.doJSON(http.MethodPost, "/v1/jobs/"+url.PathEscape(id)+"/deliver", bytes.NewReader(body), &out)
	return out, err
}

// MergeJobWorktree merges a local managed worktree branch into its main checkout and
// runs the closing steps asked for (close the job's todo, comment on the job, clean the
// checkout up). cleanupOthers also removes the sibling fan worktrees of the same
// workflow step.
func (c *Client) MergeJobWorktree(id string, opts job.MergeOptions) (job.MergeResult, error) {
	in := map[string]any{
		"squash":         opts.Squash,
		"cleanup_others": opts.CleanupOthers,
		"todo_done":      opts.TodoDone,
		"note":           opts.Note,
		"comment":        opts.Comment,
		"cleanup":        opts.Cleanup,
	}
	body, err := json.Marshal(in)
	if err != nil {
		return job.MergeResult{}, err
	}
	var st job.MergeResult
	err = c.doJSON(http.MethodPost, "/v1/jobs/"+url.PathEscape(id)+"/worktree/merge", bytes.NewReader(body), &st)
	return st, err
}

// ListJobs queries GET /v1/jobs with the given filters and returns the unwrapped
// job array (from the {"jobs":[...]} envelope). Empty filter fields are omitted
// from the query string. It reuses job.ListOpts (the same shape the server
// consumes) so the CLI (P2-c) and the server stay in lockstep; a zero-value opts
// lists every project's jobs up to the server default limit.
func (c *Client) ListJobs(opts job.ListOpts) ([]job.JobResult, error) {
	q := url.Values{}
	if opts.Project != "" {
		q.Set("project", opts.Project)
	}
	if opts.Status != "" {
		q.Set("status", opts.Status)
	}
	if opts.Caller != "" {
		q.Set("caller", opts.Caller)
	}
	if opts.Tag != "" {
		q.Set("tag", opts.Tag)
	}
	if opts.Agent != "" {
		q.Set("agent", opts.Agent)
	}
	if opts.Runner != "" {
		q.Set("runner", opts.Runner)
	}
	if opts.Session != "" {
		q.Set("session", opts.Session)
	}
	if opts.Plan != "" {
		q.Set("plan", opts.Plan)
	}
	if opts.SourceJob != "" {
		q.Set("source_job", opts.SourceJob)
	}
	if opts.WorkflowID != "" {
		q.Set("workflow_id", opts.WorkflowID)
	}
	if opts.Hold != "" {
		q.Set("hold", opts.Hold)
	}
	if opts.Since > 0 {
		q.Set("since", strconv.FormatInt(opts.Since, 10))
	}
	if opts.Limit > 0 {
		q.Set("limit", strconv.Itoa(opts.Limit))
	}
	if opts.All {
		q.Set("all", "1")
	}
	path := "/v1/jobs"
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	var resp struct {
		Jobs []job.JobResult `json:"jobs"`
	}
	if err := c.doJSON(http.MethodGet, path, nil, &resp); err != nil {
		return nil, err
	}
	return resp.Jobs, nil
}

// ProjectMeta is one project as the server exposes it via /v1/meta (key +
// allowlists + default agent). It carries no host_path (that is a server-side
// filesystem path; the meta endpoint omits it). Used by `project list --remote`
// (E38②) and shared with the mcp client mode / worker init (E28/E37), plus the
// client-mode `project show/validate` (C2).
type ProjectMeta struct {
	Key            string   `json:"key"`
	AllowedAgents  []string `json:"allowed_agents,omitempty"`
	AllowedRunners []string `json:"allowed_runners,omitempty"`
	DefaultAgent   string   `json:"default_agent,omitempty"`
	// AllowInteractive / AllowExec mirror the server's admission gates that are
	// independent of the allowlists (web console parity); WorkerOnly marks a project
	// that exists ONLY on an online worker (no host config), which is why it has no
	// host_path and carries empty allowlists.
	AllowInteractive bool `json:"allow_interactive"`
	AllowExec        bool `json:"allow_exec"`
	WorkerOnly       bool `json:"worker_only,omitempty"`
	// Injected marks the server's built-in `default` project (not declared in config).
	Injected bool `json:"injected,omitempty"`
	// HostPath / ContainerPath are the project's two path views (additive meta
	// fields); a client node matches its cwd against both.
	HostPath      string `json:"host_path,omitempty"`
	ContainerPath string `json:"container_path,omitempty"`
}

// MatchProjectPath finds the project whose host_path or container_path contains
// cwd, longest prefix wins. A tie between different projects matches nothing.
// root is the matched path. Both views are tried because a client node may sit
// on the host or inside a container.
func MatchProjectPath(projects []ProjectMeta, cwd string) (key, root string, ok bool) {
	cwd = trimSlash(cwd)
	if cwd == "" {
		return "", "", false
	}
	bestLen, tie := -1, false
	for _, p := range projects {
		for _, raw := range []string{p.HostPath, p.ContainerPath} {
			r := trimSlash(raw)
			if r == "" || !(cwd == r || strings.HasPrefix(cwd, r+"/")) {
				continue
			}
			switch {
			case len(r) > bestLen:
				key, root, bestLen, tie = p.Key, raw, len(r), false
			case len(r) == bestLen && p.Key != key:
				tie = true
			}
		}
	}
	if key == "" || tie {
		return "", "", false
	}
	return key, root, true
}

func trimSlash(p string) string {
	p = strings.ReplaceAll(strings.TrimSpace(p), `\`, "/")
	if len(p) > 1 {
		p = strings.TrimRight(p, "/")
	}
	return p
}

// MetaAgent is one agent from the server's /v1/meta aggregate: its key/type plus the
// AGT-02 capability bits (batch = submittable as a plain job, interactive = has an
// interactive argv). Unlike AgentMeta (/v1/agents) it carries no availability probe —
// /v1/meta answers what is DEFINED, which is what a client node's `agent list` shows.
type MetaAgent struct {
	Key         string `json:"key"`
	Type        string `json:"type"`
	Batch       bool   `json:"batch"`
	Interactive bool   `json:"interactive,omitempty"`
}

// MetaRunner is one runner row from /v1/meta (name + type, plus the worker id a
// worker runner is pinned to in the server config).
type MetaRunner struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	WorkerID string `json:"worker_id,omitempty"`
}

// Meta is the server's read-only form-options aggregate (GET /v1/meta): the one
// authed round trip a config-less client node needs to answer what the server has.
type Meta struct {
	Projects []ProjectMeta `json:"projects"`
	Agents   []MetaAgent   `json:"agents"`
	Runners  []MetaRunner  `json:"runners"`
}

// Meta fetches the server's projects/agents/runners aggregate (GET /v1/meta).
func (c *Client) Meta() (Meta, error) {
	var out Meta
	if err := c.doJSON(http.MethodGet, "/v1/meta", nil, &out); err != nil {
		return Meta{}, err
	}
	return out, nil
}

// ListProjects returns the server's live projects (GET /v1/meta → projects). It
// is the remote counterpart to reading the local config's projects, so a node
// (esp. a worker) can see what the SERVER has registered.
func (c *Client) ListProjects() ([]ProjectMeta, error) {
	m, err := c.Meta()
	if err != nil {
		return nil, err
	}
	return m.Projects, nil
}

// Schedule is the client-side view of /v1/schedules. It mirrors the HTTP wire
// shape without importing internal/httpapi from the client package.
type Schedule struct {
	ID         string         `json:"id"`
	Name       string         `json:"name"`
	Type       string         `json:"type"`
	Cron       string         `json:"cron"`
	Enabled    int            `json:"enabled"`
	CatchUp    int            `json:"catch_up"`
	NextRunAt  int64          `json:"next_run_at"`
	LastRunAt  int64          `json:"last_run_at"`
	LastJobID  string         `json:"last_job_id"`
	ProjectKey string         `json:"project_key"`
	Request    job.JobRequest `json:"request"`
	// TriggerToken is the schedule's webhook secret (AUTO-02b); empty = the external
	// trigger endpoint is not enabled for it.
	TriggerToken string `json:"trigger_token,omitempty"`
	// Params is the schedule's parameter declaration list (design 2026-10-22 §D1).
	Params []job.ScheduleParam `json:"params,omitempty"`
	// Run health (design 2026-11-12 §1): MaxRuns / RunCount / ConsecutiveFailures count
	// timer-started runs only; PausedReason is "failures" or "max_runs" for a schedule
	// gofer stopped itself.
	Overlap             string `json:"overlap,omitempty"`
	MaxRuns             int    `json:"max_runs,omitempty"`
	RunCount            int    `json:"run_count,omitempty"`
	MaxFailures         int    `json:"max_failures,omitempty"`
	ConsecutiveFailures int    `json:"consecutive_failures,omitempty"`
	PausedReason        string `json:"paused_reason,omitempty"`
	// MissingReceiptAlert / MissingReceipts / ReceiptAlertAt: the 「巡检没有回执」 threshold
	// (0 = off), the current streak of runs that reported nothing, and when the card was
	// last raised (0 = none open).
	MissingReceiptAlert int   `json:"missing_receipt_alert"`
	MissingReceipts     int   `json:"missing_receipts"`
	ReceiptAlertAt      int64 `json:"receipt_alert_at,omitempty"`
	// Precheck is the command the server runs before each due tick (design 2026-11-12 §2).
	Precheck *job.SchedulePrecheck `json:"precheck,omitempty"`
	// Context is "on" or "off": whether each run gets its run number and the previous
	// run's outcome.
	Context string `json:"context,omitempty"`
	// Target is "" (submit the request as a job) or "seat:<seat id>"; LastResult is how the
	// last delivery to a seat ended.
	Target     string `json:"target,omitempty"`
	LastResult string `json:"last_result,omitempty"`
}

// CreateScheduleRequest is POST /v1/schedules. Enabled/CatchUp are pointers so
// callers can omit them and let the server defaults apply.
type CreateScheduleRequest struct {
	Name     string         `json:"name"`
	Type     string         `json:"type,omitempty"`
	Cron     string         `json:"cron"`
	DelaySec int64          `json:"delay_sec,omitempty"`
	RunAt    int64          `json:"run_at,omitempty"`
	Request  job.JobRequest `json:"request"`
	Enabled  *bool          `json:"enabled,omitempty"`
	CatchUp  *bool          `json:"catch_up,omitempty"`
	// Webhook enables the schedule's external trigger endpoint (AUTO-02b): the server
	// mints a trigger_token, shown on the schedule from then on.
	Webhook bool `json:"webhook,omitempty"`
	// Params declares the schedule's parameters (design 2026-10-22 §D1).
	Params []job.ScheduleParam `json:"params,omitempty"`
	// Run health (design 2026-11-12 §1); nil = the server's new-schedule default.
	Overlap     string `json:"overlap,omitempty"`
	MaxRuns     *int   `json:"max_runs,omitempty"`
	MaxFailures *int   `json:"max_failures,omitempty"`
	// MissingReceiptAlert: nil = the server default (3); 0 = off.
	MissingReceiptAlert *int `json:"missing_receipt_alert,omitempty"`
	// Precheck is the pre-run check; setting one needs the schedule.precheck permission.
	Precheck *job.SchedulePrecheck `json:"precheck,omitempty"`
	// Context is "on" or "off"; "" = the server default (on).
	Context string `json:"context,omitempty"`
	// Target is "seat:<seat id>" to deliver request.prompt to a seat instead of submitting a job.
	Target string `json:"target,omitempty"`
}

// PatchScheduleRequest is PATCH /v1/schedules/{id} (design 2026-10-22 §D4). Every field
// is a pointer so an untouched one stays absent; the command / agent / runner / project
// are not here at all — the server refuses them (delete and recreate instead).
type PatchScheduleRequest struct {
	Cron       *string              `json:"cron,omitempty"`
	At         *int64               `json:"at,omitempty"`
	Title      *string              `json:"title,omitempty"`
	Params     *[]job.ScheduleParam `json:"params,omitempty"`
	Enabled    *bool                `json:"enabled,omitempty"`
	TimeoutSec *int                 `json:"timeout_sec,omitempty"`
	// Run health (design 2026-11-12 §1).
	Overlap     *string `json:"overlap,omitempty"`
	MaxRuns     *int    `json:"max_runs,omitempty"`
	MaxFailures *int    `json:"max_failures,omitempty"`
	// MissingReceiptAlert: the missing-receipt threshold (0 = off).
	MissingReceiptAlert *int `json:"missing_receipt_alert,omitempty"`
	// Precheck: a JSON object sets the pre-run check, the literal null clears it, nil
	// leaves it alone.
	Precheck json.RawMessage `json:"precheck,omitempty"`
	Context  *string         `json:"context,omitempty"`
	// NotifySession is the session each run tells when it ends; a pointer to "" turns the
	// notification off, nil leaves it alone.
	NotifySession *string `json:"notify_session,omitempty"`
}

// PatchSchedule edits a schedule in place and returns the updated view.
func (c *Client) PatchSchedule(id string, req PatchScheduleRequest) (Schedule, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return Schedule{}, fmt.Errorf("encode schedule patch: %w", err)
	}
	var out Schedule
	err = c.doJSON(http.MethodPatch, "/v1/schedules/"+url.PathEscape(id), bytes.NewReader(body), &out)
	return out, err
}

// CreateSchedule creates a cron schedule via POST /v1/schedules.
func (c *Client) CreateSchedule(req CreateScheduleRequest) (Schedule, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return Schedule{}, fmt.Errorf("encode schedule request: %w", err)
	}
	var out Schedule
	err = c.doJSON(http.MethodPost, "/v1/schedules", bytes.NewReader(body), &out)
	return out, err
}

// ListSchedules returns the unwrapped schedule array, optionally filtered by
// project key.
func (c *Client) ListSchedules(project string) ([]Schedule, error) {
	path := "/v1/schedules"
	if project != "" {
		path += "?project=" + url.QueryEscape(project)
	}
	var resp struct {
		Schedules []Schedule `json:"schedules"`
	}
	if err := c.doJSON(http.MethodGet, path, nil, &resp); err != nil {
		return nil, err
	}
	return resp.Schedules, nil
}

// GetSchedule fetches one schedule by id.
func (c *Client) GetSchedule(id string) (Schedule, error) {
	var out Schedule
	err := c.doJSON(http.MethodGet, "/v1/schedules/"+url.PathEscape(id), nil, &out)
	return out, err
}

// DeleteSchedule deletes one schedule by id.
func (c *Client) DeleteSchedule(id string) error {
	return c.doJSON(http.MethodDelete, "/v1/schedules/"+url.PathEscape(id), nil, nil)
}

// Wakeup is the client-side view of one JOB-09 wakeup (design §五.1): an event
// subscription or timer registered on a job that starts a continuation of it when
// it fires. Timestamps are unix SECONDS; Enabled is the switch the web toggles.
type Wakeup struct {
	ID                string   `json:"id"`
	JobID             string   `json:"job_id"`
	Kind              string   `json:"kind"`
	At                int64    `json:"at,omitempty"`
	EverySec          int64    `json:"every_sec,omitempty"`
	Cron              string   `json:"cron,omitempty"`
	Timezone          string   `json:"timezone,omitempty"`
	EventTypes        []string `json:"event_types,omitempty"`
	FilterJobID       string   `json:"filter_job_id,omitempty"`
	FilterStatus      []string `json:"filter_status,omitempty"`
	Mode              string   `json:"mode"`
	Instruction       string   `json:"instruction,omitempty"`
	Enabled           bool     `json:"enabled"`
	Revision          int64    `json:"revision"`
	NextRunAt         int64    `json:"next_run_at,omitempty"`
	LastFiredAt       int64    `json:"last_fired_at,omitempty"`
	FiredCount        int64    `json:"fired_count"`
	CoalescedCount    int64    `json:"coalesced_count"`
	ContinuationJobID string   `json:"continuation_job_id,omitempty"`
	// PendingDelivery marks a receipt that already triggered and waits for its resident
	// target to come back to idle; ContinuationJobID is empty then, because the wakeup
	// started no job yet.
	PendingDelivery bool   `json:"pending_delivery,omitempty"`
	CreatedBy       string `json:"created_by,omitempty"`
	CreatedAt       int64  `json:"created_at"`
	ExpiresAt       int64  `json:"expires_at,omitempty"`
}

// WakeupsResp is the `{wakeups: [...]}` envelope of the list endpoint.
type WakeupsResp struct {
	Wakeups []Wakeup `json:"wakeups"`
}

// CreateWakeup registers a wakeup on a job (POST /v1/jobs/{id}/wakeups). spec.JobID is
// taken from the path, so a body value is ignored.
func (c *Client) CreateWakeup(jobID string, spec job.WakeupSpec) (Wakeup, error) {
	body, err := json.Marshal(spec)
	if err != nil {
		return Wakeup{}, fmt.Errorf("encode wakeup request: %w", err)
	}
	var out Wakeup
	err = c.doJSON(http.MethodPost, "/v1/jobs/"+url.PathEscape(jobID)+"/wakeups", bytes.NewReader(body), &out)
	return out, err
}

// ListWakeups returns a job's wakeups, oldest first.
func (c *Client) ListWakeups(jobID string) ([]Wakeup, error) {
	var out WakeupsResp
	err := c.doJSON(http.MethodGet, "/v1/jobs/"+url.PathEscape(jobID)+"/wakeups", nil, &out)
	return out.Wakeups, err
}

// GetWakeup returns one wakeup by id.
func (c *Client) GetWakeup(id string) (Wakeup, error) {
	var out Wakeup
	err := c.doJSON(http.MethodGet, "/v1/wakeups/"+url.PathEscape(id), nil, &out)
	return out, err
}

// SetWakeupEnabled flips a wakeup's switch (PATCH /v1/wakeups/{id}). Enabling a timer
// re-arms it from now — the ticks it missed while off are not replayed.
func (c *Client) SetWakeupEnabled(id string, enabled bool) (Wakeup, error) {
	body, err := json.Marshal(map[string]bool{"enabled": enabled})
	if err != nil {
		return Wakeup{}, fmt.Errorf("encode wakeup patch: %w", err)
	}
	var out Wakeup
	err = c.doJSON(http.MethodPatch, "/v1/wakeups/"+url.PathEscape(id), bytes.NewReader(body), &out)
	return out, err
}

// DeleteWakeup removes a wakeup (DELETE /v1/wakeups/{id}).
func (c *Client) DeleteWakeup(id string) error {
	return c.doJSON(http.MethodDelete, "/v1/wakeups/"+url.PathEscape(id), nil, nil)
}

// Retry is the client-side view of one AUTO-03 durable retry row (design §二.3): the
// scheduled re-run of a FAILED job, which a hub-side sweeper submits when NextRunAt
// arrives (so it survives a server restart). Timestamps are unix SECONDS.
//
// State is one of pending|claimed|done|cancelled: claimed means a sweeper holds the
// row right now (LeaseUntil is its lease), done means it was submitted as NewJobID.
// MaxAttempts is the attempt ceiling the row itself was scheduled under — 0 when the
// row carries no policy, and then the attempt has no `/M`.
type Retry struct {
	ID          string `json:"id"`
	SourceJobID string `json:"source_job_id"`
	Attempt     int    `json:"attempt"`
	MaxAttempts int    `json:"max_attempts,omitempty"`
	Reason      string `json:"reason"`
	NextRunAt   int64  `json:"next_run_at"`
	LeaseUntil  int64  `json:"lease_until,omitempty"`
	State       string `json:"state"`
	NewJobID    string `json:"new_job_id,omitempty"`
	CreatedAt   int64  `json:"created_at"`
}

// RetriesResp is the `{job_id, retries: [...]}` envelope of the list endpoint.
type RetriesResp struct {
	JobID   string  `json:"job_id"`
	Retries []Retry `json:"retries"`
}

// ListRetries returns a job's durable retry chain, oldest attempt first. An unknown
// job is an error (the server 404s rather than reporting an empty chain).
func (c *Client) ListRetries(jobID string) ([]Retry, error) {
	var out RetriesResp
	err := c.doJSON(http.MethodGet, "/v1/jobs/"+url.PathEscape(jobID)+"/retries", nil, &out)
	return out.Retries, err
}

// CancelRetry drops one retry that has not run yet (pending, or claimed) so the
// sweeper will not submit it. A retry that already ran or was already cancelled is
// terminal: the server answers 404 and this returns that error.
func (c *Client) CancelRetry(id string) error {
	return c.doJSON(http.MethodDelete, "/v1/retries/"+url.PathEscape(id), nil, nil)
}

// SetScheduleEnabled toggles a schedule through /enable or /disable.
func (c *Client) SetScheduleEnabled(id string, enable bool) (Schedule, error) {
	action := "disable"
	if enable {
		action = "enable"
	}
	var out Schedule
	err := c.doJSON(http.MethodPost, "/v1/schedules/"+url.PathEscape(id)+"/"+action, nil, &out)
	return out, err
}

// RotateScheduleToken mints a fresh webhook secret for a schedule (AUTO-02b,
// POST /v1/schedules/{id}/rotate-token). It also ENABLES the webhook for a schedule that
// was created without one; the previous token stops working at once.
func (c *Client) RotateScheduleToken(id string) (Schedule, error) {
	var out Schedule
	err := c.doJSON(http.MethodPost, "/v1/schedules/"+url.PathEscape(id)+"/rotate-token", nil, &out)
	return out, err
}

// RunSchedule triggers a schedule immediately without changing its next_run_at. params
// carries the run's parameter overrides (design 2026-10-22 §D3); nil runs with the
// declared defaults. An override the schedule does not declare is refused by the server
// (400 listing the declared names).
func (c *Client) RunSchedule(id string, params map[string]string) (job.JobResult, error) {
	var body io.Reader
	if len(params) > 0 {
		raw, err := json.Marshal(map[string]any{"params": params})
		if err != nil {
			return job.JobResult{}, fmt.Errorf("encode run-now params: %w", err)
		}
		body = bytes.NewReader(raw)
	}
	var out job.JobResult
	err := c.doJSON(http.MethodPost, "/v1/schedules/"+url.PathEscape(id)+"/run-now", body, &out)
	return out, err
}

// ScheduleEvent is one row of a schedule's own event stream (GET /v1/schedules/{id}/events):
// schedule.run_failed with the refusal in Detail, newest first. Field tags match
// jobstore.JobEvent so one struct decodes the envelope.
type ScheduleEvent struct {
	Seq    int64  `json:"seq"`
	JobID  string `json:"job_id"`
	Type   string `json:"type"`
	Detail string `json:"detail,omitempty"`
	At     int64  `json:"at"`
}

// ListScheduleEvents fetches a schedule's event stream (GET /v1/schedules/{id}/events) newest
// first. limit<=0 takes the server default; before>0 returns only events strictly older than that
// seq. The {"events":[...]} envelope is unwrapped to the bare slice.
func (c *Client) ListScheduleEvents(id string, limit int, before int64) ([]ScheduleEvent, error) {
	q := url.Values{}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	if before > 0 {
		q.Set("before", strconv.FormatInt(before, 10))
	}
	path := "/v1/schedules/" + url.PathEscape(id) + "/events"
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	var resp struct {
		Events []ScheduleEvent `json:"events"`
	}
	if err := c.doJSON(http.MethodGet, path, nil, &resp); err != nil {
		return nil, err
	}
	return resp.Events, nil
}

// AgentMeta is one agent as the mcp bridge contract exposes it
// (name/type/available/detail), matching mcpserver.agentEntry so the client
// backend (E28 P3) can map it 1:1. The /v1/agents endpoint actually returns the
// httpapi.agentView wire shape (key/type/available/version/error); ListAgents
// folds that into this view (name=key, detail=version when available else the
// probe error), exactly like the local mcpserver handler does.
type AgentMeta struct {
	Name      string `json:"name"`
	Type      string `json:"type"`
	Available bool   `json:"available"`
	Detail    string `json:"detail,omitempty"`
	// Health is the agent's recent-job health (SUP-01 P3), nil when the server
	// reported none (older server, or the aggregate could not be read).
	Health *AgentHealth `json:"health,omitempty"`
}

// AgentHealth is one agent's recent-job health as GET /v1/agents reports it
// (SUP-01 P3): the classified state plus the evidence behind it.
type AgentHealth struct {
	State           string `json:"state"`
	WindowSec       int    `json:"window_sec"`
	Jobs            int    `json:"jobs"`
	OK              int    `json:"ok"`
	TransientFail   int    `json:"transient_fail"`
	LastTransientAt int64  `json:"last_transient_at,omitempty"`
	LastOKAt        int64  `json:"last_ok_at,omitempty"`
}

// ListAgents fetches the server's agents (GET /v1/agents) and returns them in
// the mcp bridge contract shape. It decodes the endpoint's agentView wire shape
// then folds version/error into a single Detail (mirroring the in-process
// mcpserver list-agents handler) so client mode and standalone mode surface an
// identical agent listing.
func (c *Client) ListAgents() ([]AgentMeta, error) {
	var resp struct {
		Agents []struct {
			Key       string       `json:"key"`
			Type      string       `json:"type"`
			Available bool         `json:"available"`
			Version   string       `json:"version"`
			Error     string       `json:"error"`
			Health    *AgentHealth `json:"health"`
		} `json:"agents"`
	}
	if err := c.doJSON(http.MethodGet, "/v1/agents", nil, &resp); err != nil {
		return nil, err
	}
	out := make([]AgentMeta, 0, len(resp.Agents))
	for _, a := range resp.Agents {
		detail := a.Version
		if !a.Available {
			detail = a.Error
		}
		out = append(out, AgentMeta{
			Name:      a.Key,
			Type:      a.Type,
			Available: a.Available,
			Detail:    detail,
			Health:    a.Health,
		})
	}
	return out, nil
}

// StatsUsage is the usage block of GET /v1/stats (SUP-01 E): what each agent burned
// per window, keyed by the window's label ("24h", "7d"). A window missing from
// Windows was not computed (see Partial) — a caller must not read it as zero usage.
type StatsUsage struct {
	Windows map[string]UsageWindow `json:"windows"`
	Partial bool                   `json:"partial"`
}

// UsageWindow is one window of the aggregate: per-agent tallies plus their sum.
type UsageWindow struct {
	ByAgent map[string]UsageAgent `json:"by_agent"`
	Total   UsageAgent            `json:"total"`
}

// UsageAgent is one agent's tally in a window: Jobs counts every job it ran, the sums
// only the jobs that reported usage.
type UsageAgent struct {
	Jobs         int     `json:"jobs"`
	TotalTokens  int64   `json:"total_tokens"`
	InputTokens  int64   `json:"input_tokens"`
	OutputTokens int64   `json:"output_tokens"`
	CostUSD      float64 `json:"cost_usd"`
	// CacheReadTokens / CacheWriteTokens are sent by the plan roll-up only.
	CacheReadTokens  int64 `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens int64 `json:"cache_write_tokens,omitempty"`
}

// GetUsageStats fetches the token/cost aggregate behind /v1/stats (SUP-01 E). It
// decodes that endpoint and keeps only the usage block — which is what `agent status`
// prints — so the dashboard can grow new blocks without touching this caller.
func (c *Client) GetUsageStats() (StatsUsage, error) {
	var resp struct {
		Usage StatsUsage `json:"usage"`
	}
	err := c.doJSON(http.MethodGet, "/v1/stats", nil, &resp)
	return resp.Usage, err
}

// GetServerTZOffset reads the server's local UTC offset in seconds (bd
// h-aii-tnua) from GET /v1/stats. ok=false means the server did not report it (an
// older build), which is what lets the CLI mark a fallback timestamp "(local)".
func (c *Client) GetServerTZOffset() (offset int, ok bool, err error) {
	var resp struct {
		ServerTZOffsetSec *int `json:"server_tz_offset_sec"`
	}
	if err := c.doJSON(http.MethodGet, "/v1/stats", nil, &resp); err != nil {
		return 0, false, err
	}
	if resp.ServerTZOffsetSec == nil {
		return 0, false, nil
	}
	return *resp.ServerTZOffsetSec, true, nil
}

// ListTemplates reads a project's task-book templates (SUP-01 P5): the project's own
// .gofer/templates first, then the server's global <config-dir>/templates. Templates
// live on the SERVER's disk, so a client (CLI/console) reads them over HTTP.
func (c *Client) ListTemplates(projectKey string) ([]template.Info, error) {
	var resp struct {
		Templates []template.Info `json:"templates"`
	}
	path := "/v1/projects/" + url.PathEscape(projectKey) + "/templates"
	if err := c.doJSON(http.MethodGet, path, nil, &resp); err != nil {
		return nil, err
	}
	return resp.Templates, nil
}

// GetTemplate reads ONE template plus the SERVER's render of it (vars are sent as
// repeated `var=k=v` query params). Rendering server-side is deliberate: it is the
// only side that can expand {{include: …}} and resolve {{head}} against the project
// the job would actually run in, so the preview equals the prompt a submit produces.
func (c *Client) GetTemplate(projectKey, name string, vars map[string]string) (template.Preview, error) {
	path := "/v1/projects/" + url.PathEscape(projectKey) + "/templates/" + url.PathEscape(name)
	q := url.Values{}
	for _, k := range sortedKeys(vars) {
		q.Add("var", k+"="+vars[k])
	}
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	var out template.Preview
	if err := c.doJSON(http.MethodGet, path, nil, &out); err != nil {
		return template.Preview{}, err
	}
	return out, nil
}

// sortedKeys returns a map's keys in a stable order (query params must be
// deterministic for caching/logging).
func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// AgentProbe is the outcome of a probe (POST /v1/agents/{key}/probe, SUP-01 P3): the
// ordinary job that carried it, its terminal status, and the first line the agent
// produced.
type AgentProbe struct {
	JobID      string `json:"job_id"`
	Status     string `json:"status"`
	ExitCode   int    `json:"exit_code"`
	DurationMs int64  `json:"duration_ms"`
	FirstLine  string `json:"first_line,omitempty"`
}

// ProbeAgent submits a probe job for one agent on the server (SUP-01 P3): a
// synchronous, tagged job whose result is the agent's liveness. project names the
// project to run it in ("" = the server's first project admitting the agent);
// timeoutSec bounds it (0 = the server default).
func (c *Client) ProbeAgent(key, project string, timeoutSec int) (AgentProbe, error) {
	body := map[string]any{}
	if project != "" {
		body["project"] = project
	}
	if timeoutSec > 0 {
		body["timeout_sec"] = timeoutSec
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return AgentProbe{}, err
	}
	var out AgentProbe
	err = c.doJSON(http.MethodPost, "/v1/agents/"+url.PathEscape(key)+"/probe", bytes.NewReader(raw), &out)
	return out, err
}

// WorkerCaps is a worker's capability snapshot as reported by a successful reload.
type WorkerCaps struct {
	Labels        []string `json:"labels"`
	Projects      []string `json:"projects"`
	Agents        []string `json:"agents"`
	MaxConcurrent int      `json:"max_concurrent"`
}

// WorkerReload is the reload endpoint's answer. Applied=true means the worker is
// now running the new config and Caps is its resulting capability snapshot.
type WorkerReload struct {
	WorkerID string      `json:"worker_id"`
	Applied  bool        `json:"applied"`
	Caps     *WorkerCaps `json:"caps,omitempty"`
}

// ReloadWorker asks the server to make one worker re-read its config and WAITS for
// the worker's receipt (POST /v1/workers/{id}/reload). A worker that refuses the new
// config comes back as a non-2xx whose error text carries the worker's OWN reason
// (errorFor keeps the server's {error,detail} verbatim) — the caller must print it
// as-is: it names the thing to fix.
//
// wait is the server-side budget (0 = the server default). The HTTP timeout is set a
// little wider so the server's own timeout answer (504, with context) wins the race
// against a client-side abort, which would say nothing useful.
func (c *Client) ReloadWorker(workerID, reason string, wait time.Duration) (WorkerReload, error) {
	payload := struct {
		Reason     string `json:"reason,omitempty"`
		TimeoutSec int    `json:"timeout_sec,omitempty"`
	}{Reason: reason, TimeoutSec: int(wait / time.Second)}
	body, err := json.Marshal(payload)
	if err != nil {
		return WorkerReload{}, fmt.Errorf("encode reload request: %w", err)
	}

	path := "/v1/workers/" + url.PathEscape(workerID) + "/reload"
	req, err := http.NewRequest(http.MethodPost, c.baseURL+path, bytes.NewReader(body))
	if err != nil {
		return WorkerReload{}, fmt.Errorf("build request: %w", err)
	}
	c.applyAuth(req.Header)
	req.Header.Set("Content-Type", "application/json")

	hc := &http.Client{Timeout: reloadClientTimeout(wait)}
	resp, err := hc.Do(req)
	if err != nil {
		return WorkerReload{}, fmt.Errorf("request POST %s: %w", path, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return WorkerReload{}, fmt.Errorf("read response: %w", err)
	}
	if err := errorFor(resp.StatusCode, data); err != nil {
		return WorkerReload{}, err
	}
	var out WorkerReload
	if err := json.Unmarshal(data, &out); err != nil {
		return WorkerReload{}, fmt.Errorf("decode response: %w", err)
	}
	return out, nil
}

// reloadClientTimeout gives the server room to answer its own timeout before the
// client gives up on it (default budget when wait is unset).
func reloadClientTimeout(wait time.Duration) time.Duration {
	if wait <= 0 {
		wait = 10 * time.Second
	}
	return wait + 10*time.Second
}

// GetJobRequest fetches a job's ORIGINAL request, SECRET-STRIPPED (GET /v1/jobs/{id}/
// request, P5: the endpoint now redacts by default — env values and secret-looking
// prompt/cmd become ***REDACTED***). It is for audit/display; it is NO LONGER used to
// re-submit (that moved server-side to RebuildJob). Unknown id / no request → error.
func (c *Client) GetJobRequest(id string) (job.JobRequest, error) {
	var req job.JobRequest
	err := c.doJSON(http.MethodGet, "/v1/jobs/"+url.PathEscape(id)+"/request", nil, &req)
	return req, err
}

// RebuildJob re-runs a job from its stored request + edits (P5). Empty overrides == a
// faithful re-run (the old `job rerun`); env stays server-side (only EnvSet/EnvUnset carry
// new values). Returns the NEW job's JobResult (its source_job_id links back to the source).
func (c *Client) RebuildJob(id string, ov job.RebuildOverrides) (job.JobResult, error) {
	body, err := json.Marshal(ov)
	if err != nil {
		return job.JobResult{}, fmt.Errorf("encode rebuild request: %w", err)
	}
	var res job.JobResult
	err = c.doJSON(http.MethodPost, "/v1/jobs/"+url.PathEscape(id)+"/rebuild", bytes.NewReader(body), &res)
	return res, err
}

// ListArtifacts fetches a peer job's artifact manifest (GET
// /v1/jobs/{id}/artifacts) and returns the bare `[]ArtifactItem` array as raw
// JSON (the inner "artifacts" array, unwrapped from the {"artifacts":[...]}
// envelope). It is used by the peer-http runner to回传 the产物清单 metadata onto
// the host job (P4-b); the raw bytes flow straight into the jobs.artifacts_json
// column without re-marshalling, so the manifest round-trips byte-for-byte. An
// empty/absent manifest yields a nil slice (no error).
func (c *Client) ListArtifacts(id string) (json.RawMessage, error) {
	var resp struct {
		Artifacts json.RawMessage `json:"artifacts"`
	}
	if err := c.doJSON(http.MethodGet, "/v1/jobs/"+url.PathEscape(id)+"/artifacts", nil, &resp); err != nil {
		return nil, err
	}
	return resp.Artifacts, nil
}

// GetLogs reads the byte tail of a job log stream as plain text.
func (c *Client) GetLogs(id, stream string) (string, error) {
	if stream != "stdout" && stream != "stderr" {
		return "", fmt.Errorf("invalid log stream %q (want stdout|stderr)", stream)
	}
	resp, err := c.do(http.MethodGet, "/v1/jobs/"+url.PathEscape(id)+"/logs/"+stream+"?bytes=262144", nil)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", fmt.Errorf("read log response: %w", err)
	}
	if err := errorFor(resp.StatusCode, data); err != nil {
		return "", err
	}
	return string(data), nil
}

// LogOpts controls a line-window log request.
type LogOpts struct {
	Stream string
	Lines  int
	Head   bool
}

// GetLogsTail reads the last maxBytes of a job log stream
// (GET /v1/jobs/{id}/logs/{stream}?bytes=n). It is the byte-window counterpart of
// GetLogsWindow: callers that want a bounded tail of a report (the review screen)
// pick the window themselves instead of taking the 256KB default.
func (c *Client) GetLogsTail(id, stream string, maxBytes int) (string, error) {
	if stream != "stdout" && stream != "stderr" {
		return "", fmt.Errorf("invalid log stream %q (want stdout|stderr)", stream)
	}
	if maxBytes <= 0 {
		maxBytes = 256 * 1024
	}
	resp, err := c.do(http.MethodGet, "/v1/jobs/"+url.PathEscape(id)+"/logs/"+stream+"?bytes="+strconv.Itoa(maxBytes), nil)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", fmt.Errorf("read log response: %w", err)
	}
	if err := errorFor(resp.StatusCode, data); err != nil {
		return "", err
	}
	return string(data), nil
}

// GetJobDiffFull fetches a job's captured diff as text
// (GET /v1/jobs/{id}/diff?full=1). The summary form lives on the job row
// (JobResult.DiffSummary); this is the PATCH, and a job that captured none is a 404
// (an error here), because "the diff is missing" is worth saying rather than
// printing an empty screen.
func (c *Client) GetJobDiffFull(id string) (string, error) {
	resp, err := c.do(http.MethodGet, "/v1/jobs/"+url.PathEscape(id)+"/diff?full=1", nil)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", fmt.Errorf("read diff response: %w", err)
	}
	if err := errorFor(resp.StatusCode, data); err != nil {
		return "", err
	}
	return string(data), nil
}

// GetJobReviewHints fetches a job's review hints (GET /v1/jobs/{id}/review-hints,
// gofer-hjj1): the deletion hotspots, the removed comment lines and the report's
// verification result lines, computed server-side from the same changes.diff and
// stdout tail the review screen shows. A job with neither gets empty sections, not an
// error.
func (c *Client) GetJobReviewHints(id string) (job.ReviewHints, error) {
	var out struct {
		ReviewHints job.ReviewHints `json:"review_hints"`
	}
	resp, err := c.do(http.MethodGet, "/v1/jobs/"+url.PathEscape(id)+"/review-hints", nil)
	if err != nil {
		return out.ReviewHints, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return out.ReviewHints, fmt.Errorf("read review hints response: %w", err)
	}
	if err := errorFor(resp.StatusCode, data); err != nil {
		return out.ReviewHints, err
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return out.ReviewHints, fmt.Errorf("decode review hints: %w", err)
	}
	return out.ReviewHints, nil
}

// GetLogsWindow reads a log using a line window, or the legacy byte tail when Lines is zero.
func (c *Client) GetLogsWindow(id string, opts LogOpts) (string, error) {
	if opts.Stream != "stdout" && opts.Stream != "stderr" {
		return "", fmt.Errorf("invalid log stream %q (want stdout|stderr)", opts.Stream)
	}
	path := "/v1/jobs/" + url.PathEscape(id) + "/logs/" + opts.Stream
	if opts.Lines > 0 {
		if opts.Head {
			path += "?head=1&lines=" + strconv.Itoa(opts.Lines)
		} else {
			path += "?lines=" + strconv.Itoa(opts.Lines)
		}
	} else {
		path += "?bytes=262144"
	}
	resp, err := c.do(http.MethodGet, path, nil)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", fmt.Errorf("read log response: %w", err)
	}
	if err := errorFor(resp.StatusCode, data); err != nil {
		return "", err
	}
	return string(data), nil
}

// CancelJob POSTs to /v1/jobs/{id}/cancel and returns the resulting snapshot.
// Cancelling a terminal job is a stable no-op server-side.
func (c *Client) CancelJob(id string) (job.JobResult, error) {
	var res job.JobResult
	err := c.doJSON(http.MethodPost, "/v1/jobs/"+url.PathEscape(id)+"/cancel", nil, &res)
	return res, err
}

// SayJob submits another prompt to a resident ACP session job.
func (c *Client) SayJob(id, message string) (job.JobResult, error) {
	var res job.JobResult
	body, err := json.Marshal(struct {
		Message string `json:"message"`
	}{Message: message})
	if err != nil {
		return res, err
	}
	err = c.doJSON(http.MethodPost, "/v1/jobs/"+url.PathEscape(id)+"/say", bytes.NewReader(body), &res)
	return res, err
}

// EndJob closes a resident ACP session after its current turn.
func (c *Client) EndJob(id string) (job.JobResult, error) {
	var res job.JobResult
	err := c.doJSON(http.MethodPost, "/v1/jobs/"+url.PathEscape(id)+"/end", nil, &res)
	return res, err
}

// AcceptJob POSTs to /v1/jobs/{id}/accept, recording a human's ACCEPTANCE of a
// needs_review job (GATE-01 S3): the job becomes done and the reviewer/note are kept
// as its audit trail. note is optional.
//
// There is no in-job identity to declare: since SEC-01 a job authenticates with its
// OWN credential (GOFER_JOB_TOKEN), and the server refuses accept/reject for every job
// caller from that credential — not from anything the body claims.
func (c *Client) AcceptJob(id, note string) (job.ReviewOutcome, error) {
	return c.reviewJob(id, "accept", note, false, false)
}

// AcceptJobWithoutDelivery accepts but does not deliver the worktree branch (GIT-02).
func (c *Client) AcceptJobWithoutDelivery(id, note string) (job.ReviewOutcome, error) {
	return c.reviewJob(id, "accept", note, false, true)
}

// ApproveJob POSTs to /v1/jobs/{id}/approve, recording a human's APPROVAL of a job
// awaiting approval (gofer-9b1b): the job moves to queued and runs under the same id;
// the returned snapshot is the started job. note is optional. Like accept, a job
// credential is refused server-side.
func (c *Client) ApproveJob(id, note string) (job.JobResult, error) {
	body, err := json.Marshal(struct {
		Note string `json:"note,omitempty"`
	}{Note: note})
	if err != nil {
		return job.JobResult{}, fmt.Errorf("encode approve request: %w", err)
	}
	var res job.JobResult
	err = c.doJSON(http.MethodPost, "/v1/jobs/"+url.PathEscape(id)+"/approve", bytes.NewReader(body), &res)
	return res, err
}

// RejectJob POSTs to /v1/jobs/{id}/reject, recording a human's REFUSAL of a
// needs_review job: the job becomes rejected (terminal) and the note — required — is
// kept as the reason. resume continues the work: a new job is started with the note as
// its prompt and its id comes back in the outcome. For a job awaiting approval
// (gofer-9b1b) the server rejects the hold instead: cancelled, the note optional,
// resume refused.
func (c *Client) RejectJob(id, note string, resume bool) (job.ReviewOutcome, error) {
	return c.reviewJob(id, "reject", note, resume, false)
}

// reviewJob is the shared accept/reject request (POST /v1/jobs/{id}/<verdict>).
func (c *Client) reviewJob(id, verdict, note string, resume, noDeliver bool) (job.ReviewOutcome, error) {
	body, err := json.Marshal(struct {
		Note      string `json:"note,omitempty"`
		Resume    bool   `json:"resume,omitempty"`
		NoDeliver bool   `json:"no_deliver,omitempty"`
	}{Note: note, Resume: resume, NoDeliver: noDeliver})
	if err != nil {
		return job.ReviewOutcome{}, fmt.Errorf("encode %s request: %w", verdict, err)
	}
	var res job.ReviewOutcome
	err = c.doJSON(http.MethodPost, "/v1/jobs/"+url.PathEscape(id)+"/"+verdict, bytes.NewReader(body), &res)
	return res, err
}

// ResumeJob POSTs to /v1/jobs/{id}/resume to续接 the source job's底层 agent 会话
// (session-capture P2). It returns the NEW job's snapshot (its session_id links
// back to the source session). runner is optional; when set the server enforces
// it equals the source runner (同 runner 约束). The default is async — the caller
// watches the returned job id.
func (c *Client) ResumeJob(id, prompt, runner string) (job.JobResult, error) {
	return c.ResumeJobWith(id, prompt, runner, job.ResumeOptions{})
}

// ResumeJobWith is ResumeJob with an explicit continuation form (opts.Mode:
// session|interactive|batch) and/or target agent (opts.Agent, same session family
// only). Zero opts behave exactly like ResumeJob.
func (c *Client) ResumeJobWith(id, prompt, runner string, opts job.ResumeOptions) (job.JobResult, error) {
	body, err := json.Marshal(struct {
		Prompt string            `json:"prompt"`
		Runner string            `json:"runner,omitempty"`
		Mode   string            `json:"mode,omitempty"`
		Agent  string            `json:"agent,omitempty"`
		Model  string            `json:"model,omitempty"`
		Budget *job.Budget       `json:"budget,omitempty"`
		Env    map[string]string `json:"env,omitempty"`
		// PlanID is the plan override: nil keeps the source job's plan, "" detaches
		// the continuation from any plan (the CLI's `--no-plan`).
		PlanID *string `json:"plan_id,omitempty"`
		// NoNotify drops the end-notification inherited from the source job (gofer-3db4).
		NoNotify bool `json:"no_notify,omitempty"`
		// LockPaths narrows/relocates the directory lock inherited from the source job
		// (gofer-jkd2); omitted keeps the source's declaration.
		LockPaths []string `json:"lock_paths,omitempty"`
	}{Prompt: prompt, Runner: runner, Mode: opts.Mode, Agent: opts.Agent, Model: opts.Model, Budget: opts.Budget, Env: opts.Env, PlanID: opts.Plan, NoNotify: opts.NoNotify, LockPaths: opts.LockPaths})
	if err != nil {
		return job.JobResult{}, fmt.Errorf("encode resume request: %w", err)
	}
	var res job.JobResult
	err = c.doJSON(http.MethodPost, "/v1/jobs/"+url.PathEscape(id)+"/resume", bytes.NewReader(body), &res)
	return res, err
}

// FollowUp is a queued request that will continue a live job's session after it ends.
type FollowUp = job.FollowUp

func (c *Client) QueueFollowUp(id, prompt string, reviewEach bool) (FollowUp, error) {
	body, err := json.Marshal(struct {
		Prompt     string `json:"prompt"`
		ReviewEach bool   `json:"review_each,omitempty"`
	}{prompt, reviewEach})
	if err != nil {
		return FollowUp{}, err
	}
	var out FollowUp
	err = c.doJSON(http.MethodPost, "/v1/jobs/"+url.PathEscape(id)+"/follow-ups", bytes.NewReader(body), &out)
	return out, err
}

func (c *Client) ListFollowUps(id string) ([]FollowUp, error) {
	var out struct {
		FollowUps []FollowUp `json:"follow_ups"`
	}
	err := c.doJSON(http.MethodGet, "/v1/jobs/"+url.PathEscape(id)+"/follow-ups", nil, &out)
	return out.FollowUps, err
}

func (c *Client) DropFollowUp(id string, followUpID int64) error {
	return c.doJSON(http.MethodDelete, "/v1/jobs/"+url.PathEscape(id)+"/follow-ups/"+strconv.FormatInt(followUpID, 10), nil, &struct{}{})
}

// mirroring httpapi's workflow.Step JSON (snake_case). job_id/status are empty
// for a step not yet started (the chain is strictly serial). Attempt is the 1-based
// retry attempt of this step-job (P1) and FanIndex the 1-based fan-out parallel index
// (P2); both are 0/omitted for a v1 single-job step, so the CLI only renders them when
// a step actually fanned out / retried (T4.3 `workflow show`).
type WorkflowStep struct {
	StepIndex int `json:"step_index"`
	Attempt   int `json:"attempt,omitempty"`
	FanIndex  int `json:"fan_index,omitempty"`
	// FanName is the fan's own declared name (linux-race / web …), empty when the step
	// fanned out without named fans (gofer-j5xc).
	FanName string `json:"fan_name,omitempty"`
	Name    string `json:"name,omitempty"`
	JobID   string `json:"job_id,omitempty"`
	Status  string `json:"status,omitempty"`
	// Type=="workflow" + ChildWorkflowID mark a sub-workflow step (P3 UI fix): it runs
	// no step-job, so JobID is empty and the link target is the child workflow.
	Type            string `json:"type,omitempty"`
	ChildWorkflowID string `json:"child_workflow_id,omitempty"`
	WorktreeBranch  string `json:"worktree_branch,omitempty"`
	Diff            string `json:"diff,omitempty"`
	DiffSummary     string `json:"diff_summary,omitempty"`
	// Result view (design §一·6): where the row ran, its exit code, how long it took
	// and why it failed (the failure-looking lines of its log tail, at most 20).
	Runner         string `json:"runner,omitempty"`
	ExitCode       *int   `json:"exit_code,omitempty"`
	DurationSec    int64  `json:"duration_sec,omitempty"`
	FailureExcerpt string `json:"failure_excerpt,omitempty"`
	// Cwd/Ref are where the row actually ran (a ref: step runs in a temporary
	// checkout of Ref) and StartedAt/FinishedAt are its unix-second start/end.
	Cwd        string `json:"cwd,omitempty"`
	Ref        string `json:"ref,omitempty"`
	StartedAt  int64  `json:"started_at,omitempty"`
	FinishedAt int64  `json:"finished_at,omitempty"`
}

// WorkflowEvent mirrors jobstore.WorkflowEvent's JSON (P1 timeline): the monotonic
// seq cursor, the event type, an optional detail_json blob and the unix-second
// timestamp. Used by `workflow events` (T4.3).
type WorkflowEvent struct {
	Seq        int64  `json:"seq"`
	WorkflowID string `json:"workflow_id"`
	Type       string `json:"type"`
	Detail     string `json:"detail,omitempty"`
	At         int64  `json:"at"`
}

// Workflow is the client-side view of a job-chain. It carries the workflow header
// fields plus (for GetWorkflow) the per-step chain. List/Submit/Cancel return the
// header only, so Steps is nil there; GetWorkflow inlines the chain. Field tags
// match httpapi's workflowSummary / workflowDetail JSON so one struct decodes both.
type Workflow struct {
	ID          string `json:"id"`
	Title       string `json:"title,omitempty"`
	Status      string `json:"status"`
	CurrentStep int    `json:"current_step"`
	TotalSteps  int    `json:"total_steps"`
	CallerID    string `json:"caller_id,omitempty"`
	Error       string `json:"error,omitempty"`
	CreatedAt   int64  `json:"created_at"`
	UpdatedAt   int64  `json:"updated_at"`
	// RerunOf is the workflow this one was trimmed from by `wf rerun` (design §一·7).
	RerunOf string `json:"rerun_of,omitempty"`
	// Template / TemplateSource: the template the run was submitted from and its origin
	// (builtin / global / project); empty for a directly submitted spec.
	Template       string         `json:"template,omitempty"`
	TemplateSource string         `json:"template_source,omitempty"`
	Steps          []WorkflowStep `json:"steps,omitempty"`
}

// SubmitWorkflow POSTs a WorkflowSpec as JSON to /v1/workflows and returns the
// created workflow header (running, step 1 started). The caller id is stamped
// server-side, so the spec carries no caller field (design §5.7).
func (c *Client) SubmitWorkflow(spec workflow.Spec) (Workflow, error) {
	body, err := json.Marshal(spec)
	if err != nil {
		return Workflow{}, fmt.Errorf("encode workflow spec: %w", err)
	}
	var wf Workflow
	err = c.doJSON(http.MethodPost, "/v1/workflows", bytes.NewReader(body), &wf)
	return wf, err
}

// SubmitWorkflowTemplate asks the server to resolve a named workflow template.
func (c *Client) SubmitWorkflowTemplate(name, project string, vars map[string]string) (Workflow, error) {
	payload := map[string]any{"template": name, "vars": vars}
	if project != "" {
		payload["project"] = project
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return Workflow{}, err
	}
	var wf Workflow
	err = c.doJSON(http.MethodPost, "/v1/workflows", bytes.NewReader(body), &wf)
	return wf, err
}

// ListWorkflowTemplates lists (or, with name, shows) workflow templates; project, when
// set, also searches that project's .gofer/workflows.
func (c *Client) ListWorkflowTemplates(name, project string) ([]workflow.WorkflowTemplate, error) {
	path := "/v1/workflow-templates"
	if name != "" {
		path += "/" + url.PathEscape(name)
		if project != "" {
			path += "?project=" + url.QueryEscape(project)
		}
		var one workflow.WorkflowTemplate
		if err := c.doJSON(http.MethodGet, path, nil, &one); err != nil {
			return nil, err
		}
		return []workflow.WorkflowTemplate{one}, nil
	}
	if project != "" {
		path += "?project=" + url.QueryEscape(project)
	}
	var resp struct {
		Templates []workflow.WorkflowTemplate `json:"templates"`
	}
	if err := c.doJSON(http.MethodGet, path, nil, &resp); err != nil {
		return nil, err
	}
	return resp.Templates, nil
}

// GetWorkflowTemplateSource fetches a template's own text plus where it came from
// (project / global / builtin) via GET /v1/workflow-templates/{name}/source.
func (c *Client) GetWorkflowTemplateSource(name, project string) (workflow.TemplateSource, error) {
	path := "/v1/workflow-templates/" + url.PathEscape(name) + "/source"
	if project != "" {
		path += "?project=" + url.QueryEscape(project)
	}
	var src workflow.TemplateSource
	err := c.doJSON(http.MethodGet, path, nil, &src)
	return src, err
}

// SaveWorkflowTemplate writes a template to the global scope (scope=global) or a project's
// workspace (scope=project + project key): PUT /v1/workflow-templates/{name}. The body is
// validated server-side; a project template comes back flagged uncommitted with the git
// command that would commit it.
func (c *Client) SaveWorkflowTemplate(name, content, scope, project string) (workflow.TemplateWriteResult, error) {
	body, err := json.Marshal(map[string]string{"content": content})
	if err != nil {
		return workflow.TemplateWriteResult{}, err
	}
	var res workflow.TemplateWriteResult
	err = c.doJSON(http.MethodPut, templateWritePath(name, scope, project), bytes.NewReader(body), &res)
	return res, err
}

// DeleteWorkflowTemplate removes a global or project template (DELETE
// /v1/workflow-templates/{name}).
func (c *Client) DeleteWorkflowTemplate(name, scope, project string) (workflow.TemplateWriteResult, error) {
	var res workflow.TemplateWriteResult
	err := c.doJSON(http.MethodDelete, templateWritePath(name, scope, project), nil, &res)
	return res, err
}

// SaveWorkflowAsTemplate stores a workflow's exported spec as a named template (POST
// /v1/workflows/{id}/save-as-template), with the same scopes and validation as SaveWorkflowTemplate.
func (c *Client) SaveWorkflowAsTemplate(id, name, scope, project string) (workflow.TemplateWriteResult, error) {
	body, err := json.Marshal(map[string]string{"name": name, "scope": scope, "project": project})
	if err != nil {
		return workflow.TemplateWriteResult{}, err
	}
	var res workflow.TemplateWriteResult
	err = c.doJSON(http.MethodPost, "/v1/workflows/"+url.PathEscape(id)+"/save-as-template", bytes.NewReader(body), &res)
	return res, err
}

// templateWritePath builds /v1/workflow-templates/{name}?scope=…&project=… for a write.
func templateWritePath(name, scope, project string) string {
	path := "/v1/workflow-templates/" + url.PathEscape(name) + "?scope=" + url.QueryEscape(scope)
	if project != "" {
		path += "&project=" + url.QueryEscape(project)
	}
	return path
}

// GetWorkflow fetches a workflow header + its step chain by id (GET
// /v1/workflows/{id}). An unknown id surfaces as a 404 error.
func (c *Client) GetWorkflow(id string) (Workflow, error) {
	var wf Workflow
	err := c.doJSON(http.MethodGet, "/v1/workflows/"+url.PathEscape(id), nil, &wf)
	return wf, err
}

// ListWorkflows queries GET /v1/workflows, optionally filtered by status, and
// returns the unwrapped header array (from the {"workflows":[...]} envelope).
func (c *Client) ListWorkflows(status string) ([]Workflow, error) {
	return c.ListWorkflowsFiltered(status, "")
}

// ListWorkflowsFiltered is ListWorkflows with an optional template filter (only the runs
// submitted from that template name).
func (c *Client) ListWorkflowsFiltered(status, template string) ([]Workflow, error) {
	path := "/v1/workflows"
	q := url.Values{}
	if status != "" {
		q.Set("status", status)
	}
	if template != "" {
		q.Set("template", template)
	}
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	var resp struct {
		Workflows []Workflow `json:"workflows"`
	}
	if err := c.doJSON(http.MethodGet, path, nil, &resp); err != nil {
		return nil, err
	}
	return resp.Workflows, nil
}

// CancelWorkflow POSTs to /v1/workflows/{id}/cancel and returns the resulting
// header snapshot. Cancelling a terminal workflow is a stable no-op server-side.
func (c *Client) CancelWorkflow(id string) (Workflow, error) {
	var wf Workflow
	err := c.doJSON(http.MethodPost, "/v1/workflows/"+url.PathEscape(id)+"/cancel", nil, &wf)
	return wf, err
}

// PickWorkflowFan selects one completed fan of a join=pick workflow step.
func (c *Client) PickWorkflowFan(id string, step, fan int) (Workflow, error) {
	body, err := json.Marshal(map[string]int{"step": step, "fan": fan})
	if err != nil {
		return Workflow{}, err
	}
	var wf Workflow
	if err := c.doJSON(http.MethodPost, "/v1/workflows/"+url.PathEscape(id)+"/pick", bytes.NewReader(body), &wf); err != nil {
		return Workflow{}, err
	}
	return wf, nil
}

// RerunWorkflow re-runs a finished workflow as a NEW one (POST /v1/workflows/{id}/rerun):
// mode "failed" keeps only its failed steps (and fans), mode "from" keeps step `step`
// (number or name) and every later step. The new workflow records rerun_of; the
// original is untouched. A running workflow is refused.
func (c *Client) RerunWorkflow(id, mode, step string) (Workflow, error) {
	body, err := json.Marshal(map[string]string{"mode": mode, "step": step})
	if err != nil {
		return Workflow{}, err
	}
	var wf Workflow
	if err := c.doJSON(http.MethodPost, "/v1/workflows/"+url.PathEscape(id)+"/rerun", bytes.NewReader(body), &wf); err != nil {
		return Workflow{}, err
	}
	return wf, nil
}

// Plan is the client-side view of a plan header. GetPlan inlines its jobs,
// todos and decisions.
type Plan struct {
	PlanID      string `json:"plan_id"`
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
	Status      string `json:"status"`
	Owner       string `json:"owner,omitempty"`
	Progress    int    `json:"progress,omitempty"`
	// Project is the project this plan's todos are dispatched into (PLAN-02 P2).
	Project             string `json:"project,omitempty"`
	SupervisorSessionID string `json:"supervisor_session_id,omitempty"`
	// Paused holds the chain advance (PLAN-03); BlockedTodo is the item a failed chain
	// job parked the plan on.
	Paused      bool   `json:"paused,omitempty"`
	BlockedTodo string `json:"blocked_todo,omitempty"`
	// PausedReason / PausedUntil are the watch note of a paused plan (unix seconds).
	PausedReason string `json:"paused_reason,omitempty"`
	PausedUntil  int64  `json:"paused_until,omitempty"`
	// Leader is this plan's leader-round switch (LEAD-02): on|off, `off` by default.
	Leader string `json:"leader,omitempty"`
	// Notify is this plan's end-notification switch (gofer-3db4): on|off, `off` by
	// default. With it on, every job the plan dispatches tells the plan's supervisor
	// session that it ended.
	Notify string `json:"notify,omitempty"`
	// CompleteOn is when this plan's todos count as done: job (default) | merge (a
	// worktree todo waits for its delivery to land).
	CompleteOn string   `json:"complete_on,omitempty"`
	Tags       []string `json:"tags,omitempty"`
	// Warnings carries what a write could not refuse outright — today the "N running
	// job(s) will wake the leader when they finish" note a leader-on PATCH returns.
	Warnings []string `json:"warnings,omitempty"`
	// LeaderRound is the plan's round state, present while `leader` is on.
	LeaderRound *PlanLeaderRound         `json:"leader_round,omitempty"`
	CreatedAt   int64                    `json:"created_at"`
	UpdatedAt   int64                    `json:"updated_at"`
	Counts      *jobstore.PlanCounts     `json:"counts,omitempty"`
	TodoCounts  *jobstore.PlanTodoCounts `json:"todo_counts,omitempty"`
	Completion  *jobstore.PlanCompletion `json:"completion,omitempty"`
	Usage       *PlanUsage               `json:"usage,omitempty"`
	Jobs        []job.JobResult          `json:"jobs,omitempty"`
	Todos       []Todo                   `json:"todos,omitempty"`
	Decisions   []Decision               `json:"decisions,omitempty"`
	// WorkItem is the flow the plan belongs to (the work item linking it), when there is one.
	WorkItem *PlanWorkItem `json:"work_item,omitempty"`
	// Flow is what a create did about the plan's flow (only the create response has it).
	Flow *PlanFlowLink `json:"flow,omitempty"`
}

// PlanWorkItem is the flow a plan belongs to: the work item that links the plan and, when the
// item carries a stage flow, its steps and the current one.
type PlanWorkItem struct {
	ID     string   `json:"id"`
	Title  string   `json:"title"`
	Step   string   `json:"step,omitempty"`
	Steps  []string `json:"steps,omitempty"`
	Status string   `json:"status"`
}

// PlanLeaderRound is a plan's leader-round state (LEAD-02): the rounds already spent,
// the configured cap and the most recent leader job. Active says the GLOBAL master
// switch is on — a plan can be switched on while no round will actually fire.
type PlanLeaderRound struct {
	Round     int    `json:"round"`
	MaxRounds int    `json:"max_rounds"`
	LastJobID string `json:"last_job_id,omitempty"`
	Active    bool   `json:"active"`
}

// PlanUsage is the plan's token/cost roll-up (PLAN-02 P2): every attached job counts in
// Jobs; only the ones that reported numbers move the sums. ByAgent is keyed by agent
// and reuses UsageAgent — the same tally the dashboard's usage card shows.
type PlanUsage struct {
	Jobs        int                   `json:"jobs"`
	TotalTokens int64                 `json:"total_tokens"`
	CostUSD     float64               `json:"cost_usd"`
	ByAgent     map[string]UsageAgent `json:"by_agent"`
	// CacheReadTokens / CacheWriteTokens are the prompt-cache totals of the plan's jobs.
	CacheReadTokens  int64 `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens int64 `json:"cache_write_tokens,omitempty"`
	// Session is the supervising session's usage attributed to the plan (nil = none).
	Session *PlanSessionUsage `json:"session,omitempty"`
	// Overall is jobs + session.
	Overall struct {
		TotalTokens int64   `json:"total_tokens"`
		CostUSD     float64 `json:"cost_usd"`
	} `json:"overall"`
}

// PlanSessionUsage is the bound supervising session's usage booked on a plan.
type PlanSessionUsage struct {
	Main     runner.Usage            `json:"main"`
	Sub      runner.Usage            `json:"sub"`
	Total    runner.Usage            `json:"total"`
	ByModel  map[string]runner.Usage `json:"by_model,omitempty"`
	Sessions int                     `json:"sessions"`
}

type PlanHandoff struct {
	PlanID  string `json:"plan_id"`
	Version int    `json:"version"`
	Body    string `json:"body"`
	By      string `json:"by"`
	At      int64  `json:"at"`
}

// Todo is the client-side view of a plan todo item. JobID "" is a plain todo.
type Todo struct {
	TodoID    string `json:"todo_id"`
	PlanID    string `json:"plan_id"`
	JobID     string `json:"job_id,omitempty"`
	Title     string `json:"title"`
	Done      bool   `json:"done"`
	Status    string `json:"status,omitempty"`
	StartedAt int64  `json:"started_at,omitempty"`
	DoneAt    int64  `json:"done_at,omitempty"`
	Note      string `json:"note,omitempty"`
	Sort      int    `json:"sort,omitempty"`
	CreatedAt int64  `json:"created_at"`
	UpdatedAt int64  `json:"updated_at"`
	// PLAN-02 P2 dispatch fields (assignee … dispatch_error).
	Assignee      string            `json:"assignee,omitempty"`
	Project       string            `json:"project,omitempty"`
	Template      string            `json:"template,omitempty"`
	Vars          map[string]string `json:"vars,omitempty"`
	Verify        []string          `json:"verify,omitempty"`
	Review        bool              `json:"review,omitempty"`
	Runner        string            `json:"runner,omitempty"`
	Cwd           string            `json:"cwd,omitempty"`
	TimeoutSec    int               `json:"timeout_sec,omitempty"`
	DispatchError string            `json:"dispatch_error,omitempty"`
	// PLAN-03 chain fields: After lists the items this one waits for, Auto whether the
	// chain may start it, Cmd the argv of an exec item.
	After []string `json:"after,omitempty"`
	Auto  bool     `json:"auto"`
	Cmd   []string `json:"cmd,omitempty"`
	// Model is the model the item's job asks for (empty = the agent's own default).
	Model string `json:"model,omitempty"`
	// Budget is the spend ceiling the item's job runs under (N2 §B).
	Budget *job.Budget `json:"budget,omitempty"`
	// Acceptance is the item's acceptance criteria (gofer-3nxa.4).
	Acceptance string `json:"acceptance,omitempty"`
	// CheckPrompt / CheckPromptSource are the item's delivery-check requirement and its source.
	CheckPrompt       string `json:"check_prompt,omitempty"`
	CheckPromptSource string `json:"check_prompt_source,omitempty"`
	// Scope is the item's declared change scope (path globs, gofer-3nxa.3).
	Scope []string `json:"scope,omitempty"`
	// PrimeKeywords are the task keywords of the item's job (gofer-11tz): the tracker-prime
	// material the dispatched job receives is selected and ranked by them.
	PrimeKeywords []string `json:"prime_keywords,omitempty"`
	// ContinueFrom is the todo whose agent session this item continues; ContinuedBy the
	// successor that took this item's session; ContinueNote why the last dispatch did
	// not continue.
	ContinueFrom string `json:"continue_from,omitempty"`
	ContinuedBy  string `json:"continued_by,omitempty"`
	ContinueNote string `json:"continue_note,omitempty"`
	// Revises is the todo this item replaces after somebody sent it back (reject-todo),
	// ReviseReason the reason given; empty for an ordinary item.
	Revises      string `json:"revises,omitempty"`
	ReviseReason string `json:"revise_reason,omitempty"`
	// Jobs are the runs attached to this todo (SUP-01 C), newest first — `plan show`
	// lists them under the item. Empty for an item nobody has run.
	Jobs []TodoJob `json:"jobs,omitempty"`
}

// TodoJob is one job attached to a todo: id/status/agent plus how long it took.
type TodoJob struct {
	ID          string `json:"id"`
	Status      string `json:"status"`
	Agent       string `json:"agent,omitempty"`
	StartedAt   int64  `json:"started_at,omitempty"`
	EndedAt     int64  `json:"ended_at,omitempty"`
	DurationSec int64  `json:"duration_sec,omitempty"`
	// DeliveryState / PRURL are the job's delivery outcome (state, PR link); empty
	// when the job has no delivery record.
	DeliveryState string `json:"delivery_state,omitempty"`
	PRURL         string `json:"pr_url,omitempty"`
}

// CreatePlan POSTs /v1/plans and returns the created header. project is the project its
// todos are dispatched into (PLAN-02 P2); "" names none.
// leader is "" (off / not asked for), "on" or "off" (LEAD-02).
func (c *Client) CreatePlan(planID, title, description, project, leader string, tags ...[]string) (Plan, error) {
	return c.CreatePlanWithSupervisorSession(planID, title, description, project, leader, "", tags...)
}

// CreatePlanWithSupervisorSession creates a plan and optionally binds the
// authenticated terminal session that will supervise its dispatches.
func (c *Client) CreatePlanWithSupervisorSession(planID, title, description, project, leader, supervisorSessionID string, tags ...[]string) (Plan, error) {
	payload := map[string]any{
		"plan_id": planID, "title": title, "description": description, "project": project,
	}
	if supervisorSessionID != "" {
		payload["supervisor_session_id"] = supervisorSessionID
	}
	if leader != "" {
		payload["leader"] = leader
	}
	if len(tags) > 0 && len(tags[0]) > 0 {
		payload["tags"] = tags[0]
	}
	c.planFlow.addTo(payload)
	body, err := json.Marshal(payload)
	if err != nil {
		return Plan{}, fmt.Errorf("encode create plan: %w", err)
	}
	var p Plan
	err = c.doJSON(http.MethodPost, "/v1/plans", bytes.NewReader(body), &p)
	return p, err
}

// SetPlanSupervisorSessionID binds or clears the supervising session. A nil
// pointer preserves the current binding; a pointer to empty string clears it.
func (c *Client) SetPlanSupervisorSessionID(planID string, sessionID *string) (Plan, error) {
	payload := map[string]any{}
	if sessionID != nil {
		payload["supervisor_session_id"] = *sessionID
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return Plan{}, fmt.Errorf("encode plan supervisor session: %w", err)
	}
	var p Plan
	err = c.doJSON(http.MethodPatch, "/v1/plans/"+url.PathEscape(planID), bytes.NewReader(body), &p)
	return p, err
}

// PlanListOpts are the filter/paging knobs GET /v1/plans accepts (F-d). The zero value
// asks for the server's default page: every plan, newest first, 20 rows.
type PlanListOpts struct {
	Status  string
	Project string
	// Q matches a plan id by prefix or a title by substring, case-insensitively.
	Q      string
	Tags   []string
	Limit  int
	Offset int
}

// PlanList is one page of plans plus the paging facts around it: Total is how many
// plans match the filter (not how many came back), Limit/Offset are the page the server
// actually served (its default when the caller named none, its cap when the caller
// asked for more).
type PlanList struct {
	Plans  []Plan `json:"plans"`
	Total  int    `json:"total"`
	Limit  int    `json:"limit"`
	Offset int    `json:"offset"`
}

// ListPlans queries GET /v1/plans with the given filter/paging (F-d).
func (c *Client) ListPlans(opts PlanListOpts) (PlanList, error) {
	q := url.Values{}
	if opts.Status != "" {
		q.Set("status", opts.Status)
	}
	if opts.Project != "" {
		q.Set("project", opts.Project)
	}
	if opts.Q != "" {
		q.Set("q", opts.Q)
	}
	for _, tag := range opts.Tags {
		if tag != "" {
			q.Add("tag", tag)
		}
	}
	if opts.Limit > 0 {
		q.Set("limit", strconv.Itoa(opts.Limit))
	}
	if opts.Offset > 0 {
		q.Set("offset", strconv.Itoa(opts.Offset))
	}
	path := "/v1/plans"
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	var out PlanList
	if err := c.doJSON(http.MethodGet, path, nil, &out); err != nil {
		return PlanList{}, err
	}
	if out.Plans == nil {
		out.Plans = []Plan{}
	}
	return out, nil
}

// GetPlan fetches a plan header plus jobs by id.
func (c *Client) GetPlan(id string) (Plan, error) {
	var p Plan
	err := c.doJSON(http.MethodGet, "/v1/plans/"+url.PathEscape(id), nil, &p)
	return p, err
}

func (c *Client) GetPlanHandoff(id string, version int) (PlanHandoff, error) {
	path := "/v1/plans/" + url.PathEscape(id) + "/handoff"
	if version > 0 {
		path += "?version=" + strconv.Itoa(version)
	}
	var h PlanHandoff
	err := c.doJSON(http.MethodGet, path, nil, &h)
	return h, err
}

func (c *Client) ListPlanHandoffHistory(id string) ([]PlanHandoff, error) {
	var h []PlanHandoff
	err := c.doJSON(http.MethodGet, "/v1/plans/"+url.PathEscape(id)+"/handoff/history", nil, &h)
	return h, err
}

func (c *Client) SetPlanHandoff(id, body string, expectedVersion int) (PlanHandoff, error) {
	payload, err := json.Marshal(map[string]any{"body": body, "expected_version": expectedVersion})
	if err != nil {
		return PlanHandoff{}, err
	}
	var h PlanHandoff
	err = c.doJSON(http.MethodPut, "/v1/plans/"+url.PathEscape(id)+"/handoff", bytes.NewReader(payload), &h)
	return h, err
}

// UpdatePlan moves a plan along its lifecycle (PATCH /v1/plans/{id}, P6). status must be
// one of open/done/archived/blocked. A nil progress keeps the plan's current progress.
func (c *Client) UpdatePlan(planID, status string, progress *int) (Plan, error) {
	payload := map[string]any{}
	if status != "" {
		payload["status"] = status
	}
	if progress != nil {
		payload["progress"] = *progress
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return Plan{}, fmt.Errorf("encode update plan: %w", err)
	}
	var p Plan
	err = c.doJSON(http.MethodPatch, "/v1/plans/"+url.PathEscape(planID), bytes.NewReader(body), &p)
	return p, err
}

// UpdatePlanTags updates the plan's complete tag set and/or removes named tags.
func (c *Client) UpdatePlanTags(planID string, tags *[]string, untag []string) (Plan, error) {
	payload := map[string]any{}
	if tags != nil {
		payload["tags"] = *tags
	}
	if len(untag) > 0 {
		payload["untag"] = untag
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return Plan{}, fmt.Errorf("encode update plan tags: %w", err)
	}
	var p Plan
	err = c.doJSON(http.MethodPatch, "/v1/plans/"+url.PathEscape(planID), bytes.NewReader(body), &p)
	return p, err
}

// SetPlanLeader flips a plan's leader-round switch (PATCH /v1/plans/{id}, LEAD-02)
// without touching its status: on|off. The returned plan carries the switch's new value
// and, when it was just turned on, the warnings about the members still in flight.
func (c *Client) SetPlanLeader(planID, leader string) (Plan, error) {
	body, err := json.Marshal(map[string]string{"leader": leader})
	if err != nil {
		return Plan{}, fmt.Errorf("encode set plan leader: %w", err)
	}
	var p Plan
	err = c.doJSON(http.MethodPatch, "/v1/plans/"+url.PathEscape(planID), bytes.NewReader(body), &p)
	return p, err
}

// SetPlanNotify flips a plan's end-notification switch (gofer-3db4, PATCH
// /v1/plans/{id}): with it `on`, every job the plan dispatches tells the plan's
// supervisor session that it ended. `off` is the server's default.
func (c *Client) SetPlanNotify(planID, notify string) (Plan, error) {
	body, err := json.Marshal(map[string]string{"notify": notify})
	if err != nil {
		return Plan{}, fmt.Errorf("encode set plan notify: %w", err)
	}
	var p Plan
	err = c.doJSON(http.MethodPatch, "/v1/plans/"+url.PathEscape(planID), bytes.NewReader(body), &p)
	return p, err
}

// SetPlanCompleteOn sets when a plan's todos count as done (PATCH /v1/plans/{id}):
// `job` (default) when the job finishes, `merge` when its delivery lands.
func (c *Client) SetPlanCompleteOn(planID, completeOn string) (Plan, error) {
	body, err := json.Marshal(map[string]string{"complete_on": completeOn})
	if err != nil {
		return Plan{}, fmt.Errorf("encode set plan complete_on: %w", err)
	}
	var p Plan
	err = c.doJSON(http.MethodPatch, "/v1/plans/"+url.PathEscape(planID), bytes.NewReader(body), &p)
	return p, err
}

// RunPlan starts a plan's chain (POST /v1/plans/{id}/run, PLAN-03): it releases a pause
// and a block, queues every pending item whose dependencies are satisfied and that has
// an assignee, and returns the plan header as it stands.
func (c *Client) RunPlan(planID string) (Plan, error) {
	return c.planAction(planID, "run")
}

// PausePlan holds a plan's automatic chain advance (POST /v1/plans/{id}/pause).
func (c *Client) PausePlan(planID string) (Plan, error) {
	return c.planAction(planID, "pause")
}

// WatchPlan pauses a plan with a watch note: reason says why, until (unix seconds, 0 = no
// deadline) when to look again (POST /v1/plans/{id}/pause with a body).
func (c *Client) WatchPlan(planID, reason string, until int64) (Plan, error) {
	req := map[string]any{}
	if reason != "" {
		req["reason"] = reason
	}
	return c.postPlanWatch(planID, req, until)
}

// ExtendPlanWatch keeps a paused plan's reason and moves its deadline days days out
// (POST /v1/plans/{id}/pause {"days": N}).
func (c *Client) ExtendPlanWatch(planID string, days int) (Plan, error) {
	return c.postPlanWatch(planID, map[string]any{"days": days}, 0)
}

func (c *Client) postPlanWatch(planID string, req map[string]any, until int64) (Plan, error) {
	if until > 0 {
		req["until"] = until
	}
	body, err := json.Marshal(req)
	if err != nil {
		return Plan{}, fmt.Errorf("encode plan watch: %w", err)
	}
	var p Plan
	err = c.doJSON(http.MethodPost, "/v1/plans/"+url.PathEscape(planID)+"/pause", bytes.NewReader(body), &p)
	return p, err
}

// ResumePlan releases a plan's pause and block and advances the chain
// (POST /v1/plans/{id}/resume).
func (c *Client) ResumePlan(planID string) (Plan, error) {
	return c.planAction(planID, "resume")
}

// planAction POSTs one of the PLAN-03 plan actions; all three answer with the plan
// header, so the caller reads the new status/paused/blocked from one shape.
func (c *Client) planAction(planID, action string) (Plan, error) {
	var p Plan
	err := c.doJSON(http.MethodPost, "/v1/plans/"+url.PathEscape(planID)+"/"+action, nil, &p)
	return p, err
}

// SetPlanDriver enables (or re-configures) a plan's driver at level with budget
// (PUT /v1/plans/{id}/driver, plan R4). This version accepts the record level only: the
// server refuses assist / auto with a 400 that says so, before storing anything.
func (c *Client) SetPlanDriver(planID, level string, budget job.PlanDriverBudget) (job.PlanDriverStatus, error) {
	body, err := json.Marshal(map[string]any{"level": level, "budget": budget})
	if err != nil {
		return job.PlanDriverStatus{}, fmt.Errorf("encode plan driver: %w", err)
	}
	var st job.PlanDriverStatus
	err = c.doJSON(http.MethodPut, "/v1/plans/"+url.PathEscape(planID)+"/driver", bytes.NewReader(body), &st)
	return st, err
}

// DisablePlanDriver turns a plan's driver off (DELETE /v1/plans/{id}/driver). It is
// idempotent server-side, so asking twice answers the same off state.
func (c *Client) DisablePlanDriver(planID string) (job.PlanDriverStatus, error) {
	var st job.PlanDriverStatus
	err := c.doJSON(http.MethodDelete, "/v1/plans/"+url.PathEscape(planID)+"/driver", nil, &st)
	return st, err
}

// GetPlanDriver reads a plan's driver state (GET /v1/plans/{id}/driver): whether it is on,
// at which level, and with which budget. A plan without a driver answers Enabled=false.
func (c *Client) GetPlanDriver(planID string) (job.PlanDriverStatus, error) {
	var st job.PlanDriverStatus
	err := c.doJSON(http.MethodGet, "/v1/plans/"+url.PathEscape(planID)+"/driver", nil, &st)
	return st, err
}

// AttachJob binds an existing job to a plan.
func (c *Client) AttachJob(planID, jobID string) (Plan, error) {
	body, err := json.Marshal(map[string]string{"job_id": jobID})
	if err != nil {
		return Plan{}, fmt.Errorf("encode attach job: %w", err)
	}
	var p Plan
	err = c.doJSON(http.MethodPost, "/v1/plans/"+url.PathEscape(planID)+"/jobs", bytes.NewReader(body), &p)
	return p, err
}

// AddTodo creates a plan todo. jobID may be empty for a plain checklist item;
// note is an optional short remark. patch carries the PLAN-02 dispatch fields; the
// item is created `pending`, so nothing is dispatched until it is set ready.
func (c *Client) AddTodo(planID, title, jobID, note string, patch jobstore.TodoPatch) (Todo, error) {
	body, err := json.Marshal(struct {
		Title string `json:"title"`
		JobID string `json:"job_id"`
		Note  string `json:"note"`
		jobstore.TodoPatch
	}{Title: title, JobID: jobID, Note: note, TodoPatch: patch})
	if err != nil {
		return Todo{}, fmt.Errorf("encode add todo: %w", err)
	}
	var t Todo
	err = c.doJSON(http.MethodPost, "/v1/plans/"+url.PathEscape(planID)+"/todos", bytes.NewReader(body), &t)
	return t, err
}

// UpdateTodo sets a todo's manual done flag (legacy二态 wrapper over PatchTodo).
func (c *Client) UpdateTodo(todoID string, done bool) (Todo, error) {
	status := "pending"
	if done {
		status = "done"
	}
	return c.PatchTodo(todoID, TodoUpdate{Status: status})
}

// TodoUpdate is one PATCH /v1/todos/{id} body (PLAN-02 P2): the lifecycle fields plus
// the dispatch fields. A zero value keeps the current one — status "" (note-only or
// patch-only update), a nil note (keep), an empty append_note (nothing appended), and
// the patch's nil entries (see jobstore.TodoPatch).
type TodoUpdate struct {
	Status     string
	Note       *string
	AppendNote string
	jobstore.TodoPatch
}

// PatchTodo applies one todo update and returns the stored item. status "" keeps the
// lifecycle, note nil keeps the note, and the patch only touches the fields it names.
// The dispatch fields flatten into the same body (todoPatch's json tags are the wire
// names), so one request carries both.
func (c *Client) PatchTodo(todoID string, u TodoUpdate) (Todo, error) {
	body, err := json.Marshal(struct {
		Status     string  `json:"status,omitempty"`
		Note       *string `json:"note,omitempty"`
		AppendNote string  `json:"append_note,omitempty"`
		jobstore.TodoPatch
	}{Status: u.Status, Note: u.Note, AppendNote: u.AppendNote, TodoPatch: u.TodoPatch})
	if err != nil {
		return Todo{}, fmt.Errorf("encode update todo: %w", err)
	}
	var t Todo
	err = c.doJSON(http.MethodPatch, "/v1/todos/"+url.PathEscape(todoID), bytes.NewReader(body), &t)
	return t, err
}

// TodoDispatch is the outcome of an explicit dispatch (PLAN-02 P2):
// POST /v1/todos/{id}/dispatch. Job is nil when nothing was dispatched and Reason says
// why (the item has no assignee is refused as an error instead; a live job is reported).
type TodoDispatch struct {
	Todo       Todo           `json:"todo"`
	Job        *job.JobResult `json:"job,omitempty"`
	Dispatched bool           `json:"dispatched"`
	Reason     string         `json:"reason,omitempty"`
}

// DispatchTodo explicitly dispatches a todo's assignee (PLAN-02 P2), ignoring the
// item's status: the caller asked for it, so a `pending` or `done` item is a legitimate
// target. The server still requires an assignee and no live job.
func (c *Client) DispatchTodo(todoID string) (TodoDispatch, error) {
	var out TodoDispatch
	err := c.doJSON(http.MethodPost, "/v1/todos/"+url.PathEscape(todoID)+"/dispatch", nil, &out)
	return out, err
}

// TodoSpec is one replacement item of RejectTodo (the wire form of job.TodoSpec): the
// title is required, an empty Assignee / Model inherits the sent-back item's.
type TodoSpec struct {
	Title    string `json:"title"`
	Assignee string `json:"assignee,omitempty"`
	Model    string `json:"model,omitempty"`
}

// RejectTodoResult reports what RejectTodo did (the wire form of job.RejectTodoResult).
type RejectTodoResult struct {
	PlanID string `json:"plan_id"`
	TodoID string `json:"todo_id"`
	// NewIDs are the replacement items in chain order.
	NewIDs []string `json:"new_ids"`
	// Successors now wait for the last replacement.
	Successors []string `json:"successors,omitempty"`
	// CancelledJob is the job cancelled because the item was doing ("" = none).
	CancelledJob string `json:"cancelled_job,omitempty"`
}

// RejectTodo sends a done or doing todo back with a reason (note, required). With no
// replaces the item is copied into one new item that takes its place; with replaces they
// are chained in order. The original item becomes terminal `revision`.
func (c *Client) RejectTodo(todoID, note string, replaces []TodoSpec) (RejectTodoResult, error) {
	body, err := json.Marshal(struct {
		Note     string     `json:"note"`
		Replaces []TodoSpec `json:"replaces,omitempty"`
	}{Note: note, Replaces: replaces})
	if err != nil {
		return RejectTodoResult{}, fmt.Errorf("encode reject todo: %w", err)
	}
	var out RejectTodoResult
	err = c.doJSON(http.MethodPost, "/v1/todos/"+url.PathEscape(todoID)+"/reject", bytes.NewReader(body), &out)
	return out, err
}

// Comment is one comment on the wire (MCP-05 阶段 A): a row of a job's, a plan's or a
// checklist item's thread. Mentions is the parsed @-name list (so a client highlights
// without re-parsing the body), TriggeredJobID the first job the comment started, and
// Dispatched the full set when one comment mentioned several agents.
type Comment struct {
	ID         string   `json:"id"`
	Scope      string   `json:"scope"`
	ScopeID    string   `json:"scope_id"`
	Author     string   `json:"author"`
	AuthorKind string   `json:"author_kind"`
	Body       string   `json:"body"`
	Mentions   []string `json:"mentions"`
	CreatedAt  int64    `json:"created_at"`
	// TriggeredJobID is the job this comment dispatched ("" = none).
	TriggeredJobID string `json:"triggered_job_id,omitempty"`
	// Dispatched is the per-mention receipt, present on the POST response.
	Dispatched []CommentDispatch `json:"dispatched,omitempty"`
}

// CommentDispatch is one job an @-mention started.
type CommentDispatch struct {
	Mention string `json:"mention"`
	Kind    string `json:"kind"`
	JobID   string `json:"job_id"`
}

// commentPath maps a comment scope + object id onto the route that serves it. A todo is
// addressable by id alone (`/v1/todos/{id}/comments`), so a caller holding just a todo
// id — the CLI, an MCP tool — never needs to know its plan.
func commentPath(scope, id string) (string, error) {
	switch scope {
	case "job":
		return "/v1/jobs/" + url.PathEscape(id) + "/comments", nil
	case "plan":
		return "/v1/plans/" + url.PathEscape(id) + "/comments", nil
	case "todo":
		return "/v1/todos/" + url.PathEscape(id) + "/comments", nil
	}
	return "", fmt.Errorf("unknown comment scope %q (want job|plan|todo)", scope)
}

// PostComment records a comment on scope/id (MCP-05 阶段 A) and returns the stored row
// plus whatever its @-mentions dispatched. WHO wrote it is the server's decision, taken
// from the credential the request authenticated with (SEC-01): a caller presenting a
// job's GOFER_JOB_TOKEN comments as that job's agent (recorded, dispatching only for a
// leader inside its own plan), anyone else comments as themselves.
func (c *Client) PostComment(scope, id, body string) (Comment, error) {
	path, err := commentPath(scope, id)
	if err != nil {
		return Comment{}, err
	}
	payload := struct {
		Body string `json:"body"`
	}{Body: body}
	raw, err := json.Marshal(payload)
	if err != nil {
		return Comment{}, fmt.Errorf("encode comment: %w", err)
	}
	var out Comment
	err = c.doJSON(http.MethodPost, path, bytes.NewReader(raw), &out)
	return out, err
}

// ListComments reads one object's thread (oldest first). The {"comments":[...]}
// envelope is unwrapped; an unknown scope/id surfaces as a 404 error.
func (c *Client) ListComments(scope, id string) ([]Comment, error) {
	path, err := commentPath(scope, id)
	if err != nil {
		return nil, err
	}
	var resp struct {
		Comments []Comment `json:"comments"`
	}
	if err := c.doJSON(http.MethodGet, path, nil, &resp); err != nil {
		return nil, err
	}
	return resp.Comments, nil
}

// Decision is the client-side view of a plan_decisions row (decision channel,
// Part C §C3). PlanID "" is a global question; Options empty = free-text
// answer. State is OPEN|ANSWERED|EXPIRED; timestamps are unix seconds.
type Decision struct {
	ID         string   `json:"id"`
	PlanID     string   `json:"plan_id,omitempty"`
	Title      string   `json:"title"`
	Question   string   `json:"question"`
	Options    []string `json:"options,omitempty"`
	Answer     string   `json:"answer,omitempty"`
	State      string   `json:"state"`
	TimeoutSec int64    `json:"timeout_sec"`
	AskedAt    int64    `json:"asked_at"`
	AnsweredAt int64    `json:"answered_at,omitempty"`
	AnsweredBy string   `json:"answered_by,omitempty"`
	// SessionID / Kind identify a session-relay turn (SESS-01); empty otherwise.
	SessionID string `json:"session_id,omitempty"`
	Kind      string `json:"kind,omitempty"`
	// ReleasedBy is set when a relay turn was closed without an answer (SR-A5,
	// "user_returned"): the hook saw the human come back. Empty otherwise.
	ReleasedBy string `json:"released_by,omitempty"`
	// Detail is the JSON audit blob of a NON-turn delivery (SESS-01 §9.1 A):
	// {"path":"tmux","job_id":"…"} when the relay typed the text into a terminal
	// instead of answering a turn. Empty for real turns.
	Detail string `json:"detail,omitempty"`
	// AskKey / RepeatCount: the agent's question key and how often it was asked.
	AskKey      string `json:"ask_key,omitempty"`
	RepeatCount int    `json:"repeat_count,omitempty"`
}

// AskDecision POSTs /v1/decisions and returns the created OPEN decision.
// planID may be "" (global question); options empty = free-text answer.
// timeoutSec <= 0 / out-of-range values are clamped server-side (the
// authoritative clamp lives in jobstore.InsertDecision, plan HIGH-2).
func (c *Client) AskDecision(planID, title, question string, options []string, timeoutSec int64) (Decision, error) {
	return c.AskDecisionKeyed(planID, title, question, options, timeoutSec, "", "")
}

// AskDecisionKeyed is AskDecision with the agent's question key (a repeat of the
// same key for the same todo / job folds into the original card) and the asking
// job id (needed only when the credential is not a job's own).
func (c *Client) AskDecisionKeyed(planID, title, question string, options []string, timeoutSec int64, key, jobID string) (Decision, error) {
	body, err := json.Marshal(map[string]any{
		"plan_id": planID, "title": title, "question": question,
		"options": options, "timeout_sec": timeoutSec,
		"key": key, "job_id": jobID,
	})
	if err != nil {
		return Decision{}, fmt.Errorf("encode ask decision: %w", err)
	}
	var d Decision
	err = c.doJSON(http.MethodPost, "/v1/decisions", bytes.NewReader(body), &d)
	return d, err
}

// GetDecision fetches one decision (GET /v1/decisions/{id}); the read path
// applies lazy expiry, so a past-deadline decision comes back EXPIRED.
func (c *Client) GetDecision(id string) (Decision, error) {
	var d Decision
	err := c.doJSON(http.MethodGet, "/v1/decisions/"+url.PathEscape(id), nil, &d)
	return d, err
}

// ListDecisions queries GET /v1/decisions, optionally filtered by state and/or
// plan id ("" = no filter).
func (c *Client) ListDecisions(state, planID string) ([]Decision, error) {
	q := url.Values{}
	if state != "" {
		q.Set("state", state)
	}
	if planID != "" {
		q.Set("plan_id", planID)
	}
	path := "/v1/decisions"
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	var out struct {
		Decisions []Decision `json:"decisions"`
	}
	if err := c.doJSON(http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return out.Decisions, nil
}

// AnswerDecision POSTs /v1/decisions/{id}/answer. A non-2xx surfaces via
// errorFor: unknown id → 404 error, already answered/expired → 409 error.
func (c *Client) AnswerDecision(id, answer string) (Decision, error) {
	body, err := json.Marshal(map[string]string{"answer": answer})
	if err != nil {
		return Decision{}, fmt.Errorf("encode answer decision: %w", err)
	}
	var d Decision
	err = c.doJSON(http.MethodPost, "/v1/decisions/"+url.PathEscape(id)+"/answer", bytes.NewReader(body), &d)
	return d, err
}

// ExportWorkflow fetches a workflow's reconstructed WorkflowSpec (GET
// /v1/workflows/{id}/export, T4.1). The server strips credential-looking values
// (SR403); the returned bool reports whether anything was redacted (from the
// X-Gofer-Redacted response header) so `workflow export` can warn that a placeholder
// must be filled in before re-running. An unknown id surfaces as a 404 error.
func (c *Client) ExportWorkflow(id string) (workflow.Spec, bool, error) {
	resp, err := c.do(http.MethodGet, "/v1/workflows/"+url.PathEscape(id)+"/export", nil)
	if err != nil {
		return workflow.Spec{}, false, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return workflow.Spec{}, false, fmt.Errorf("read export response: %w", err)
	}
	if err := errorFor(resp.StatusCode, data); err != nil {
		return workflow.Spec{}, false, err
	}
	var spec workflow.Spec
	if err := json.Unmarshal(data, &spec); err != nil {
		return workflow.Spec{}, false, fmt.Errorf("decode export response: %w", err)
	}
	redacted := resp.Header.Get("X-Gofer-Redacted") == "1"
	return spec, redacted, nil
}

// ListWorkflowEvents fetches a workflow's append-only lifecycle events (GET
// /v1/workflows/{id}/events, T4.3). sinceSeq>0 returns only events strictly after that
// cursor. The {"events":[...]} envelope is unwrapped to the bare slice.
func (c *Client) ListWorkflowEvents(id string, sinceSeq int64) ([]WorkflowEvent, error) {
	path := "/v1/workflows/" + url.PathEscape(id) + "/events"
	if sinceSeq > 0 {
		path += "?since=" + url.QueryEscape(strconv.FormatInt(sinceSeq, 10))
	}
	var resp struct {
		Events []WorkflowEvent `json:"events"`
	}
	if err := c.doJSON(http.MethodGet, path, nil, &resp); err != nil {
		return nil, err
	}
	return resp.Events, nil
}

// GetInteractions lists a job's running-time interactions (GET
// /v1/jobs/{id}/interactions), unwrapping the {"interactions":[...]} envelope.
// job.Interaction's JSON tags match the endpoint's element shape, so the slice
// decodes directly. Used by the mcp client backend (E28) to surface a peer
// job's pending/answered interactions. An unknown id surfaces as a 404 error.
func (c *Client) GetInteractions(id string) ([]job.Interaction, error) {
	var resp struct {
		Interactions []job.Interaction `json:"interactions"`
	}
	if err := c.doJSON(http.MethodGet, "/v1/jobs/"+url.PathEscape(id)+"/interactions", nil, &resp); err != nil {
		return nil, err
	}
	return resp.Interactions, nil
}

// CreateInteractionRequest is the body of POST /v1/jobs/{id}/interactions. A job credential
// opens question / choice / confirmation interactions on its own job with it (gofer_ask).
type CreateInteractionRequest struct {
	Type        string                  `json:"type,omitempty"`
	Prompt      string                  `json:"prompt"`
	Options     []job.InteractionOption `json:"options,omitempty"`
	Multi       bool                    `json:"multi,omitempty"`
	AllowOther  bool                    `json:"allow_other,omitempty"`
	Recommended string                  `json:"recommended,omitempty"`
	TimeoutSec  int                     `json:"timeout_sec,omitempty"`
}

// CreateInteraction raises an interaction on a live job (POST /v1/jobs/{id}/interactions)
// and returns the created job.Interaction.
func (c *Client) CreateInteraction(jobID string, req CreateInteractionRequest) (job.Interaction, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return job.Interaction{}, fmt.Errorf("encode interaction: %w", err)
	}
	var it job.Interaction
	err = c.doJSON(http.MethodPost, "/v1/jobs/"+url.PathEscape(jobID)+"/interactions", bytes.NewReader(body), &it)
	return it, err
}

// ListPendingInteractions fetches the pending interactions across all active jobs
// (E25 监督, GET /v1/interactions?status=pending), unwrapping the
// {"interactions":[...]} envelope. Used by the mcp client backend's
// gofer_list_pending_interactions tool (supervisor discovery in client mode).
func (c *Client) ListPendingInteractions() ([]job.Interaction, error) {
	var resp struct {
		Interactions []job.Interaction `json:"interactions"`
	}
	if err := c.doJSON(http.MethodGet, "/v1/interactions?status=pending", nil, &resp); err != nil {
		return nil, err
	}
	return resp.Interactions, nil
}

// AnswerInteraction POSTs an answer to a peer interaction (P9 passthrough / E28
// client mode) and returns the updated job.Interaction the server echoes back
// (the answer endpoint returns a bare job.Interaction). Fire-and-forget callers
// may ignore the returned Interaction.
func (c *Client) AnswerInteraction(jobID, interactionID, answer string) (job.Interaction, error) {
	body, err := json.Marshal(map[string]string{"answer": answer})
	if err != nil {
		return job.Interaction{}, fmt.Errorf("encode answer: %w", err)
	}
	var it job.Interaction
	err = c.doJSON(http.MethodPost,
		"/v1/jobs/"+url.PathEscape(jobID)+"/interactions/"+url.PathEscape(interactionID)+"/answer",
		bytes.NewReader(body), &it)
	return it, err
}

// PuntInteraction POSTs to the punt endpoint (E28 client mode): the通用 sup marks a pending
// interaction as needs_human ("高危/拿不准, 留给人", y5wt). No body, no useful response — the
// central serve flips needs_human and leaves the interaction pending for a human. Returns the
// transport error only.
func (c *Client) PuntInteraction(jobID, interactionID string) error {
	return c.doJSON(http.MethodPost,
		"/v1/jobs/"+url.PathEscape(jobID)+"/interactions/"+url.PathEscape(interactionID)+"/punt",
		nil, nil)
}

// doJSON performs the request and decodes a JSON body into out on 2xx; non-2xx
// responses are turned into a friendly error carrying the server's error+detail.
func (c *Client) doJSON(method, path string, body io.Reader, out any) error {
	resp, err := c.do(method, path, body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("read response: %w", err)
	}
	if err := errorFor(resp.StatusCode, data); err != nil {
		return c.explainSugaSession(err)
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
	}
	return nil
}

// explainSugaSession says where the session id came from when the server does not know it and
// that id is $SUGA_SESSION_ID: suga named its own session, so the answer is an error that names the
// variable, never a silent switch to another variable's session. Claude / Codex ids keep the
// plain server error.
func (c *Client) explainSugaSession(err error) error {
	if c == nil || c.sessionSource != SugaSessionEnv || StatusOf(err) != http.StatusNotFound {
		return err
	}
	msg := err.Error()
	if !strings.Contains(msg, "unknown session") && !strings.Contains(msg, c.sessionID) {
		return err
	}
	return fmt.Errorf("$%s=%s is not a session registered with this gofer server (not falling back to other session variables; check the server / token, or pass --session <id>): %w", SugaSessionEnv, c.sessionID, err)
}

// do builds and sends the HTTP request, attaching the bearer token (when set)
// and a JSON content type for bodies. Both outcomes end up in the client request
// log (see reqlog.go) — the failure with its transport cause, the success only
// under GOFER_LOG_LEVEL=debug.
func (c *Client) do(method, path string, body io.Reader) (*http.Response, error) {
	start := time.Now()
	req, err := http.NewRequest(method, c.baseURL+path, body)
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	c.applyAuth(req.Header)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		c.logRequest(method, path, 0, start, err)
		return nil, fmt.Errorf("request %s %s: %w", method, path, err)
	}
	c.logRequest(method, path, resp.StatusCode, start, nil)
	return resp, nil
}

// serverError is the uniform error shape the server returns (plan §7):
// {"error":"...","detail":"..."}.
type serverError struct {
	ErrMsg string `json:"error"`
	Detail string `json:"detail"`
	Code   string `json:"code"`
	// Params fills the {name} placeholders of the err.<code> text (keyed errors only).
	Params map[string]any `json:"params"`
}

// errorFor returns a friendly Go error for a non-2xx response, preferring the
// server's {error,detail} body and falling back to the raw payload / status
// text. It returns nil for 2xx.
func errorFor(status int, body []byte) error {
	if status >= 200 && status < 300 {
		return nil
	}
	var se serverError
	jobCredentialHint := func(msg string) error {
		if (status == http.StatusUnauthorized || status == http.StatusForbidden) && strings.TrimSpace(os.Getenv(job.EnvJobToken)) != "" {
			msg += i18n.T(i18n.FromEnv(), "cli.client.job_credential_hint")
		}
		return &StatusError{Status: status, Msg: msg, Code: se.Code, Params: se.Params}
	}
	if json.Unmarshal(body, &se) == nil && se.ErrMsg != "" {
		if se.Detail != "" {
			return jobCredentialHint(fmt.Sprintf("server %d: %s: %s", status, se.ErrMsg, se.Detail))
		}
		return jobCredentialHint(fmt.Sprintf("server %d: %s", status, se.ErrMsg))
	}
	msg := strings.TrimSpace(string(body))
	if msg == "" {
		msg = http.StatusText(status)
	}
	return jobCredentialHint(fmt.Sprintf("server %d: %s", status, msg))
}

// StatusError is the error doJSON returns for a non-2xx response. Its message
// is the same friendly text as before; Status lets callers branch on 404/409
// without parsing strings (session relay hook: unknown session → re-register).
type StatusError struct {
	Status int
	Msg    string
	// Code is the server's stable error code when the body carried one ("" otherwise).
	Code string
	// Params are the values of the placeholders of the err.<Code> text.
	Params map[string]any
}

func (e *StatusError) Error() string { return e.Msg }

// IsNotifyTargetRejected reports whether err is the server refusing a submit only
// because its end-notification target is unusable (matched by the server's error
// code, never by message text).
func IsNotifyTargetRejected(err error) bool {
	var se *StatusError
	return errors.As(err, &se) && se.Code == job.ErrCodeNotifyTargetRejected
}

// StatusOf returns the HTTP status carried by err (0 when err is not a
// StatusError, e.g. a transport failure).
func StatusOf(err error) int {
	var se *StatusError
	if errors.As(err, &se) {
		return se.Status
	}
	return 0
}

// ---- session relay (SESS-01) ----

// AgentSession mirrors httpapi's sessionView (a terminal agent-CLI session
// registered through its hooks). Timestamps are unix seconds.
type AgentSession struct {
	SessionID  string `json:"session_id"`
	Agent      string `json:"agent"`
	ProjectKey string `json:"project_key,omitempty"`
	Runner     string `json:"runner,omitempty"`
	Cwd        string `json:"cwd,omitempty"`
	Title      string `json:"title,omitempty"`
	Transcript string `json:"transcript,omitempty"`
	TmuxPane   string `json:"tmux_pane,omitempty"`
	State      string `json:"state"`
	// RelayMode is the three-state switch (auto|on|off, R1). WaitReason reports
	// whether a Stop would wait right now and why (mode_on / idle_probe /
	// turn_age; empty = it would not wait) — it is what the Stop hook keys on.
	RelayMode string `json:"relay_mode"`
	// InjectMode is how a message that must be TYPED into the terminal is handled
	// (auto|hold|force, design 2026-10-22 D5).
	InjectMode string `json:"inject_mode"`
	// RelayDemotedAt: when `on` fell back to `auto` because the human typed in the
	// terminal (single-session reads; 0 = not the current story).
	RelayDemotedAt int64  `json:"relay_demoted_at,omitempty"`
	WaitReason     string `json:"wait_reason,omitempty"`
	// WaitReasonDetail explains a session that does NOT wait right now (SUP-01 D):
	// "supervising N jobs". The hook only logs it.
	WaitReasonDetail string `json:"wait_reason_detail,omitempty"`
	// WaitBudgetSec caps how long the Stop hook blocks for a reply (0 = the server
	// gave no cap); SubagentCount is the sub-agents running in the session.
	WaitBudgetSec int `json:"wait_budget_sec,omitempty"`
	SubagentCount int `json:"subagent_count,omitempty"`
	// PermissionWaitReason / PermissionWaitBudgetSec are the same verdict for a
	// terminal PERMISSION prompt: no supervising gate (the dialog blocks the terminal
	// anyway). Empty on a server that predates them — the hook then falls back to
	// WaitReason / WaitBudgetSec.
	PermissionWaitReason    string `json:"permission_wait_reason,omitempty"`
	PermissionWaitBudgetSec int    `json:"permission_wait_budget_sec,omitempty"`
	// HasPermissionHooks reports that the project has enabled session.permission
	// decision hooks: the hook sends decide_only when not waiting on the web.
	HasPermissionHooks bool `json:"has_permission_hooks,omitempty"`
	// StopJobWait is session.stop_job_wait (gofer-rhux, away|always|never): what the
	// Stop hook should do about this session's WATCHED JOBS. Empty on a server that
	// predates it — the hook then uses its own config setting, or the `away` default.
	StopJobWait string `json:"stop_job_wait,omitempty"`
	// CallerID is the authenticated caller that registered the session (its
	// owner): who may answer it, and whose live jobs keep it from auto-arming.
	CallerID string `json:"caller_id,omitempty"`
	// RefusedCallerID / RefusedAt record the last hook report that was refused
	// because it came from a caller other than the owner (gofer-eh53). `gofer
	// session show` prints them; the owner's next successful report clears them.
	RefusedCallerID string `json:"refused_caller_id,omitempty"`
	RefusedAt       int64  `json:"refused_at,omitempty"`
	TurnNo          int64  `json:"turn_no"`
	LastMessage     string `json:"last_message,omitempty"`
	LastEvent       string `json:"last_event,omitempty"`
	LastSeenAt      int64  `json:"last_seen_at"`
	StartedAt       int64  `json:"started_at"`
	EndedAt         int64  `json:"ended_at,omitempty"`
	// AutoArmed reports that the server's KEYBOARD IDLE rule alone arms relay for
	// this session (the human has been away for >= session.auto_relay_idle_sec);
	// IdleSec is the idle reading the hook reported last, -1 = unknown.
	// LastHumanAt is when a human last acted here (0 = never), the anchor of the
	// turn-age fallback.
	AutoArmed bool  `json:"auto_armed"`
	IdleSec   int64 `json:"idle_sec"`
	// HandedOffJobID is set while the session is taken over by path B's pty job
	// (§9.1 B); Notice is the one-liner the hook prints on stderr so the person at
	// the ORIGINAL terminal learns where the conversation went.
	HandedOffJobID string `json:"handed_off_job_id,omitempty"`
	HandedOffAt    int64  `json:"handed_off_at,omitempty"`
	Notice         string `json:"notice,omitempty"`
	LastHumanAt    int64  `json:"last_human_at,omitempty"`
	WatchCount     int    `json:"watch_count,omitempty"`
	// MailPending is how many mailbox letters the session still has to read.
	MailPaused  bool   `json:"mail_paused"`
	MailPending int    `json:"mail_pending,omitempty"`
	PeerName    string `json:"peer_name,omitempty"`
	// PeerNameSource is where Claude Code says the name came from (user / auto...).
	PeerNameSource string `json:"peer_name_source,omitempty"`
	PeerStatus     string `json:"peer_status,omitempty"`
	PeerMessaging  bool   `json:"peer_messaging"`
	ProgressText   string `json:"progress_text,omitempty"`
	ProgressAt     int64  `json:"progress_at,omitempty"`
	// LastCwd is the directory the hook last reported (display only).
	LastCwd string `json:"last_cwd,omitempty"`
	// Language is the language gofer writes the text IT sends this session in
	// (its project's language, else the server's; design 2026-10-27-i18n §3).
	// The hook has no config of its own, so it reads the setting here to generate
	// the prefixes and blocks it injects in the same language.
	Language string `json:"language,omitempty"`
	// Topic / Scope / TopicSource / TopicAt: what the session works on (topic one sentence,
	// scope the project-relative sub-paths it owns). TopicSource is self | human | inferred;
	// an inferred topic is derived on every read.
	Topic       string   `json:"topic,omitempty"`
	Scope       []string `json:"scope,omitempty"`
	TopicSource string   `json:"topic_source,omitempty"`
	TopicAt     int64    `json:"topic_at,omitempty"`
	// Seat is the resident seat this session sits in (nil = none): its name, purpose and
	// charter. Continuation is the one-time text of a session that has just taken the seat;
	// the server hands it out on the registration answer only.
	Seat *SessionSeat `json:"seat,omitempty"`
	// Stage is where the stage flow of the work item this session is on stands (or {enabled}
	// when it has none and its project has the flow on); the hooks inject their reminder from it.
	Stage *stagenote.Brief `json:"stage,omitempty"`
	// TeamNote is the leader protocol block of a session on a team's leader seat, present on the
	// answer to a UserPromptSubmit heartbeat only.
	TeamNote string `json:"team_note,omitempty"`
}

// SessionSeat is the seat of a session as the session view carries it.
// CharterPath is the repository-relative file holding the charter (the seat wrote "@<path>");
// Root is the project root in the spelling of the session's cwd.
type SessionSeat struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Purpose      string `json:"purpose,omitempty"`
	Charter      string `json:"charter,omitempty"`
	CharterPath  string `json:"charter_path,omitempty"`
	Root         string `json:"root,omitempty"`
	Continuation string `json:"continuation,omitempty"`
}

// Relay wait reasons reported by the server (see sessionrelay.WaitReason); the
// Stop hook picks its poll cadence from these.
const (
	WaitModeOn    = "mode_on"
	WaitIdleProbe = "idle_probe"
	WaitTurnAge   = "turn_age"
)

// Relay modes the switch can be set to (R1; server-side source of truth is
// jobstore.RelayMode*): `on` always waits, `off` never does, `auto` lets the
// server's idle / turn-age rules decide.
const (
	RelayModeAuto = "auto"
	RelayModeOn   = "on"
	RelayModeOff  = "off"
)

// SessionRegister is the POST /v1/sessions body.
type SessionRegister struct {
	SessionID  string `json:"session_id"`
	Agent      string `json:"agent"`
	ProjectKey string `json:"project_key,omitempty"`
	Runner     string `json:"runner,omitempty"`
	Cwd        string `json:"cwd,omitempty"`
	Title      string `json:"title,omitempty"`
	Transcript string `json:"transcript,omitempty"`
	TmuxPane   string `json:"tmux_pane,omitempty"`
	Event      string `json:"event,omitempty"`
	// Source is the SessionStart source the agent reported (startup|resume|clear|compact);
	// the server keys the seat notice's wording on it. Empty when the agent reports none.
	Source         string `json:"source,omitempty"`
	PeerName       string `json:"peer_name,omitempty"`
	PeerNameSource string `json:"peer_name_source,omitempty"`
	PeerStatus     string `json:"peer_status,omitempty"`
	PeerMessaging  bool   `json:"peer_messaging,omitempty"`
	// PeerSocket is the session's own Claude Code messaging endpoint; the server
	// validates it and drops an unacceptable value (no address = the name path).
	PeerSocket string `json:"peer_socket,omitempty"`
}

// SessionHeartbeat is the POST /v1/sessions/{sid}/heartbeat body.
type SessionHeartbeat struct {
	Event       string `json:"event"`
	State       string `json:"state,omitempty"`
	LastMessage string `json:"last_message,omitempty"`
	Title       string `json:"title,omitempty"`
	// Injected: this UserPromptSubmit is the relay's own continuation (no auto-off).
	Injected bool `json:"injected,omitempty"`
	// IdleSec is the OS input idle time in seconds (-1 = unknown). Set it only on
	// events that actually probed: nil means "this beat carries no reading" and
	// leaves the server's stored value alone.
	IdleSec        *int64 `json:"idle_sec,omitempty"`
	PeerName       string `json:"peer_name,omitempty"`
	PeerNameSource string `json:"peer_name_source,omitempty"`
	PeerStatus     string `json:"peer_status,omitempty"`
	PeerMessaging  *bool  `json:"peer_messaging,omitempty"`
	// PeerSocket is the same three-state field: nil = this beat carries no address
	// news, a pointer to "" clears the stored address.
	PeerSocket    *string `json:"peer_socket,omitempty"`
	ProgressText  string  `json:"progress_text,omitempty"`
	ProgressAt    int64   `json:"progress_at,omitempty"`
	ClearProgress bool    `json:"clear_progress,omitempty"`
	// Cwd is the hook's current directory (the server records it as last_cwd, for display).
	Cwd string `json:"cwd,omitempty"`
	// StopParkSec (gofer-fv6a) announces that this Stop hook is PARKING for that many
	// seconds, waiting on the session's watched jobs: while it holds, a job-end notice
	// is left to the hook rather than handed to the messenger (a peer message cannot
	// reach an agent blocked in its own Stop hook). 0 clears an announced park.
	StopParkSec *int `json:"stop_park_sec,omitempty"`
	// SubagentID / SubagentDelta report a SubagentStart (+1) / SubagentStop (-1).
	SubagentID    string `json:"subagent_id,omitempty"`
	SubagentDelta int    `json:"subagent_delta,omitempty"`
	// UsageDelta is the token usage the hook read from the transcript since its last
	// report (N2 §A); the server adds it to the session's total. Nil = none.
	UsageDelta *runner.SessionUsage `json:"usage_delta,omitempty"`
}

type SessionMessage struct {
	ID        string `json:"id"`
	SessionID string `json:"session_id"`
	Text      string `json:"text"`
	Operator  string `json:"operator,omitempty"`
	Status    string `json:"status"`
	Channel   string `json:"channel,omitempty"`
	JobID     string `json:"job_id,omitempty"`
	Error     string `json:"error,omitempty"`
	CreatedAt int64  `json:"created_at"`
	UpdatedAt int64  `json:"updated_at"`
	// Direction "reply" marks the session's own answer (gofer-6er0); Source / Peer /
	// ReplyTo describe it.
	Direction string `json:"direction,omitempty"`
	Source    string `json:"source,omitempty"`
	Peer      string `json:"peer,omitempty"`
	ReplyTo   string `json:"reply_to,omitempty"`
}

// SessionDetail is GET /v1/sessions/{sid}: the session + recent turns (newest first).
type SessionDetail struct {
	Session    AgentSession `json:"session"`
	Turns      []Decision   `json:"turns"`
	HasMore    bool         `json:"has_more"`
	NextBefore string       `json:"next_before,omitempty"`
}

// SessionFocusPlan is one open plan the session supervises.
type SessionFocusPlan struct {
	PlanID   string `json:"plan_id"`
	Title    string `json:"title,omitempty"`
	Status   string `json:"status"`
	Progress int    `json:"progress"`
	Total    int    `json:"total"`
	Next     string `json:"next,omitempty"`
	Blocked  string `json:"blocked,omitempty"`
	// Watch is the plan's watch period; set for a plan paused with a deadline or a
	// reason, whose Next is then empty (the watch holds the work).
	Watch *SessionFocusWatch `json:"watch,omitempty"`
}

// SessionFocusWatch is a plan's watch period as the session focus reports it.
type SessionFocusWatch struct {
	Reason string `json:"reason,omitempty"`
	Until  int64  `json:"until,omitempty"`
	Due    bool   `json:"due"`
}

// SessionFocusMail is one letter the session has been given but not answered.
type SessionFocusMail struct {
	ID        int64  `json:"id"`
	From      string `json:"from,omitempty"`
	Subject   string `json:"subject,omitempty"`
	CreatedAt int64  `json:"created_at,omitempty"`
}

// SessionFocus is GET /v1/sessions/{sid}/focus: what the session was doing
// before its context was compacted (or before the session resumed).
type SessionFocus struct {
	SessionID  string `json:"session_id"`
	Agent      string `json:"agent,omitempty"`
	Title      string `json:"title,omitempty"`
	Topic      string `json:"topic,omitempty"`
	ProjectKey string `json:"project_key,omitempty"`
	Cwd        string `json:"cwd,omitempty"`
	Caller     string `json:"caller,omitempty"`
	StartedAt  int64  `json:"started_at,omitempty"`

	Plans []SessionFocusPlan `json:"plans,omitempty"`
	Jobs  []SessionJobWatch  `json:"jobs,omitempty"`
	Mail  []SessionFocusMail `json:"mail,omitempty"`
}

// SessionFocus reads the session's own supervision state (plans, job watches,
// unreplied letters) for `repo prime`'s post-compact re-injection.
func (c *Client) SessionFocus(sid string) (SessionFocus, error) {
	var out SessionFocus
	err := c.doJSON(http.MethodGet, "/v1/sessions/"+url.PathEscape(sid)+"/focus", nil, &out)
	return out, err
}

// SessionJobWatch is a job summary held for Stop-hook completion injection.
type SessionJobWatch struct {
	JobID     string `json:"job_id"`
	Title     string `json:"title,omitempty"`
	Status    string `json:"status"`
	ExitCode  int    `json:"exit_code"`
	StartedAt int64  `json:"started_at,omitempty"`
	EndedAt   int64  `json:"ended_at,omitempty"`
	Duration  int64  `json:"duration_sec,omitempty"`
	// Error is the job's error line (why a held job was cancelled, gofer-9b1b).
	Error string `json:"error,omitempty"`
}

// SessionWatches is GET /v1/sessions/{sid}/watches: the session's pending job
// watches plus the sub-agents running in it right now (0 = none).
type SessionWatches struct {
	Watches       []SessionJobWatch `json:"watches"`
	SubagentCount int               `json:"subagent_count"`
}

// TurnStatus is GET /v1/sessions/{sid}/turns/{id}: outcome is one of
// open|answered|expired|relay_off; Decision.Answer holds the reply when answered.
// WaitReason is why the session still waits (mode_on / idle_probe / turn_age;
// empty = it stopped waiting), see AgentSession.WaitReason.
type TurnStatus struct {
	Outcome    string `json:"outcome"`
	Relay      bool   `json:"relay"`
	WaitReason string `json:"wait_reason,omitempty"`
	// WaitReasonDetail says why a wait that ISN'T arming (SUP-01 D): the caller is
	// supervising live jobs. Logged by the hook, never acted on.
	WaitReasonDetail string   `json:"wait_reason_detail,omitempty"`
	Decision         Decision `json:"decision"`
}

// SessionListOpts filters ListSessions.
type SessionListOpts struct {
	Project, State, Agent, Cwd string
	IncludeEnded               bool
	// IncludeInternal also lists the sessions gofer's own jobs left behind (the work
	// summarizer's); they are hidden by default.
	IncludeInternal bool
	Limit           int
}

// RegisterSession upserts an agent session (hook SessionStart / first contact).
func (c *Client) RegisterSession(in SessionRegister) (AgentSession, error) {
	body, err := json.Marshal(in)
	if err != nil {
		return AgentSession{}, fmt.Errorf("encode register session: %w", err)
	}
	var a AgentSession
	err = c.doJSON(http.MethodPost, "/v1/sessions", bytes.NewReader(body), &a)
	return a, err
}

// HeartbeatSession applies a hook event; the returned session's Relay is the
// switch the Stop hook keys on. A 404 error means the session is unknown.
func (c *Client) HeartbeatSession(sid string, hb SessionHeartbeat) (AgentSession, error) {
	body, err := json.Marshal(hb)
	if err != nil {
		return AgentSession{}, fmt.Errorf("encode heartbeat: %w", err)
	}
	var a AgentSession
	err = c.doJSON(http.MethodPost, "/v1/sessions/"+url.PathEscape(sid)+"/heartbeat", bytes.NewReader(body), &a)
	return a, err
}

// ListSessions lists agent sessions (GET /v1/sessions).
func (c *Client) ListSessions(opts SessionListOpts) ([]AgentSession, error) {
	q := url.Values{}
	if opts.Project != "" {
		q.Set("project", opts.Project)
	}
	if opts.State != "" {
		q.Set("state", opts.State)
	}
	if opts.Agent != "" {
		q.Set("agent", opts.Agent)
	}
	if opts.Cwd != "" {
		q.Set("cwd", opts.Cwd)
	}
	if opts.IncludeEnded {
		q.Set("all", "1")
	}
	if opts.IncludeInternal {
		q.Set("internal", "1")
	}
	if opts.Limit > 0 {
		q.Set("limit", strconv.Itoa(opts.Limit))
	}
	path := "/v1/sessions"
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	var out struct {
		Sessions []AgentSession `json:"sessions"`
	}
	if err := c.doJSON(http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return out.Sessions, nil
}

// GetSession fetches one session with its recent turns.
func (c *Client) GetSession(sid string, limit int, before string) (SessionDetail, error) {
	var d SessionDetail
	q := url.Values{}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	if before != "" {
		q.Set("before", before)
	}
	err := c.doJSON(http.MethodGet, "/v1/sessions/"+url.PathEscape(sid)+"?"+q.Encode(), nil, &d)
	return d, err
}

// AddSessionJobWatch registers a job for the session's Stop hook.
func (c *Client) AddSessionJobWatch(sid, jobID string) (SessionJobWatch, error) {
	body, err := json.Marshal(map[string]string{"job_id": jobID})
	if err != nil {
		return SessionJobWatch{}, fmt.Errorf("encode session watch: %w", err)
	}
	var out SessionJobWatch
	err = c.doJSON(http.MethodPost, "/v1/sessions/"+url.PathEscape(sid)+"/watches", bytes.NewReader(body), &out)
	return out, err
}

// ListSessionWatches returns the session's pending job watches together with the
// number of sub-agents running in it. A Stop hook that entered a job-only wait
// while sub-agents were running uses the count to release as soon as they finish
// (the main agent then reads their results); a server that predates the field
// answers 0.
func (c *Client) ListSessionWatches(sid string) (SessionWatches, error) {
	var out SessionWatches
	err := c.doJSON(http.MethodGet, "/v1/sessions/"+url.PathEscape(sid)+"/watches", nil, &out)
	return out, err
}

// ListSessionJobWatches returns the session's currently pending job watches.
func (c *Client) ListSessionJobWatches(sid string) ([]SessionJobWatch, error) {
	out, err := c.ListSessionWatches(sid)
	return out.Watches, err
}

// RemoveSessionJobWatch removes a pending completion watch.
func (c *Client) RemoveSessionJobWatch(sid, jobID string) error {
	return c.doJSON(http.MethodDelete, "/v1/sessions/"+url.PathEscape(sid)+"/watches/"+url.PathEscape(jobID), nil, nil)
}

func (c *Client) CompleteSessionWatchTurn(sid, turnID string, jobIDs []string) (bool, error) {
	body, err := json.Marshal(map[string][]string{"job_ids": jobIDs})
	if err != nil {
		return false, err
	}
	var out struct {
		Completed bool `json:"completed"`
	}
	path := "/v1/sessions/" + url.PathEscape(sid) + "/turns/" + url.PathEscape(turnID) + "/complete-watches"
	err = c.doJSON(http.MethodPost, path, bytes.NewReader(body), &out)
	return out.Completed, err
}

// CompleteSessionWatches marks terminal watched jobs delivered without a relay
// turn (Stop with relay off, and the UserPromptSubmit / SessionStart catch-up).
// completed=false: another hook delivered them first.
func (c *Client) CompleteSessionWatches(sid string, jobIDs []string) (bool, error) {
	body, err := json.Marshal(map[string][]string{"job_ids": jobIDs})
	if err != nil {
		return false, err
	}
	var out struct {
		Completed bool `json:"completed"`
	}
	err = c.doJSON(http.MethodPost, "/v1/sessions/"+url.PathEscape(sid)+"/watches/complete", bytes.NewReader(body), &out)
	return out.Completed, err
}

// SetSessionMailPaused pauses or resumes delivery to a session.
func (c *Client) SetSessionMailPaused(sid string, paused bool) (AgentSession, error) {
	var out AgentSession
	action := "pause"
	if !paused {
		action = "resume"
	}
	err := c.doJSON(http.MethodPost, "/v1/sessions/"+url.PathEscape(sid)+"/mail/"+action, bytes.NewReader([]byte("{}")), &out)
	return out, err
}

func (c *Client) SetSessionRelayMode(sid, mode string) (AgentSession, error) {
	body, _ := json.Marshal(map[string]string{"mode": mode})
	var a AgentSession
	err := c.doJSON(http.MethodPost, "/v1/sessions/"+url.PathEscape(sid)+"/relay", bytes.NewReader(body), &a)
	return a, err
}

// SetSessionInjectMode sets the terminal delivery mode (auto|hold|force, design
// 2026-10-22 D5): whether a message may be typed into the session's terminal, and
// whether the input area has to be confirmed empty first.
func (c *Client) SetSessionInjectMode(sid, mode string) (AgentSession, error) {
	body, _ := json.Marshal(map[string]string{"mode": mode})
	var a AgentSession
	err := c.doJSON(http.MethodPost, "/v1/sessions/"+url.PathEscape(sid)+"/inject-mode", bytes.NewReader(body), &a)
	return a, err
}

// SendHeldSessionMessages is 「现在送」: paste the session's waiting messages into its
// terminal right now, past the input-area guard and the delivery mode.
func (c *Client) SendHeldSessionMessages(sid string) error {
	return c.doJSON(http.MethodPost, "/v1/sessions/"+url.PathEscape(sid)+"/held/send",
		bytes.NewReader([]byte("{}")), nil)
}

// SetSessionOwner hands a session to another caller (POST /v1/sessions/{sid}/owner,
// gofer-eh53): the admin's way out of a token split, where a terminal's hook now
// reports as a caller the session does not belong to. Needs can_admin; 400 for a
// caller id the server does not know, 404 for an unknown session.
func (c *Client) SetSessionOwner(sid, callerID string) (AgentSession, error) {
	body, err := json.Marshal(map[string]string{"caller_id": callerID})
	if err != nil {
		return AgentSession{}, fmt.Errorf("encode session owner: %w", err)
	}
	var a AgentSession
	err = c.doJSON(http.MethodPost, "/v1/sessions/"+url.PathEscape(sid)+"/owner", bytes.NewReader(body), &a)
	return a, err
}

// SendSessionMessage submits a web message. The server chooses relay for a
// waiting turn or a one-shot messenger job for every other session state.
func (c *Client) SendSessionMessage(sid, message string) (SessionMessage, error) {
	body, err := json.Marshal(map[string]string{"message": message})
	if err != nil {
		return SessionMessage{}, err
	}
	var out SessionMessage
	err = c.doJSON(http.MethodPost, "/v1/sessions/"+url.PathEscape(sid)+"/messages", bytes.NewReader(body), &out)
	return out, err
}

// PostSessionReply reports the session's own answer to a web message (the hook
// saw it SendMessage the messenger, gofer-6er0); to is the address it was sent to.
func (c *Client) PostSessionReply(sid, text, to string) (SessionMessage, error) {
	body, err := json.Marshal(map[string]string{"text": text, "to": to})
	if err != nil {
		return SessionMessage{}, err
	}
	var out SessionMessage
	err = c.doJSON(http.MethodPost, "/v1/sessions/"+url.PathEscape(sid)+"/replies", bytes.NewReader(body), &out)
	return out, err
}

func (c *Client) ListSessionMessages(sid string) ([]SessionMessage, error) {
	var out struct {
		Messages []SessionMessage `json:"messages"`
	}
	err := c.doJSON(http.MethodGet, "/v1/sessions/"+url.PathEscape(sid)+"/outbox", nil, &out)
	return out.Messages, err
}

// OpenSessionTurn posts the agent's last message as a relay turn (hook Stop).
// A 409 error means relay is off.
func (c *Client) OpenSessionTurn(sid, msg string, timeoutSec int64, needsReply bool) (Decision, error) {
	req := map[string]any{"body": msg, "timeout_sec": timeoutSec}
	if needsReply {
		req["needs_reply"] = true // omitted when false: the server reads absence as false
	}
	body, err := json.Marshal(req)
	if err != nil {
		return Decision{}, fmt.Errorf("encode open turn: %w", err)
	}
	var d Decision
	err = c.doJSON(http.MethodPost, "/v1/sessions/"+url.PathEscape(sid)+"/turns", bytes.NewReader(body), &d)
	return d, err
}

// WaitSessionTurn long-polls a turn for up to waitSec seconds (server caps at 25).
func (c *Client) WaitSessionTurn(sid, decisionID string, waitSec int) (TurnStatus, error) {
	path := "/v1/sessions/" + url.PathEscape(sid) + "/turns/" + url.PathEscape(decisionID)
	if waitSec > 0 {
		path += "?wait=" + strconv.Itoa(waitSec)
	}
	var st TurnStatus
	err := c.doJSON(http.MethodGet, path, nil, &st)
	return st, err
}

// ReleaseSessionTurn tells the server the hook's fresh idle reading while it
// blocks on an auto-armed turn: released=true means the human is back, the turn
// is closed (EXPIRED + released_by=user_returned) and the hook must let the
// agent stop. A false return (still away, explicit relay, turn already settled)
// leaves the wait running.
func (c *Client) ReleaseSessionTurn(sid, decisionID string, idleSec int64) (bool, error) {
	body, err := json.Marshal(map[string]int64{"idle_sec": idleSec})
	if err != nil {
		return false, fmt.Errorf("encode release turn: %w", err)
	}
	var out struct {
		Released bool `json:"released"`
	}
	path := "/v1/sessions/" + url.PathEscape(sid) + "/turns/" + url.PathEscape(decisionID) + "/release"
	if err := c.doJSON(http.MethodPost, path, bytes.NewReader(body), &out); err != nil {
		return false, err
	}
	return out.Released, nil
}

// SaySession answers the session's newest OPEN turn. A 409 error means no turn is waiting.
func (c *Client) SaySession(sid, answer string) (Decision, error) {
	body, err := json.Marshal(map[string]string{"answer": answer})
	if err != nil {
		return Decision{}, fmt.Errorf("encode say: %w", err)
	}
	var d Decision
	err = c.doJSON(http.MethodPost, "/v1/sessions/"+url.PathEscape(sid)+"/say", bytes.NewReader(body), &d)
	return d, err
}

// DeleteSession removes a session registration.
func (c *Client) DeleteSession(sid string) error {
	return c.doJSON(http.MethodDelete, "/v1/sessions/"+url.PathEscape(sid), nil, nil)
}

// SessionDeliverResult is POST /v1/sessions/{sid}/deliver's answer: where the
// reply went. Path "turn" means it answered the session's OPEN turn (decision_id
// is that turn); "tmux" means it was typed into the session's terminal by an
// internal job; "takeover" means a NEW interactive pty job continues the session
// (`--resume`) and received the text as its first input (job_id is that job,
// decision_id its audit row). See sessionrelay.PathTurn / PathTmux / PathTakeover.
//
// Delivering means the internal job had already started but had not finished when
// gofer's wait window elapsed (gofer-qzv5): the text is on its way to the terminal or
// to the agent's own channel, and the session's outbox records how it ended — read it
// instead of treating this as a failure or sending again.
type SessionDeliverResult struct {
	Path       string `json:"path"`
	JobID      string `json:"job_id,omitempty"`
	DecisionID string `json:"decision_id,omitempty"`
	Delivering bool   `json:"delivering,omitempty"`
}

// DeliverSession sends a reply to a session that is NOT waiting for one
// (POST /v1/sessions/{sid}/deliver, design §9.1): an OPEN turn is answered like
// SaySession, otherwise the text is typed into the session's tmux pane. With
// allowTakeover the server may instead start a NEW `--resume` process when the
// session has no usable pane (path B) — that moves the conversation off the
// terminal the human left, so it is opt-in.
//
// A 409 means the session cannot be reached (its body names the reason: no_runner
// / no_tmux / ended / handed_off:<job> / no_resume_template /
// interactive_not_allowed / cwd_outside_project), 502 that the dispatch failed,
// 400 that the text is empty or over 8KB.
func (c *Client) DeliverSession(sid, text string, allowTakeover bool) (SessionDeliverResult, error) {
	req := map[string]any{"text": text}
	if allowTakeover {
		req["allow_takeover"] = true
	}
	body, err := json.Marshal(req)
	if err != nil {
		return SessionDeliverResult{}, fmt.Errorf("encode deliver: %w", err)
	}
	var out SessionDeliverResult
	err = c.doJSON(http.MethodPost, "/v1/sessions/"+url.PathEscape(sid)+"/deliver", bytes.NewReader(body), &out)
	return out, err
}

// SessionResumePlan is GET /v1/sessions/{sid}/takeover-plan's answer: whether a new
// process could continue the session (Can) and why not, in plain Chinese.
type SessionResumePlan struct {
	Can        bool     `json:"can"`
	Reason     string   `json:"reason,omitempty"`
	Message    string   `json:"message"`
	Warning    string   `json:"warning,omitempty"`
	State      string   `json:"state"`
	Ended      bool     `json:"ended"`
	Runner     string   `json:"runner,omitempty"`
	Agent      string   `json:"agent,omitempty"`
	ProjectKey string   `json:"project_key,omitempty"`
	Cwd        string   `json:"cwd,omitempty"`
	Command    []string `json:"command,omitempty"`
	// CwdAbs / CwdSource / CwdReason: the directory a wake-up starts in (absolute on
	// the runner), where that choice came from (transcript | registered |
	// project_root) and why, in plain Chinese.
	CwdAbs    string `json:"cwd_abs,omitempty"`
	CwdSource string `json:"cwd_source,omitempty"`
	CwdReason string `json:"cwd_reason,omitempty"`
}

// SessionTakeoverPlan asks what waking the session up would do, without doing it.
func (c *Client) SessionTakeoverPlan(sid string) (SessionResumePlan, error) {
	var out SessionResumePlan
	err := c.doJSON(http.MethodGet, "/v1/sessions/"+url.PathEscape(sid)+"/takeover-plan", nil, &out)
	return out, err
}

// ResumeSession wakes a session up (POST /v1/sessions/{sid}/resume): the server
// starts an interactive `--resume` process for it — an ended session included — and
// the answer names the job to attach to. input is optional first text for the new
// terminal. A 409 carries the reason code and a plain explanation.
func (c *Client) ResumeSession(sid, input string) (SessionDeliverResult, error) {
	req := map[string]any{}
	if input != "" {
		req["initial_input"] = input
	}
	body, err := json.Marshal(req)
	if err != nil {
		return SessionDeliverResult{}, fmt.Errorf("encode resume: %w", err)
	}
	var out SessionDeliverResult
	err = c.doJSON(http.MethodPost, "/v1/sessions/"+url.PathEscape(sid)+"/resume", bytes.NewReader(body), &out)
	return out, err
}

// ReleaseSessionTakeover gives a taken-over session back to its terminal
// (POST /v1/sessions/{sid}/release-takeover, design §9.1 B): the server cancels the
// takeover job and returns the session to idle. 409 when the session is not handed
// off, 502 when the takeover job could not be stopped.
func (c *Client) ReleaseSessionTakeover(sid string) (AgentSession, error) {
	var a AgentSession
	err := c.doJSON(http.MethodPost, "/v1/sessions/"+url.PathEscape(sid)+"/release-takeover", nil, &a)
	return a, err
}

// SessionNudge mirrors httpapi's sessionNudgeView (N2 §E): a timed reminder on a
// terminal session. Times are unix seconds.
type SessionNudge struct {
	ID          string `json:"id"`
	SessionID   string `json:"session_id"`
	Kind        string `json:"kind"` // every | stalled
	IntervalSec int64  `json:"interval_sec"`
	Text        string `json:"text"`
	UntilAt     int64  `json:"until_at,omitempty"`
	State       string `json:"state"` // active | paused | ended
	PauseReason string `json:"pause_reason,omitempty"`
	EndedReason string `json:"ended_reason,omitempty"`
	CreatedBy   string `json:"created_by,omitempty"`
	CreatedAt   int64  `json:"created_at"`
	NextRunAt   int64  `json:"next_run_at,omitempty"`
	LastFiredAt int64  `json:"last_fired_at,omitempty"`
	FireCount   int64  `json:"fire_count"`
	FailCount   int64  `json:"fail_count"`
	LastError   string `json:"last_error,omitempty"`
}

// CreateSessionNudge sets a nudge on a session (POST /v1/sessions/{sid}/nudges).
func (c *Client) CreateSessionNudge(sid, kind string, intervalSec int64, text string, untilAt int64) (SessionNudge, error) {
	body, err := json.Marshal(map[string]any{"kind": kind, "interval_sec": intervalSec, "text": text, "until_at": untilAt})
	if err != nil {
		return SessionNudge{}, fmt.Errorf("encode nudge: %w", err)
	}
	var out SessionNudge
	err = c.doJSON(http.MethodPost, "/v1/sessions/"+url.PathEscape(sid)+"/nudges", bytes.NewReader(body), &out)
	return out, err
}

// ListSessionNudges lists one session's nudges, or every session's when sid is "".
func (c *Client) ListSessionNudges(sid string, all bool) ([]SessionNudge, error) {
	path := "/v1/nudges"
	if sid != "" {
		path = "/v1/sessions/" + url.PathEscape(sid) + "/nudges"
	}
	if all {
		path += "?all=1"
	}
	var out struct {
		Nudges []SessionNudge `json:"nudges"`
	}
	err := c.doJSON(http.MethodGet, path, nil, &out)
	return out.Nudges, err
}

// SetSessionNudgeState pauses ("paused") or resumes ("active") a nudge.
func (c *Client) SetSessionNudgeState(id, state string) (SessionNudge, error) {
	body, _ := json.Marshal(map[string]string{"state": state})
	var out SessionNudge
	err := c.doJSON(http.MethodPatch, "/v1/nudges/"+url.PathEscape(id), bytes.NewReader(body), &out)
	return out, err
}

// DeleteSessionNudge removes a nudge.
func (c *Client) DeleteSessionNudge(id string) error {
	return c.doJSON(http.MethodDelete, "/v1/nudges/"+url.PathEscape(id), nil, nil)
}
