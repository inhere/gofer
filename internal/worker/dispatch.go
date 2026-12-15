package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/job"
	"github.com/inhere/gofer/internal/messenger"
	"github.com/inhere/gofer/internal/runner"
	"github.com/inhere/gofer/internal/store"
	"github.com/inhere/gofer/internal/util"
	"github.com/inhere/gofer/internal/wsproto"
)

// handleDispatch runs one dispatched job locally and bridges its log/result back
// to the hub keyed by the SERVER-side job_id (d.JobID). The worker's local job
// has its own id; only d.JobID is used on the wire.
//
// review #8: the worker re-validates with its OWN config via job.Service.Submit
// (project/agent allowlist + exec gate + SafeJoin). A local validation failure is
// reported back as result{failed} (no new frame type needed).
//
// sessionURL is the hub address this dispatch arrived on (recvLoop threads it,
// D-P2-7). An interactive dispatch derives its pty-connect URL from it (T5); the
// non-interactive path never reads it.
//
// Lifetime (RECOV-01). ctx is the PROCESS-scoped ctx of Run — threaded recvLoop ←
// runSession ← Run — and NOT the connection's: this goroutine already outlives the
// connection that dispatched it, keeps the local job running across a hub blip, and
// re-sends whatever it could not push while the socket was down. That is exactly the
// RECOV-01 requirement, and it is why no ctx change is needed here: a connection
// ends when recvLoop returns, never by cancelling this ctx. The goroutine ends when
// the job reaches its terminal Result (below) or when the process shuts down (ctx
// cancelled → the local job is cancelled and its terminal Result is attempted — or
// cached — as usual).
func (cl *Client) handleDispatch(ctx context.Context, sessionURL string, d wsproto.Dispatch) {
	startedAt := time.Now()
	// RECOV-01: this job is in the recovery table from the moment its dispatch exists
	// — BEFORE any early return — so a terminal Result nobody could receive is cached
	// and replayed, and the register frame never reports the job as gone while this
	// goroutine is still unwinding.
	cl.inflightCreate(d.JobID)
	slog.Info("worker.job_started", "event", "worker.job_started", "component", "worker", "worker_id", cl.workerID, "job_id", d.JobID)
	// stale pendingCancel cleanup (D-P2-9): whichever return path this dispatch
	// takes, ensure d.JobID does not linger in pendingCancel. The normal consume is
	// the inline take after putJobMapping below; this defer backstops the paths that
	// never map (fail-fast / Submit failure / a job this worker was never given).
	// It is idempotent — a no-op once the inline take already consumed the record.
	defer cl.takePendingCancel(d.JobID)
	if d.Messenger != nil {
		cl.handleMessengerDispatch(ctx, d)
		return
	}

	// fail-fast (D-P2-4): an interactive dispatch missing its relay credentials can
	// never be attached (the serve pty-connect endpoint strong-checks nonce +
	// pty_session_id). Do not start a bare, un-attachable pty — report failed.
	if d.Interactive && (d.RelayNonce == "" || d.PtySessionID == "") {
		slog.Warn("worker.job_rejected", "event", "worker.job_rejected", "component", "worker", "worker_id", cl.workerID, "job_id", d.JobID, "reason", "interactive dispatch missing relay credentials")
		cl.sendResult(ctx, d.JobID, wsproto.Result{
			JobID: d.JobID, Status: job.StatusFailed, ExitCode: -1,
			Error: "interactive dispatch missing relay credentials",
		})
		return
	}

	// gofer-l1kn: a project the last APPLIED policy rejected (its host_path maps to none
	// of this machine's roots) is not runnable here. The local config may still answer to
	// the same key — a POLICY worker injects its own built-in `default` over a rejected
	// `default` — which would fail the job below with a misleading agent/allowlist error,
	// so refuse it with the real reason first. A hub that knows the rejection already
	// refuses at submit time; this is the worker-side fallback for one that does not.
	if reason := cl.rejectedReason(d.ProjectKey); reason != "" {
		errText := i18n.T(i18n.Default, "job.errors.project_rejected_here", map[string]any{
			"project": d.ProjectKey, "reason": reason,
		})
		slog.Warn("worker.job_rejected", "event", "worker.job_rejected", "component", "worker", "worker_id", cl.workerID, "job_id", d.JobID, "reason", errText)
		cl.sendResult(ctx, d.JobID, wsproto.Result{
			JobID: d.JobID, Status: job.StatusFailed, ExitCode: -1, Error: errText,
		})
		return
	}

	res, err := cl.jobs.Submit(job.JobRequest{
		ProjectKey:   d.ProjectKey,
		Agent:        d.Agent,
		Runner:       builtinLocalRunner, // always local on the worker
		Prompt:       d.Prompt,
		AgentArgs:    d.AgentArgs,
		ReadDirs:     d.ReadDirs,
		Model:        d.Model,
		FromSession:  d.FromSession,
		Budget:       dispatchBudget(d.Budget), // N2 §B: meter exactly the ceiling the hub decided
		BudgetFixed:  true,                     // ... without layering this machine's own defaults
		SystemPrompt: d.SystemPrompt,
		Cmd:          d.Cmd,
		Cwd:          d.Cwd,
		// WT-01: the worktree is created HERE (the worker owns the checkout) by the
		// shared job.Service. An old hub never sets these → byte-identical to before.
		Worktree:       d.Worktree,
		WorktreeBase:   d.WorktreeBase,
		WorktreeName:   d.WorktreeName,
		WorktreeBranch: d.WorktreeBranch,
		// `ref:` (design 一·3): the temporary checkout is created on THIS machine by the
		// shared job.Service — it fetches the commit first when the checkout lacks it.
		Ref:            d.Ref,
		TimeoutSec:     d.TimeoutSec,
		Session:        d.Session,
		IdleTimeoutSec: d.IdleTimeoutSec,
		MaxSessionSec:  d.MaxSessionSec,
		EnvDenyExtra:   d.EnvDenyExtra,
		// T5 projection: carry the interactive flag + initial window so the worker's
		// own job.Service picks its pty runner (Interactive && !remote). Zero-valued
		// for a non-interactive dispatch → byte-for-byte the existing path (G023).
		Interactive:       d.Interactive,
		Cols:              d.Cols,
		Rows:              d.Rows,
		ResumeSourceAgent: d.ResumeSourceAgent,
		// Session relay §9.1 B: the pty started here, so the hub's priming text and
		// the quiet window it resolved come from the dispatch — the worker does not
		// re-derive them from its own config. Both are empty on a pre-v7 hub's frame.
		InitialInput:        d.InitialInput,
		InitialInputQuietMs: d.InitialInputQuietMs,
		Stdin:               cl.deliveryStdin(d),
		// ACP-01 S2: a continuation's session + lineage (both empty on a plain
		// dispatch, and both absent entirely from a pre-S2 hub's frame). ResumedFrom
		// is what makes SessionID a session/load rather than a plain binding.
		SessionID:         d.SessionID,
		ResumedFrom:       d.ResumedFrom,
		AutoResumeAttempt: d.AutoResumeAttempt,
		// bd h-aii-0ql3: the worker's own job.Service re-validates read_only against
		// ITS agent config, so a worker whose agent has no read-only mode fails the job
		// with an error the hub can show instead of running it writable.
		ReadOnly: d.ReadOnly,
		// The worker's own Submit applies the tier to ITS approval gate (effectiveApproval).
		PermissionTier: d.PermissionTier,
		// Hosted: a persistent session with no idle or max limit (protocol v32); without it
		// this machine's Submit would add its own idle default.
		Hosted: d.Hosted,
		// AllowDetach: this machine's local runner leaves the job's processes running
		// when it ends (protocol v34).
		AllowDetach: d.AllowDetach,
		// CFG-16: the caller's --no-rules. RulesResolved below already keeps this
		// machine from injecting rules; NoRules is what keeps it from listing its own
		// declared tools, the one section the worker renders itself.
		NoRules: d.NoRules,
		// SUP-01 C: the todo belongs to the HUB (plan todos are hub-managed), so the
		// worker's row only displays it — TodoForeign keeps Submit from resolving it
		// against this store, where it does not exist, or linking an outcome it does
		// not own.
		TodoID:      d.TodoID,
		TodoForeign: d.TodoID != "",
		// SUP-01 P2: the verify step runs HERE, in this machine's checkout (the hub has
		// none), and its structured result goes back on the Outcome frame. The worker's
		// own admission re-checks allow_exec with ITS project config.
		Verify:           d.Verify,
		VerifyTimeoutSec: d.VerifyTimeoutSec,
		// XFER-01 X2: the file steps are this machine's to carry out (its cwd is the one
		// they act on). The uploads are placed before the agent starts; the collect globs
		// are matched after the job — and this machine REPORTS what it matched, because
		// the hub owns the result dir and pulls the bytes back itself.
		Uploads: xferUploadsFromWire(d.Uploads),
		Collect: d.Collect,
		// JOB-10: the hub RESOLVED the skill binding (the union of its own four levels)
		// and the files arrive as the uploads above. SkillsResolved says this list is
		// FINAL: the worker mounts exactly these and never re-unions ITS config's
		// bindings, which may name skills this job was never meant to carry. The names
		// are also what THIS machine renders into the running prompt, with its own
		// result dir as the path (决策 1, 2026-09-23). Empty for a peer the hub could not
		// hand the files to — then there is nothing to mount and nothing to list.
		Skills:         d.Skills,
		SkillsResolved: true,
		// MCP-06: the hub resolved the MCP binding; this side injects it with its own
		// agent definition and reads the secret values from its own environment.
		MCP:         job.MCPNamesFromWire(d.MCP),
		MCPSpecs:    job.MCPSpecsFromWire(d.MCP),
		MCPResolved: true,
		// JOB-06①: the hub rendered its rule-library part into Prompt and sent those refs + the
		// cap on the dispatch; this machine must nonetheless read its OWN checkout's
		// `.gofer/RULES.md` and tracker prime (v35) when RulesProjectPending is set, merging
		// them into that section. RulesResolved stays true so the prompt sections the hub
		// already appended are not added a second time; the pending flag is what makes
		// resolveRules take the executor-local branch before skipping.
		RulesResolved:       true,
		RulesProjectPending: d.RulesProjectPending,
		RulesBase:           job.RuleRefsFromWire(d.Rules),
		RulesMaxBytes:       d.RulesMaxBytes,
		// JOB-11 / AUTO-05: the hub decided whether this job holds the exclusive lock of
		// its (worker-local) working directory and after how long silence kills it, so
		// apply that decision here — the worker's own server.dir_lock / stall defaults
		// must not override what the submitting side already resolved. nil (an old hub)
		// leaves the worker to resolve them from ITS config, which is the pre-P1 reading.
		ExclusiveDir:    d.ExclusiveDir,
		StallTimeoutSec: d.StallTimeoutSec,
		// JOB-11 (F12): the directory-lock wait cap the hub resolved travels with the
		// dispatch, so the worker fails a too-long queue with the hub's policy.
		DirWaitMaxSec: d.DirWaitMaxSec,
		KeepDirLock:   d.KeepDirLock,
		LockWaitSec:   d.DirWaitMaxSec,
		// GATE-01 S3: 人工验收 is decided by the HUB (the design's "验收判定只在 hub
		// 做"), so a dispatched job's LOCAL row must finish normally — its status is
		// what the Result frame reports and what the log-tail loop waits on, and a
		// local needs_review row would stall the dispatch (no terminal Result ever
		// reaches the hub). ReviewFixed makes the worker's own project
		// require_review default inapplicable to work it merely executes.
		ReviewFixed: true,
		// SEC-01: the job's own credential, minted by the HUB and carried on the dispatch
		// frame. CredentialExternal says "do not mint one here": this process has no
		// authority over a job id that lives in the hub's store, and a second credential
		// for the same job would be one nobody can revoke. A pre-v11 hub sends no token,
		// so both fields are empty and the job simply runs without one.
		JobToken:           d.JobToken,
		CredentialExternal: true,
		// The credential is the HUB job's: GOFER_JOB_ID (and the gofer MCP's job id) must be
		// the hub's id, not this worker's local one.
		CredentialJobID: d.JobID,
		// SEC-01: which hub to call back on. The dispatch arrived on this connection, so
		// its URL is the only address guaranteed to be reachable from here; the worker's
		// own config server.addr would point at itself.
		//
		// CFG-16: GOFER_WORKER_ID tells the job (scripts, the agent) which worker it runs
		// on; Submit also reads it to name this worker in the tools section.
		//
		// design 一·4: the job's OWN env (a workflow step / fan env, v26) layers UNDER
		// these — util.EnvWith keeps gofer's own keys on top, so a step env can add
		// variables (GOOS, a project switch) but never redirect this job's server address
		// or rename the worker it runs on (G042).
		Env: util.EnvWith(d.Env, map[string]string{
			job.EnvServerAddr: workerServerAddrString(sessionURL),
			job.EnvWorkerID:   cl.workerID,
		}),
	})
	if err != nil {
		slog.Warn("worker.job_rejected", "event", "worker.job_rejected", "component", "worker", "worker_id", cl.workerID, "job_id", d.JobID, "reason", err.Error())
		cl.sendResult(ctx, d.JobID, wsproto.Result{
			JobID: d.JobID, Status: job.StatusFailed, ExitCode: -1, Error: err.Error(),
		})
		return
	}

	localID := res.ID
	cl.inflightSetLocal(d.JobID, localID)
	// Test seam (nil in production): the window between "the local job exists" and
	// "the hub id resolves to it" is exactly where an inbound cancel frame has no
	// mapping to follow (F3, bd h-aii-tcpm).
	if cl.beforeMapFn != nil {
		cl.beforeMapFn(d.JobID, localID)
	}
	// Register the hub→local id mapping so an inbound cancel/answer frame (keyed by
	// the hub id d.JobID) reaches this local job; drop it when the dispatch ends.
	cl.putJobMapping(d.JobID, localID)
	defer cl.dropJobMapping(d.JobID)
	// The helper goroutines below call into cl.jobs (and through it the local job
	// store), so they are part of this dispatch: they are stopped and joined before it
	// returns. Otherwise a helper still inside the job service outlived the dispatch,
	// WaitIdle reported the client idle, and the store could be closed (and its files
	// removed) under it — a stray sqlite connection reopening the db's -wal/-shm.
	dispatchDone := make(chan struct{})
	helperCtx, stopHelpers := context.WithCancel(ctx)
	var helpers sync.WaitGroup
	defer func() {
		stopHelpers()
		close(dispatchDone)
		helpers.Wait()
	}()
	helpers.Add(1)
	go func() {
		defer helpers.Done()
		select {
		case <-ctx.Done():
			_ = cl.jobs.Cancel(localID)
		case <-dispatchDone:
		}
	}()

	// D-P2-9: a cancel frame that arrived BEFORE the mapping existed was parked in
	// pendingCancel; now that the local job is submitted+mapped, honour it at once
	// (covers non-interactive dispatches too).
	if cl.takePendingCancel(d.JobID) {
		_ = cl.jobs.Cancel(localID)
	}

	// G1: report the rendered command as soon as the local job computes it
	// (execute() sets it at StatusRunning). The full Outcome only ships at
	// completion (below); without this, a HOST-side timeout — which finalises the
	// job before the worker's terminal Outcome arrives — records no rendered
	// command. Best-effort, bounded, never blocks the dispatch; it stops when the
	// dispatch ends (the final Outcome below carries the command anyway).
	helpers.Add(1)
	go func() {
		defer helpers.Done()
		cl.reportRenderedCommandEarly(helperCtx, d.JobID, localID)
	}()

	// interactive: dial the SECOND, pty-dedicated ws and pump bytes both ways once
	// the local pty session has started (the PtyRunner observer hands it to us via
	// waitSession). pumpDone is joined below, before the terminal Result, so the
	// serve relay has drained + closed (recordLoop EOF) first. A nil session (job
	// ended before its pty started / ctx torn down) skips the pump.
	var pumpDone <-chan struct{}
	if d.Interactive {
		if sess := cl.waitSession(ctx, localID); sess != nil {
			pumpDone = cl.pumpPtyFn(ctx, sessionURL, localID, d.JobID, d.PtySessionID, d.RelayNonce, sess)
		}
	}

	// Stream local log output back to the hub until the job is terminal, then send
	// the authoritative result. It also bridges the local job's pending interactions
	// up to the hub as interaction{open} frames (P2). For an interactive pty job the
	// log tail is empty and pumpInteractions a no-op — it is kept only for uniform
	// terminal detection; the pty bytes flow over the pump ws, not the log frames.
	cl.streamLocalJob(ctx, localID, res.ResultDir, d.JobID)

	final, ok := cl.jobs.Wait(localID)
	if !ok {
		slog.Info("worker.job_finished", "event", "worker.job_finished", "component", "worker", "worker_id", cl.workerID, "job_id", d.JobID, "status", job.StatusFailed, "exit_code", -1, "duration_ms", time.Since(startedAt).Milliseconds())
		if pumpDone != nil {
			<-pumpDone
		}
		cl.sendResult(ctx, d.JobID, wsproto.Result{
			JobID: d.JobID, Status: job.StatusFailed, ExitCode: -1, Error: "local job not found",
		})
		return
	}

	// Join the pump before the terminal Result: the worker has drained the pty and
	// closed the pump ws (→ serve recordLoop EOF) so the host's Done() can fire and
	// the browser sees the tail bytes before the job finishes (D-P2-2 / D-P2-6).
	if pumpDone != nil {
		<-pumpDone
	}

	// 产出与审计回传(P4)：本地 job 已由共享 job.Service 在终态 captureOutcomes 采集
	// (渲染命令/result.json/diff/产物清单, P1–P3)。把清单+小结果经 Outcome 帧回传
	// host（大产物文件留 worker 侧, 不进帧 — D6），在 Result 帧之前发出，保证 host
	// 端读循环先 OnOutcome 再 Finish。仅在有产出时发，旧 worker 不发 = host 端为空。
	var outcome *wsproto.Outcome
	if o, send := outcomeFrame(d.JobID, final); send {
		outcome = &o
	}

	// Outcome then Result; an Outcome that cannot go out parks both for replay (v30).
	cl.sendTerminal(ctx, d.JobID, outcome, wsproto.Result{
		JobID:     d.JobID,
		Status:    final.Status,
		ExitCode:  final.ExitCode,
		Error:     final.Error,
		StartedAt: final.StartedAt,
	})
	slog.Info("worker.job_finished", "event", "worker.job_finished", "component", "worker", "worker_id", cl.workerID, "job_id", d.JobID, "status", final.Status, "exit_code", final.ExitCode, "duration_ms", time.Since(startedAt).Milliseconds())
}

// handleMessengerDispatch is the v14 worker path. It deliberately bypasses the
// local job service: the resident process is the job's execution unit and the
// hub job receives a normal log/result pair. A v13 worker never enters this
// branch because it ignores Dispatch.Messenger and executes Cmd instead.
func (cl *Client) handleMessengerDispatch(ctx context.Context, d wsproto.Dispatch) {
	if d.Messenger.IdleSec > 0 {
		cl.residentMessenger.SetIdle(time.Duration(d.Messenger.IdleSec) * time.Second)
	}
	callCtx := ctx
	var cancel context.CancelFunc
	if d.Messenger.TimeoutSec > 0 {
		callCtx, cancel = context.WithTimeout(ctx, time.Duration(d.Messenger.TimeoutSec)*time.Second)
		defer cancel()
	}
	var output string
	var err error
	if d.Messenger.Op == "list_agents" {
		// v16: the raw ListAgents text goes back as the job's stdout; the hub parses it.
		var list messenger.AgentList
		list, err = cl.residentMessenger.ListAgents(callCtx, d.Runner, d.Messenger.Cwd, d.Messenger.Command)
		output = list.RawOutput
	} else {
		var res messenger.SendResult
		res, err = cl.residentMessenger.Send(callCtx, d.Runner, d.Messenger.Cwd, d.Messenger.SessionName, d.Messenger.Command)
		// The host judges a one-shot job on its receipt, so a resident dispatch reports
		// the canonical one: "sent", or a single-line `send failed: <reason>`. A failed
		// tool call keeps the job done/0 — the host reads stdout, not the exit code, and
		// a tool failure is a result value, not a process failure.
		output = res.Receipt()
	}
	if err == nil && strings.TrimSpace(output) != "" {
		_ = cl.writeFrame(ctx, wsproto.TypeLog, d.JobID, wsproto.Log{JobID: d.JobID, Stream: "stdout", Seq: 1, Text: output})
	}
	result := wsproto.Result{JobID: d.JobID, Status: job.StatusDone, ExitCode: 0}
	if err != nil {
		result.Status = job.StatusFailed
		result.ExitCode = -1
		result.Error = err.Error()
		if errors.Is(callCtx.Err(), context.DeadlineExceeded) {
			result.Status = job.StatusTimeout
		}
		// The failure only travels back on the Result frame; log it here too, or a
		// dispatch that never ran has no trace on the worker side.
		slog.Warn("worker.job_finished", "event", "worker.job_finished", "component", "worker",
			"worker_id", cl.workerID, "job_id", d.JobID, "status", result.Status, "exit_code", result.ExitCode, "error", result.Error)
	}
	_ = cl.sendResult(ctx, d.JobID, result)
}

func workerServerAddrString(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	return workerServerAddr(u)
}

func workerServerAddr(u *url.URL) string {
	if u == nil || u.Host == "" {
		return ""
	}
	scheme := "http"
	if strings.EqualFold(u.Scheme, "wss") {
		scheme = "https"
	}
	return scheme + "://" + u.Host
}

// outcomeFrame builds the P4 Outcome frame from the worker's local terminal
// JobResult (产出已由共享 job.Service 在终态 captureOutcomes 落到该 JobResult)。它
// 只回清单+小结果: rendered_command / result.json / diff摘要 / 产物清单元数据
// (ArtifactsJSON 是已序列化的 []ArtifactItem JSON, 原样塞 raw)。send=false 表示无
// 任何产出 → 不发帧 (host 端 outcome 为空)。大产物文件本身留 worker 侧 (D6)。
func outcomeFrame(remoteJobID string, final job.JobResult) (wsproto.Outcome, bool) {
	o := wsproto.Outcome{
		JobID:            remoteJobID,
		RenderedCommand:  final.RenderedCommand,
		ResultJSON:       final.ResultJSON,
		DiffSummary:      final.DiffSummary,
		UncommittedFiles: final.UncommittedFiles,
		UncommittedCount: final.UncommittedCount,
		// worker 侧共享 job.Service 已在终态 captureOutcomes 把 session_id 填进本地
		// JobResult（claude 注入 / codex 捕获, P1）；随 Outcome 帧回传 host (P3)。
		SessionID: final.SessionID,
		// v32: why the worker's session ended (idle_timeout, ...), so the host row says so too.
		SessionEndReason: final.SessionEndReason,
		// WT-01：worker 侧 worktree 位置/分支/基线/终态分支状态，随产出回传 host，
		// 让 host 行也能显示交付物分支（路径是那台 worker 机器上的）。
		WorktreePath:    final.WorktreePath,
		WorktreeBranch:  final.WorktreeBranch,
		WorktreeBaseSHA: final.WorktreeBaseSHA,
		WorktreeHeadSHA: final.WorktreeHeadSHA,
		CommitsAhead:    final.CommitsAhead,
		// SUP-01 C：提交采集在 worker 的 checkout 上做的（host 没有那棵树），随产出回传。
		BaseSHA: final.BaseSHA,
		Commits: commitsToFrame(final.Commits),
		// SUP-01 P2：验证步骤在 worker 本机跑（校验的是它那棵树），结构化结果随产出回传
		// host —— host 不会重跑（那会校验一棵 job 从未碰过的树）。
		Verify: verifyToFrame(final.Verify),
		// SUP-01 E：用量/成本由 worker 本机采集（agent 的账在那台机的日志流/stderr 尾部），
		// 随产出回传 host，host 行与 host 侧 stats 才有远端 job 的用量。
		Usage: usageToFrame(final.Usage),
		// XFER-01 X2：文件步骤在这台机器上跑（上传落它的 cwd、collect 匹配它的 cwd），
		// 摘要随产出回传 host；host 据此落 xfer_json 并把 collect 到的文件拉回去。
		Xfer: xferToFrame(final.Xfer),
		// v35: the rules this worker ACTUALLY injected (hub library + its own project
		// file / tracker prime); the hub replaces the job row's library-only list with it.
		Rules: job.RuleRefsToWire(final.Rules),
	}
	if final.ArtifactsJSON != "" {
		o.Artifacts = json.RawMessage(final.ArtifactsJSON)
	}
	send := o.RenderedCommand != "" || o.ResultJSON != "" || o.DiffSummary != "" || o.UncommittedCount > 0 || len(o.Artifacts) > 0 ||
		o.SessionID != "" || o.WorktreePath != "" || o.BaseSHA != "" || len(o.Commits) > 0 || o.Verify != nil ||
		o.Usage != nil || len(o.Xfer) > 0 || o.SessionEndReason != "" || len(o.Rules) > 0
	return o, send
}

// xferToFrame marshals the worker's file-transfer summary for the wire. Nil (the job
// carried no files) yields nil, so the frame never grows an empty summary.
func xferToFrame(x *job.XferSummary) json.RawMessage {
	if x == nil {
		return nil
	}
	b, err := json.Marshal(x)
	if err != nil {
		return nil
	}
	return b
}

// xferUploadsFromWire projects the wire upload specs onto the job request's own type
// (wsproto stays a leaf; the worker's local job service owns the request). Base is
// copied verbatim: it is what tells this machine's materializer that a skill belongs
// in the job's OWN result dir rather than its cwd (JOB-10). A pre-v10 hub never sends
// a base-carrying upload, so the zero value keeps the pre-JOB-10 cwd reading.
func xferUploadsFromWire(in []wsproto.XferUpload) []job.UploadSpec {
	if len(in) == 0 {
		return nil
	}
	out := make([]job.UploadSpec, 0, len(in))
	for _, u := range in {
		out = append(out, job.UploadSpec{XferID: u.XferID, Dest: u.Dest, Base: u.Base})
	}
	return out
}

// verifyToFrame copies the local job's verify result onto the wire type (wsproto
// stays a leaf and defines its own VerifyResult).
func verifyToFrame(v *job.VerifyResult) *wsproto.VerifyResult {
	if v == nil {
		return nil
	}
	return &wsproto.VerifyResult{
		Command:    v.Command,
		Status:     v.Status,
		ExitCode:   v.ExitCode,
		DurationMs: v.DurationMs,
		Reason:     v.Reason,
	}
}

// commitsToFrame copies the local job's captured commit list onto the wire type
// (wsproto stays a leaf and defines its own Commit).
func commitsToFrame(in []job.Commit) []wsproto.Commit {
	if len(in) == 0 {
		return nil
	}
	out := make([]wsproto.Commit, 0, len(in))
	for _, c := range in {
		out = append(out, wsproto.Commit{SHA: c.SHA, Subject: c.Subject})
	}
	return out
}

// usageToFrame copies the local job's captured usage onto the wire type (wsproto
// stays a leaf and defines its own Usage).
func usageToFrame(u *job.Usage) *wsproto.Usage {
	if u == nil {
		return nil
	}
	return &wsproto.Usage{
		InputTokens:      u.InputTokens,
		OutputTokens:     u.OutputTokens,
		CacheReadTokens:  u.CacheReadTokens,
		CacheWriteTokens: u.CacheWriteTokens,
		TotalTokens:      u.TotalTokens,
		CostUSD:          u.CostUSD,
		Source:           u.Source,
	}
}

// reportRenderedCommandEarly sends a rendered-command-only Outcome frame as soon as
// the local job has computed its argv (execute() sets RenderedCommand at
// StatusRunning), so a host-side timeout/cancel still records WHAT ran (G1). The
// hub sink stashes the latest Outcome (last wins): the final completion Outcome —
// carrying result.json/diff/artifacts/session_id too — overwrites this on a clean
// finish, so this early frame only takes effect when the job never completes
// cleanly. Best-effort: a bounded poll and a single frame; it never blocks the
// dispatch and gives up quietly if the command stays unrendered (e.g. the job died
// before running).
func (cl *Client) reportRenderedCommandEarly(ctx context.Context, remoteJobID, localID string) {
	deadline := time.NewTimer(15 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		if snap, ok := cl.jobs.Get(localID); ok && snap.RenderedCommand != "" {
			_ = cl.writeFrame(ctx, wsproto.TypeOutcome, remoteJobID, wsproto.Outcome{
				JobID:           remoteJobID,
				RenderedCommand: snap.RenderedCommand,
			})
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-deadline.C:
			return
		case <-tick.C:
		}
	}
}

// streamLocalJob tails the local job's stdout.log / stderr.log incrementally and
// pushes the new bytes as log frames to the hub, until the local job reaches a
// terminal state (a final drain follows). It is a mini in-process log consumer
// (no HTTP): it reads the files directly under <base>/<localID>/. seq is
// monotonic per (worker job, stream).
//
// RECOV-01: this loop is the worker's outage buffer. It runs for the JOB's lifetime
// (it returns only on a terminal local job or process shutdown), so a hub blip
// neither stops it nor loses bytes: the read offsets live on the job's in-flight
// entry (not in a local variable), advance ONLY after a writeFrame actually
// succeeded, and the hub's resume ack can rewind them — a dropped chunk is therefore
// re-sent verbatim after the reconnect, and a chunk the hub already has is not sent
// twice.
func (cl *Client) streamLocalJob(ctx context.Context, localID, resultDir, remoteJobID string) {
	base := filepath.Dir(resultDir)
	stdoutPath := filepath.Join(base, localID, store.StdoutFile)
	stderrPath := filepath.Join(base, localID, store.StderrFile)
	acpPath := runner.ACPArtifactPath(filepath.Join(base, localID))
	cl.inflightSetLogDir(remoteJobID, filepath.Join(base, localID))

	// seenStatus dedupes interaction frames: it remembers the last status pushed
	// per interaction id, so a re-poll only emits a frame on a status change (same
	// open/answered/cancelled vocabulary the SSE pumpInteractions uses).
	seenStatus := map[string]string{}
	startedSent := false
	// A whole turn can run between two ticks (awaiting → running → awaiting), so a
	// report is due when the status OR the turn changed.
	lastSessionStatus, lastSessionTurn, lastSessionImages := "", -1, false
	lastSessionNeeds := false
	// lastSessionEpoch is the connection the last session Status frame went out on.
	// It belongs to the "already reported" state because that frame is per-CONNECTION
	// state: the hub dedupes session statuses per connection (workerConn.sessionStatusSeen),
	// i.e. it expects the worker to announce it again on a new one. Without the epoch a
	// status written into a connection that was already dying (writeFrame returns nil,
	// the frame lands nowhere) counted as delivered and was never re-sent, so the host
	// job's turn/session status stayed stale until the status happened to change
	// (gofer-pcbc: the macOS CI flake of TestDispatchOutlivesConnection).
	var lastSessionEpoch uint64

	pump := func() {
		for _, ent := range []struct {
			stream string
			path   string
		}{
			{string(store.StreamStdout), stdoutPath},
			{string(store.StreamStderr), stderrPath},
		} {
			// The offset comes from the shared in-flight entry: the resume ack may have
			// rewound it since the last tick, and this read must pick that up.
			chunk, next := tailFrom(ent.path, cl.inflightOffset(remoteJobID, ent.stream))
			if len(chunk) == 0 {
				continue
			}
			seq := cl.inflightSeq(remoteJobID) + 1
			if err := cl.writeFrame(ctx, wsproto.TypeLog, remoteJobID, wsproto.Log{
				JobID: remoteJobID, Stream: ent.stream, Seq: int(seq), Text: string(chunk),
			}); err != nil {
				// Do NOT advance: the same chunk is retried (with the same seq+offset
				// relationship) on the next tick, which is what makes a blip lossless.
				continue
			}
			cl.inflightCommit(remoteJobID, ent.stream, next, seq)
		}
		cl.pumpACPMirror(ctx, acpPath, remoteJobID)
		cl.pumpInteractions(ctx, localID, remoteJobID, seenStatus)
	}

	ticker := time.NewTicker(cl.pollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			pump() // best-effort final drain
			return
		case <-ticker.C:
			pump()
			cur, ok := cl.jobs.Get(localID)
			if ok {
				// Keep the recovery table's view of the job current: the register frame
				// reports it, and the hub decides resume-vs-wait-for-Result on it.
				cl.inflightSetStatus(remoteJobID, cur.Status)
				if cur.Session {
					needsReply := false
					if nr, ok := cl.jobs.(interface{ AwaitingNeedsReply(string) bool }); ok {
						needsReply = nr.AwaitingNeedsReply(localID)
					}
					cl.inflightSetSession(remoteJobID, cur.TurnNo, cur.Status, cur.SessionImages, needsReply)
					cl.inflightSetReloadable(remoteJobID, cl.sessionReloadable(cur))
					if cur.Status != lastSessionStatus || cur.TurnNo != lastSessionTurn ||
						cur.SessionImages != lastSessionImages || needsReply != lastSessionNeeds || cl.connEpochNow() != lastSessionEpoch {
						epoch, err := cl.writeFrameEpoch(ctx, wsproto.TypeStatus, remoteJobID, wsproto.Status{
							JobID: remoteJobID, Status: cur.Status, StartedAt: cur.StartedAt,
							TurnNo: cur.TurnNo, IdleDeadlineAt: cur.IdleDeadlineAt, SessionStatus: cur.Status,
							SessionID: cur.SessionID, SessionImages: cur.SessionImages, NeedsReply: needsReply,
						})
						if err == nil {
							lastSessionStatus, lastSessionTurn, lastSessionImages = cur.Status, cur.TurnNo, cur.SessionImages
							lastSessionNeeds = needsReply
							lastSessionEpoch = epoch
						}
					}
				}
				if cur.Status == job.StatusRunning && !startedSent {
					if err := cl.writeFrame(ctx, wsproto.TypeStatus, remoteJobID, wsproto.Status{JobID: remoteJobID, Status: "started", StartedAt: cur.StartedAt}); err == nil {
						startedSent = true
					}
				}
			}
			if !ok || job.IsTerminal(cur.Status) {
				pump() // drain the tail produced just before terminal
				return
			}
		}
	}
}

// maxACPMirrorFrameBytes bounds one "acp" log frame. It stays well under the hub's
// per-frame cap and WS read limit even after JSON escaping, so a burst of structured
// records never truncates a line or drops the connection. A var so tests can shrink it.
var maxACPMirrorFrameBytes = 256 << 10

// pumpACPMirror ships the new bytes of the local job's artifacts/acp.jsonl as "acp"
// log frames (protocol v22, gofer-e2x7), so the hub's /v1/jobs/{id}/acp/stream can
// follow a worker job like a local one. It only runs against a hub that speaks the
// stream (an older hub writes any non-stderr frame into stdout) and drains the file
// in bounded chunks; like the stdio tail, the offset advances only after a frame
// reached the wire, so a failed write is retried on the next tick.
func (cl *Client) pumpACPMirror(ctx context.Context, path, remoteJobID string) {
	if !wsproto.SupportsACPMirror(int(cl.serverProto.Load())) {
		return
	}
	for {
		off := cl.inflightOffset(remoteJobID, wsproto.LogStreamACP)
		chunk, next := acpMirrorChunk(path, off, maxACPMirrorFrameBytes)
		if len(chunk) == 0 {
			return
		}
		seq := cl.inflightSeq(remoteJobID) + 1
		if err := cl.writeFrame(ctx, wsproto.TypeLog, remoteJobID, wsproto.Log{
			JobID: remoteJobID, Stream: wsproto.LogStreamACP, Seq: int(seq), Text: string(chunk),
		}); err != nil {
			return
		}
		cl.inflightCommit(remoteJobID, wsproto.LogStreamACP, next, seq)
	}
}

// acpMirrorChunk reads at most limit bytes of path from offset and cuts them after
// the last complete line, so each frame carries whole JSONL records: a frame lost to
// a dropped connection then costs whole records, never a spliced half line. A single
// line longer than limit is sent in limit-sized pieces (the hub's append rejoins
// them); a trailing partial line waits for its newline.
func acpMirrorChunk(path string, offset int64, limit int) (chunk []byte, next int64) {
	f, err := os.Open(path)
	if err != nil {
		return nil, offset
	}
	defer f.Close()
	// Size the read from the file, not the budget: the tailer polls every running
	// job several times a second and most polls find nothing new.
	st, err := f.Stat()
	if err != nil || st.Size() <= offset {
		return nil, offset
	}
	want := min(int64(limit), st.Size()-offset)
	buf := make([]byte, want)
	n, err := f.ReadAt(buf, offset)
	if n == 0 || (err != nil && err != io.EOF) {
		return nil, offset
	}
	data := buf[:n]
	if cut := bytes.LastIndexByte(data, '\n'); cut >= 0 {
		data = data[:cut+1]
	} else if n < limit {
		return nil, offset
	}
	return data, offset + int64(len(data))
}

// sendResult delivers a job's terminal Result and keeps the recovery table
// consistent (RECOV-01), and it is the ONLY way a dispatch reports a Result:
//
//   - on success the in-flight entry is dropped — the hub owns the job from here on;
//   - on failure (the connection is down, or dropped exactly while the job was
//     finishing) the Result is CACHED on the entry and replayed by
//     replayJobState after the next successful register. The local job is
//     already terminal, so nothing needs recomputing — the hub just never heard it.
func (cl *Client) sendResult(ctx context.Context, remoteJobID string, res wsproto.Result) error {
	if err := cl.writeFrame(ctx, wsproto.TypeResult, remoteJobID, res); err != nil {
		cl.inflightCacheResult(remoteJobID, res)
		return err
	}
	cl.inflightDrop(remoteJobID)
	return nil
}

// pumpInteractions observes the local job's interactions and pushes a frame for
// each status change up to the hub (P2 worker→hub passthrough), mirroring the
// SSE pumpInteractions action vocabulary. A new pending interaction becomes an
// interaction{open}; an answered/cancelled transition is reported too (state
// cleanup, accepted-and-ignored by the hub bridge per P2 §3.1). The interaction
// id is the worker-LOCAL id, which the hub injects verbatim onto the host job, so
// the host answer maps back 1:1.
func (cl *Client) pumpInteractions(ctx context.Context, localID, remoteJobID string, seenStatus map[string]string) {
	its, err := cl.jobs.GetInteractions(localID)
	if err != nil {
		return
	}
	for _, it := range its {
		if seenStatus[it.ID] == it.Status {
			continue
		}
		var action string
		switch it.Status {
		case job.InteractionPending:
			action = "open"
		case job.InteractionAnswered:
			action = "answered"
		case job.InteractionCancelled:
			action = "cancelled"
		default:
			continue
		}
		body, mErr := json.Marshal(it)
		if mErr != nil {
			continue
		}
		if err := cl.writeFrame(ctx, wsproto.TypeInteraction, remoteJobID, wsproto.Interaction{
			JobID:       remoteJobID,
			Action:      action,
			Interaction: body,
		}); err != nil {
			// Do NOT latch the status: a frame that never reached the wire must be
			// retried on the next tick, exactly like the log frames above — otherwise an
			// interaction that opened while the connection was down is never announced
			// and the host would wait for an answer to a question it never saw.
			// (A repeat is accepted-and-ignored by the hub bridge, P2 §3.1.)
			continue
		}
		seenStatus[it.ID] = it.Status
	}
}

// tailFrom reads the bytes of path from byte offset, returning the new chunk and
// the next offset. A missing file (job not yet started) yields an empty chunk and
// the unchanged offset so the caller keeps polling. (Simplified vs. the SSE
// handler: the worker's local log files are append-only and not rotated under it.)
func tailFrom(path string, offset int64) (chunk []byte, next int64) {
	f, err := os.Open(path)
	if err != nil {
		return nil, offset
	}
	defer f.Close()
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return nil, offset
	}
	data, err := io.ReadAll(f)
	if err != nil || len(data) == 0 {
		return nil, offset
	}
	return data, offset + int64(len(data))
}

// mustRaw marshals payload to json.RawMessage; on error returns nil (the frame
// then carries an empty payload rather than panicking).
func mustRaw(payload any) json.RawMessage {
	b, err := json.Marshal(payload)
	if err != nil {
		return nil
	}
	return b
}

// dispatchBudget turns the wire budget back into the job request's (nil stays nil).
func dispatchBudget(b *wsproto.Budget) *job.Budget {
	if b == nil {
		return nil
	}
	return (&job.Budget{MaxTokens: b.MaxTokens, MaxCostUSD: b.MaxCostUSD, MaxTurns: b.MaxTurns, AgentTokens: b.AgentTokens, AgentCostUSD: b.AgentCostUSD}).Normalize()
}
