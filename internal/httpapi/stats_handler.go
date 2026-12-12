package httpapi

import (
	"net/http"
	"time"

	"github.com/gookit/rux/v2"

	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/job"
	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/runner"
	"github.com/inhere/gofer/internal/util"
)

type statsResp struct {
	Jobs      statsJobs      `json:"jobs"`
	Workflows statsWorkflows `json:"workflows"`
	Schedules statsSchedules `json:"schedules"`
	Runners   statsRunners   `json:"runners"`
	// DB, Sessions, Usage and SessionUsage describe the WHOLE server. They are pointers so a caller
	// under a ceiling gets no global number at all (gofer-7798 第二期, 计划决策 2): the fields are
	// omitted. Every unrestricted caller keeps them filled, so its payload is unchanged.
	DB       *statsDB       `json:"db,omitempty"`
	Sessions *statsSessions `json:"sessions,omitempty"`
	Usage    *statsUsage    `json:"usage,omitempty"`
	// SessionUsage is the terminal-session token usage (N2 §A) per window.
	SessionUsage       *statsSessionUsage `json:"session_usage,omitempty"`
	EscalationsPending int                `json:"escalations_pending"`
	Projects           int                `json:"projects"`
	ServerTime         int64              `json:"server_time"`
	// ServerTZOffsetSec is the server's local UTC offset in seconds (bd
	// h-aii-tnua): the CLI renders schedule/wakeup times with it, so a stamp means
	// the same clock the server acted on. Times stay unix seconds on the wire.
	ServerTZOffsetSec int    `json:"server_tz_offset_sec"`
	Version           string `json:"version,omitempty"`
	UptimeSec         int64  `json:"uptime_sec"`
	// HealthFailing names the server self-check items that are failing (design 2026-11-14
	// §5); absent when everything is healthy. `serve status` reads it to report exit 4
	// (degraded) and to print which item is at fault.
	HealthFailing []string `json:"health_failing,omitempty"`
}

// statsDBBudget caps the row-count pass of the db block (see jobstore.DBStats): a
// dashboard poll must stay cheap on a big or cold db, so the counts degrade to
// `partial: true` instead of stalling the request. Package var so tests can pin it.
var statsDBBudget = 200 * time.Millisecond

type statsJobs struct {
	Total    int            `json:"total"`
	ByStatus map[string]int `json:"by_status"`
}

type statsWorkflows struct {
	Running int `json:"running"`
	Total   int `json:"total"`
}

type statsSchedules struct {
	Total   int `json:"total"`
	Enabled int `json:"enabled"`
}

type statsRunners struct {
	WorkersConnected int `json:"workers_connected"`
	WorkersTotal     int `json:"workers_total"`
	PeersUp          int `json:"peers_up"`
}

// statsDB is the Server-DB card: the metadata db file (path/sizes), its SQLite page
// geometry, and a row count per reported table. Tables lists only tables present in
// the live schema; partial=true means the row-count budget ran out (the file/page
// fields are always complete).
type statsDB struct {
	Path         string           `json:"path"`
	SizeBytes    int64            `json:"size_bytes"`
	WALSizeBytes int64            `json:"wal_size_bytes"`
	PageSize     int64            `json:"page_size"`
	PageCount    int64            `json:"page_count"`
	Tables       map[string]int64 `json:"tables"`
	Partial      bool             `json:"partial"`
}

// statsSessions is the Sessions card: the agent-session totals split by state and by
// relay mode (both zero-filled for the known values so the shape is stable), the
// relay turns still waiting for a human answer, and the sessions seen in the last hour.
type statsSessions struct {
	Total        int            `json:"total"`
	ByState      map[string]int `json:"by_state"`
	ByRelayMode  map[string]int `json:"by_relay_mode"`
	WaitingTurns int            `json:"waiting_turns"`
	SeenWithin1h int            `json:"seen_within_1h"`
}

// statsUsage is the usage block (SUP-01 E): what each agent burned, per window. A
// window missing from the map was NOT computed (the budget ran out — see Partial);
// callers must not read a missing window as "zero usage".
type statsUsage struct {
	Windows map[string]statsUsageWindow `json:"windows"`
	Partial bool                        `json:"partial"`
}

// statsUsageWindow is one window: the per-agent tallies keyed by agent, plus their sum.
type statsUsageWindow struct {
	ByAgent map[string]statsUsageAgent `json:"by_agent"`
	Total   statsUsageAgent            `json:"total"`
}

// statsUsageAgent is one agent's tally in a window: Jobs counts every job it ran,
// the sums only the jobs that reported usage.
type statsUsageAgent struct {
	Jobs         int     `json:"jobs"`
	TotalTokens  int64   `json:"total_tokens"`
	InputTokens  int64   `json:"input_tokens"`
	OutputTokens int64   `json:"output_tokens"`
	CostUSD      float64 `json:"cost_usd"`
}

// statsSessionUsage is the terminal-session usage block: per window ("24h", "7d") the
// session count and token sums, in total and per agent. Tallied per UTC day, so a window
// covers whole day buckets (up to one extra day at its old edge). Cost is omitted unless
// a source reported one.
type statsSessionUsage struct {
	Windows map[string]statsSessionUsageWindow `json:"windows"`
}

type statsSessionUsageWindow struct {
	Sessions int                               `json:"sessions"`
	Total    statsSessionUsageTally            `json:"total"`
	ByAgent  map[string]statsSessionUsageTally `json:"by_agent"`
	// EstimatedCostUSD prices the window's per-model tallies that reported no cost with
	// the pricing table (gofer-2ldy); UnpricedModels are the models it has no price for.
	EstimatedCostUSD float64  `json:"estimated_cost_usd,omitempty"`
	UnpricedModels   []string `json:"unpriced_models,omitempty"`
}

type statsSessionUsageTally struct {
	TotalTokens      int64   `json:"total_tokens"`
	InputTokens      int64   `json:"input_tokens"`
	OutputTokens     int64   `json:"output_tokens"`
	CacheReadTokens  int64   `json:"cache_read_tokens"`
	CacheWriteTokens int64   `json:"cache_write_tokens"`
	CostUSD          float64 `json:"cost_usd,omitempty"`
}

func sessionUsageTally(u runner.Usage) statsSessionUsageTally {
	return statsSessionUsageTally{TotalTokens: u.TotalTokens, InputTokens: u.InputTokens, OutputTokens: u.OutputTokens,
		CacheReadTokens: u.CacheReadTokens, CacheWriteTokens: u.CacheWriteTokens, CostUSD: u.CostUSD}
}

func statsSessionUsageFromStore(st jobstore.SessionUsageStats, price func(string) (config.ModelPrice, bool)) statsSessionUsage {
	out := statsSessionUsage{Windows: make(map[string]statsSessionUsageWindow, len(st.Windows))}
	for label, w := range st.Windows {
		by := make(map[string]statsSessionUsageTally, len(w.ByAgent))
		for agent, u := range w.ByAgent {
			by[agent] = sessionUsageTally(u)
		}
		win := statsSessionUsageWindow{Sessions: w.Sessions, Total: sessionUsageTally(w.Total), ByAgent: by}
		if price != nil {
			win.EstimatedCostUSD, win.UnpricedModels = runner.SessionUsage{ByModel: w.ByModel}.EstimateCost(price)
		}
		out.Windows[label] = win
	}
	return out
}

// statsUsageWindows are the windows /v1/stats reports usage for — the dashboard's
// 24h/7d toggle and `agent status` read exactly these keys.
var statsUsageWindows = []time.Duration{24 * time.Hour, 7 * 24 * time.Hour}

// statsUsageBudget caps the usage pass, mirroring statsDBBudget: the two blocks are
// independent reads, so pinning one in a test does not degrade the other.
var statsUsageBudget = 200 * time.Millisecond

// statsErr is a failed step of buildStats, carrying the same message/detail pair the
// 500 envelope has always used.
type statsErr struct{ msg, detail string }

func (e *statsErr) Error() string { return e.msg + ": " + e.detail }

func (s *Server) handleStats(c *rux.Context) {
	var resp statsResp
	var serr *statsErr
	if s.ceilingActive(c) {
		// gofer-7798 第二期 (计划决策 2): a caller whose ceiling bounds projects counts only its own and
		// gets no server-global block; the unrestricted caller takes buildStats, untouched.
		resp, serr = s.buildStatsFor(s.scopeFilter(c))
	} else {
		resp, serr = s.buildStats()
	}
	if serr != nil {
		writeError(c, http.StatusInternalServerError, serr.msg, serr.detail)
		return
	}
	c.JSON(http.StatusOK, resp)
}

// buildStats computes the /v1/stats payload. It is shared by the REST handler and the
// `stats` push snapshot, so both always say the same thing.
func (s *Server) buildStats() (statsResp, *statsErr) {
	return s.buildStatsFor(nil)
}

// buildStatsFor computes the /v1/stats payload for one project restriction (gofer-7798 第二期).
// A nil scope is the unrestricted caller and takes the historical path untouched — its payload
// stays byte-identical. A restricted scope keeps the numbers that belong to a project and leaves
// the server-global ones (DB size, usage, session statistics) at their zero value instead of
// computing them over a subset (plan decision 2: a global number is never a project's number, and
// the console hides those blocks for a restricted caller).
func (s *Server) buildStatsFor(scope func(project string) bool) (statsResp, *statsErr) {
	if scope == nil {
		return s.buildStatsGlobal()
	}
	projects := s.scopedProjectKeys(scope)
	byStatus, err := s.jobs.Meta().CountJobsByStatusProjects(projects)
	if err != nil {
		return statsResp{}, &statsErr{"count jobs failed", err.Error()}
	}
	// JOB-11: `waiting_dir` 对订阅者是"排队中"，与 queued 同组计数（同 buildStatsGlobal）。
	if waiting := byStatus[job.StatusWaitingDir]; waiting > 0 {
		byStatus[job.StatusQueued] += waiting
		delete(byStatus, job.StatusWaitingDir)
	}
	jobTotal := 0
	for _, n := range byStatus {
		jobTotal += n
	}

	schedules, err := s.jobs.Meta().ListSchedules("", false)
	if err != nil {
		return statsResp{}, &statsErr{"list schedules failed", err.Error()}
	}
	totalSchedules, enabledSchedules := 0, 0
	for _, rec := range schedules {
		if !scope(rec.ProjectKey) {
			continue
		}
		totalSchedules++
		if rec.Enabled == 1 {
			enabledSchedules++
		}
	}

	pending, err := s.jobs.ListPendingInteractions()
	if err != nil {
		return statsResp{}, &statsErr{"list pending interactions failed", err.Error()}
	}
	escalationsPending := 0
	for _, it := range pending {
		if it.NeedsHuman != 1 {
			continue
		}
		if ps, ok, perr := jobProjects(s, it.JobID); perr == nil && ok && scopeAllowsProjects(scope, ps) {
			escalationsPending++
		}
	}

	return statsResp{
		Jobs:               statsJobs{Total: jobTotal, ByStatus: byStatus},
		Workflows:          statsWorkflows{Running: 0, Total: 0},
		Schedules:          statsSchedules{Total: totalSchedules, Enabled: enabledSchedules},
		Runners:            s.statsRunners(),
		Projects:           len(projects),
		EscalationsPending: escalationsPending,
		ServerTime:         nowMillis(),
		ServerTZOffsetSec:  serverTZOffsetSec(),
		Version:            s.build.DisplayVersion(),
		UptimeSec:          s.uptimeSec(),
	}, nil
}

// scopedProjectKeys lists the projects this server serves that the scope admits.
func (s *Server) scopedProjectKeys(scope func(project string) bool) []string {
	all := s.projects.List()
	out := make([]string, 0, len(all))
	for _, p := range all {
		if scope(p) {
			out = append(out, p)
		}
	}
	return out
}

// buildStatsGlobal is the unrestricted /v1/stats payload: every caller without a ceiling, and the
// shared `stats` snapshot frame.
func (s *Server) buildStatsGlobal() (statsResp, *statsErr) {
	// stats.slow: one WARN with the time of each store call when the whole build is slow.
	timer := util.NewPhaseTimer()
	defer timer.Report("stats.slow")
	byStatus, err := s.jobs.Meta().CountJobsByStatus()
	timer.Mark("count_jobs")
	if err != nil {
		return statsResp{}, &statsErr{"count jobs failed", err.Error()}
	}
	// JOB-11: `waiting_dir`（等在同一个目录锁上）对订阅者是"排队中"，与 queued 同组计数——
	// by_status 只报这个桶，不新增一个没人认识的键（详情/列表仍按真实状态过滤）。
	if waiting := byStatus[job.StatusWaitingDir]; waiting > 0 {
		byStatus[job.StatusQueued] += waiting
		delete(byStatus, job.StatusWaitingDir)
	}
	jobTotal := 0
	for _, n := range byStatus {
		jobTotal += n
	}

	schedules, err := s.jobs.Meta().ListSchedules("", false)
	timer.Mark("schedules")
	if err != nil {
		return statsResp{}, &statsErr{"list schedules failed", err.Error()}
	}
	enabledSchedules := 0
	for _, rec := range schedules {
		if rec.Enabled == 1 {
			enabledSchedules++
		}
	}

	pending, err := s.jobs.ListPendingInteractions()
	timer.Mark("pending")
	if err != nil {
		return statsResp{}, &statsErr{"list pending interactions failed", err.Error()}
	}
	escalationsPending := 0
	for _, it := range pending {
		if it.NeedsHuman == 1 {
			escalationsPending++
		}
	}

	dbStats, err := s.jobs.Meta().DBStats(statsDBBudget)
	timer.Mark("db")
	if err != nil {
		return statsResp{}, &statsErr{"read db stats failed", err.Error()}
	}
	sessStats, err := s.jobs.Meta().SessionStats(time.UnixMilli(nowMillis()).Unix())
	timer.Mark("sessions")
	if err != nil {
		return statsResp{}, &statsErr{"read session stats failed", err.Error()}
	}
	usageStats, err := s.jobs.Meta().UsageStats(time.UnixMilli(nowMillis()).Unix(), statsUsageWindows, statsUsageBudget)
	timer.Mark("usage")
	if err != nil {
		return statsResp{}, &statsErr{"read usage stats failed", err.Error()}
	}

	sessUsage, err := s.jobs.Meta().SessionUsageStats(time.UnixMilli(nowMillis()).Unix(), statsUsageWindows)
	timer.Mark("session_usage")
	if err != nil {
		return statsResp{}, &statsErr{"read session usage stats failed", err.Error()}
	}

	db := statsDBFromStore(dbStats)
	sess := statsSessionsFromStore(sessStats)
	globalUsage := statsUsageFromStore(usageStats)
	globalSessUsage := statsSessionUsageFromStore(sessUsage, s.priceFor)

	return statsResp{
		Jobs: statsJobs{
			Total:    jobTotal,
			ByStatus: byStatus,
		},
		// TODO: wire workflow counts when workflow.Engine exposes a cheap aggregate.
		Workflows:          statsWorkflows{Running: 0, Total: 0},
		Schedules:          statsSchedules{Total: len(schedules), Enabled: enabledSchedules},
		Runners:            s.statsRunners(),
		DB:                 &db,
		Sessions:           &sess,
		Usage:              &globalUsage,
		SessionUsage:       &globalSessUsage,
		EscalationsPending: escalationsPending,
		Projects:           len(s.projects.List()),
		ServerTime:         nowMillis(),
		ServerTZOffsetSec:  serverTZOffsetSec(),
		Version:            s.build.DisplayVersion(),
		UptimeSec:          s.uptimeSec(),
		// The self-check verdict is server-global, so a caller under a project ceiling does
		// not get it either (it takes buildStatsFor's scoped branch, which leaves it nil).
		HealthFailing: s.healthFailing(),
	}, nil
}

// serverTZOffsetSec is the server's current local UTC offset in seconds. It is
// computed per request (a DST switch changes it without a restart) and is what the
// CLI/web render timestamps with (bd h-aii-tnua) — the wire times themselves stay
// unix seconds.
func serverTZOffsetSec() int {
	_, off := time.Now().Zone()
	return off
}

// statsDBFromStore maps the store's db picture onto the wire shape (jobstore stays
// wire-free: the JSON keys live here, next to the rest of /v1/stats).
func statsDBFromStore(st jobstore.DBStats) statsDB {
	tables := st.Tables
	if tables == nil {
		tables = map[string]int64{}
	}
	return statsDB{
		Path:         st.Path,
		SizeBytes:    st.SizeBytes,
		WALSizeBytes: st.WALSizeBytes,
		PageSize:     st.PageSize,
		PageCount:    st.PageCount,
		Tables:       tables,
		Partial:      st.Partial,
	}
}

// statsUsageFromStore maps the store's usage aggregate onto the wire shape. A
// window the store did not compute stays absent (Partial says why) and an agent with
// no entry in a window is simply absent from by_agent — the card renders both as
// "no data" rather than as zeros.
func statsUsageFromStore(st jobstore.UsageStats) statsUsage {
	windows := make(map[string]statsUsageWindow, len(st.Windows))
	for label, w := range st.Windows {
		byAgent := make(map[string]statsUsageAgent, len(w.ByAgent))
		for agent, a := range w.ByAgent {
			byAgent[agent] = usageAgentToWire(a)
		}
		windows[label] = statsUsageWindow{ByAgent: byAgent, Total: usageAgentToWire(w.Total)}
	}
	return statsUsage{Windows: windows, Partial: st.Partial}
}

// usageAgentToWire flattens one agent's tally onto the wire struct.
func usageAgentToWire(a jobstore.UsageAgent) statsUsageAgent {
	return statsUsageAgent{
		Jobs:         a.Jobs,
		TotalTokens:  a.TotalTokens,
		InputTokens:  a.InputTokens,
		OutputTokens: a.OutputTokens,
		CostUSD:      a.CostUSD,
	}
}

func statsSessionsFromStore(st jobstore.SessionStats) statsSessions {
	byState := st.ByState
	if byState == nil {
		byState = map[string]int{}
	}
	byMode := st.ByRelayMode
	if byMode == nil {
		byMode = map[string]int{}
	}
	return statsSessions{
		Total:        st.Total,
		ByState:      byState,
		ByRelayMode:  byMode,
		WaitingTurns: st.WaitingTurns,
		SeenWithin1h: st.SeenWithin1h,
	}
}

func (s *Server) uptimeSec() int64 {
	if s.startedAt.IsZero() {
		return 0
	}
	sec := time.UnixMilli(nowMillis()).Sub(s.startedAt).Seconds()
	if sec < 0 {
		return 0
	}
	return int64(sec)
}

func (s *Server) statsRunners() statsRunners {
	workers := s.workerConfigs()
	out := statsRunners{WorkersTotal: len(workers)}
	if s.workers != nil {
		for id := range workers {
			if ws, ok := s.workers.WorkerStatus(id); ok && ws.Connected {
				out.WorkersConnected++
			}
		}
	}

	probes := s.probeIndex()
	for name, rc := range s.runners {
		if rc.Type != runnerTypePeerHTTP {
			continue
		}
		if pr, ok := probes[name]; ok && pr.Up {
			out.PeersUp++
		}
	}
	return out
}
