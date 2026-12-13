package commands

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gookit/gcli/v3"
	"github.com/gookit/goutil/errorx"

	"github.com/inhere/gofer/internal/agent"
	"github.com/inhere/gofer/internal/buildinfo"
	"github.com/inhere/gofer/internal/client"
	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/core"
	"github.com/inhere/gofer/internal/daemon"
	"github.com/inhere/gofer/internal/logx"
	"github.com/inhere/gofer/internal/project"
	ptyrunner "github.com/inhere/gofer/internal/runner/pty"
	"github.com/inhere/gofer/internal/servicemgr"
	"github.com/inhere/gofer/internal/updatecheck"
	"github.com/inhere/gofer/internal/worker"
	"github.com/inhere/gofer/internal/workerprovision"
	"github.com/inhere/gofer/internal/wsproto"
)

// workerExitErr is the process exit code used when the worker fails to start or
// run (mirrors serveExitErr).
const workerExitErr = 2

// workerOpts holds the worker command flags. The worker config (worker.yaml)
// has a DIFFERENT semantics from the gofer server config, so it uses its own
// --worker-config flag (no -c short name) and does NOT read the app-level
// global -c (config.InputCfgFile) — D-A1.
var workerOpts = struct {
	config string
	daemon bool
	// Upgrade handover plumbing (set only by an old worker process starting its
	// replacement, see worker.UpgradeDeps): the pid being replaced, the upgrade id the
	// new process registers with, and the marker file it writes once registered.
	upgradeFrom  int
	upgradeID    string
	upgradeReady string
}{}

// workerStopOpts holds `worker stop` flags. Its own --worker-config (separate
// from workerOpts so subcommand flag parsing stays isolated) lets `worker stop`
// resolve the default worker_id from worker.yaml when no <id> is given.
var workerStopOpts = struct {
	config string
}{}

// workerReloadOpts holds `worker reload` flags. It carries NO --worker-config: the
// reload is driven through the SERVER (the worker re-reads its own config file on
// its own host), so the only connection this command needs is the app -c/--config +
// --server/--token pair every other server-facing command uses.
var workerReloadOpts = struct {
	reason  string
	timeout int
	local   bool
}{}

// workerShowOpts holds `worker show` flags.
var workerShowOpts = struct {
	verbose bool
}{}

var workerUpgradeOpts struct {
	file         string
	source       string
	version      string
	force        bool
	noWait       bool
	drainTimeout int
	wait         int
}

// workerPIDFile / workerLogFile are the daemon-mode runtime files (c44),
// namespaced by worker id so multiple workers on one host never collide:
// <config-dir>/run/worker-<id>.{pid,log}.
func workerPIDFile(id string) string { return config.RuntimeFilePath("run", "worker-"+id+".pid") }
func workerLogFile(id string) string { return config.RuntimeFilePath("run", "worker-"+id+".log") }
func workerOutFile(id string) string { return config.RuntimeFilePath("run", "worker-"+id+".out.log") }

// NewWorkerCmd builds the `worker` command: load worker.yaml, build the local
// job service (the worker runs jobs locally with its OWN config), dial the hub,
// register and run the dispatch loop (ws-worker §4/§6).
// info carries the linker build metadata down to the worker client, which reports
// it to the hub on register (gofer_version node info).
func NewWorkerCmd(info buildinfo.Info) *gcli.Command {
	return &gcli.Command{
		Name:    "worker",
		Desc:    cliText("cli.worker.desc"),
		Aliases: []string{"w"},
		Config: func(c *gcli.Command) {
			c.StrOpt(&workerOpts.config, "worker-config", "", "", "path to the worker config file (default: <config-dir>/worker.yaml)")
			c.BoolOpt(&workerOpts.daemon, "daemon", "d", false, "run in background (detached); logs to <config-dir>/run/worker-<id>.log")
			// Hidden plumbing of `gofer worker upgrade`: the old process starts its replacement with these.
			c.IntOpt(&workerOpts.upgradeFrom, worker.FlagUpgradeFrom, "", 0, "(internal) pid of the worker process this one replaces after a remote upgrade")
			c.StrOpt(&workerOpts.upgradeID, worker.FlagUpgradeID, "", "", "(internal) remote upgrade id this process registers with")
			c.StrOpt(&workerOpts.upgradeReady, worker.FlagUpgradeReady, "", "", "(internal) readiness marker file written once registered after a remote upgrade")
		},
		Subs: []*gcli.Command{NewWorkerInitCmd(info), NewWorkerJoinCmd(info), NewWorkerAddCmd(), NewWorkerRemoveCmd(), NewWorkerListCmd(), NewWorkerShowCmd(), NewWorkerProjectsCmd(), NewWorkerDoctorCmd(info), NewWorkerStopCmd(), NewWorkerReloadCmd(), NewWorkerUpgradeCmd(), NewWorkerServiceCmd()},
		Func: func(c *gcli.Command, args []string) error {
			return runWorker(c, args, info)
		},
	}
}

var workerManageOpts struct {
	labels    gcli.Strings
	projects  gcli.Strings
	ssh       string
	wsl       string
	dryRun    bool
	binary    string
	binaryURL string
	wait      time.Duration
}

func NewWorkerAddCmd() *gcli.Command {
	return &gcli.Command{
		Name: "add", Desc: cliText("cli.worker.add.desc"),
		Config: func(c *gcli.Command) {
			bindConfigFlag(c)
			bindServerFlags(c)
			c.VarOpt(&workerManageOpts.labels, "labels", "", "worker label (repeatable)")
			c.VarOpt(&workerManageOpts.projects, "project", "", "project to allow (repeatable)")
			c.StrOpt(&workerManageOpts.ssh, "ssh", "", "", "remote SSH target user@host; provision and start the worker there")
			c.StrOpt(&workerManageOpts.wsl, "wsl", "", "", "WSL distribution to provision and start")
			c.BoolOpt(&workerManageOpts.dryRun, "dry-run", "", false, "print provisioning steps without connecting or changing the remote host")
			c.StrOpt(&workerManageOpts.binary, "binary", "", "", "local gofer binary to upload when remote download is unavailable")
			c.StrOpt(&workerManageOpts.binaryURL, "binary-url", "", "", "remote binary URL (optional release-source override)")
			c.DurationOpt(&workerManageOpts.wait, "wait", "", 30*time.Second, "time to wait for the worker to connect")
			c.AddArg("id", "worker id", true)
		},
		Func: runWorkerAdd,
	}
}

func runWorkerAdd(c *gcli.Command, _ []string) error {
	id := strings.TrimSpace(c.Arg("id").String())
	if err := config.CheckWorkerID(id); err != nil {
		return errorx.Failf(configExitErr, "%v", err)
	}
	if workerManageOpts.ssh != "" && workerManageOpts.wsl != "" {
		return errorx.Failf(configExitErr, "--ssh and --wsl are mutually exclusive")
	}
	if workerManageOpts.wsl != "" && runtime.GOOS != "windows" {
		return errorx.Failf(configExitErr, "--wsl is only supported when gofer is running on Windows")
	}
	remote := strings.TrimSpace(workerManageOpts.ssh) != "" || strings.TrimSpace(workerManageOpts.wsl) != ""
	if workerManageOpts.dryRun {
		if !remote {
			return errorx.Failf(configExitErr, "--dry-run requires --ssh or --wsl")
		}
		target := strings.TrimSpace(workerManageOpts.ssh)
		if target == "" {
			target = "wsl.exe -d " + strings.TrimSpace(workerManageOpts.wsl)
		}
		c.Printf("worker add %s (dry-run)\n1. probe: %s uname -sm (fallback: PowerShell)\n2. download gofer from the configured release source; fallback: scp matching binary to the remote host\n3. run: %s <gofer> worker init --server %s --id %s --token-stdin --yes (token via stdin)\n4. run: %s <gofer> worker --daemon\n5. poll GET /v1/workers/%s until connected\n", id, target, target, jobConnOpts.server, id, target, id)
		return nil
	}
	cli, err := newClient(config.InputCfgFile, jobConnOpts.server, jobConnOpts.token)
	if err != nil {
		return err
	}
	reg, err := cli.RegisterWorker(id, workerManageOpts.labels, workerManageOpts.projects)
	if err != nil {
		return err
	}
	if !remote {
		c.Printf("worker %s registered\nworker token (shown once): %s\nworker connect: %s\nnext: gofer worker init --server %s --id %s --token %s --yes\n", reg.WorkerID, reg.WorkerToken, reg.WorkerConnectURL, cli.BaseURL(), reg.WorkerID, reg.WorkerToken)
		return nil
	}
	if workerManageOpts.wait <= 0 {
		workerManageOpts.wait = 30 * time.Second
	}
	var resolveURL func(context.Context, string, string) (string, error)
	var resolveBinary func(context.Context, string, string) (string, error)
	var releaseDir string
	if workerManageOpts.binaryURL == "" && workerManageOpts.binary == "" {
		// config-into-db T7b: in a store deployment server.update (the release source the
		// remote worker binary is fetched from) lives in the database, so it comes from
		// GET /v1/config. An unreachable server is an ERROR rather than a silent
		// fall-back: the registration already succeeded and a wrong update source would
		// provision the worker with a binary from somewhere the operator did not choose.
		if err := resolveWorkerReleaseSource(&resolveURL, &resolveBinary, &releaseDir); err != nil {
			return errorx.Failf(configExitErr, "worker %s registered, but -- %v\nmanual recovery: gofer worker init --server %s --id %s --token-stdin --yes", id, err, cli.BaseURL(), id)
		}
		if releaseDir != "" {
			defer os.RemoveAll(releaseDir)
		}
	}
	exec := workerprovision.SystemExecutor{SSH: strings.TrimSpace(workerManageOpts.ssh), WSL: strings.TrimSpace(workerManageOpts.wsl)}
	result, err := workerprovision.Run(context.Background(), workerprovision.Options{ID: id, Server: cli.BaseURL(), Token: reg.WorkerToken, Binary: workerManageOpts.binary, BinaryURL: workerManageOpts.binaryURL, ResolveURL: resolveURL, ResolveBinary: resolveBinary, Executor: exec, Output: os.Stdout, Timeout: workerManageOpts.wait + 2*time.Minute})
	if err != nil {
		return errorx.Failf(configExitErr, "worker %s registered, but remote provisioning failed: %v\nmanual recovery: gofer worker init --server %s --id %s --token-stdin --yes", id, err, cli.BaseURL(), id)
	}
	deadline := time.Now().Add(workerManageOpts.wait)
	for {
		w, getErr := cli.GetWorker(id)
		if getErr == nil && w.Connected {
			c.Printf("worker %s connected (%s/%s)\n", id, result.OS, result.Arch)
			return nil
		}
		if time.Now().After(deadline) {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	return errorx.Failf(configExitErr, "worker %s was provisioned but did not connect within %s; run gofer worker show %s", id, workerManageOpts.wait, id)
}

// resolveWorkerReleaseSource sets up the release resolvers `worker add` fetches the
// remote binary with, drawn from server.update. config-into-db T7b: in a store
// deployment that block lives in the database, so the cleanest answer is the server's
// (GET /v1/config) and an unreachable one is an ERROR — the caller is provisioning a
// worker, and silently switching to another release source is not its call to make.
//
// *releaseDir receives the scratch download directory, which the caller removes.
func resolveWorkerReleaseSource(resolveURL, resolveBinary *func(context.Context, string, string) (string, error), releaseDir *string) error {
	cfg, _, loadErr := config.Load(config.InputCfgFile)
	if loadErr != nil {
		return nil // no config to read: the pre-store behaviour was "no resolvers either"
	}
	update := cfg.Server.Update
	if v, store, verr := storeConfigView(cfg); store {
		if verr != nil {
			return fmt.Errorf("read server.update from the store deployment: %w", verr)
		}
		update = config.UpdateConfig{
			Enabled:     &v.Server.Update.Enabled,
			Interval:    v.Server.Update.Interval,
			Repo:        v.Server.Update.Repo,
			LatestURL:   v.Server.Update.LatestURL,
			URLTemplate: v.Server.Update.URLTemplate,
		}
	}
	checker := updatecheck.New("", func() config.UpdateConfig { return update })
	dir, dirErr := os.MkdirTemp("", "gofer-worker-add-")
	if dirErr != nil {
		return nil // a scratch dir that cannot be made leaves the manual-fetch path
	}
	*releaseDir = dir
	*resolveURL = func(ctx context.Context, goos, goarch string) (string, error) {
		st := checker.Check(ctx)
		if st.Error != "" {
			return "", errors.New(st.Error)
		}
		a, assetErr := checker.AssetFor(goos, goarch)
		if assetErr != nil {
			return "", assetErr
		}
		if strings.HasSuffix(a.Name, ".zip") || strings.HasSuffix(a.Name, ".tar.gz") || strings.HasSuffix(a.Name, ".tgz") {
			return "", errors.New("release asset is an archive")
		}
		return a.URL, nil
	}
	*resolveBinary = func(ctx context.Context, goos, goarch string) (string, error) {
		st := checker.Check(ctx)
		if st.Error != "" {
			return "", errors.New(st.Error)
		}
		a, assetErr := checker.AssetFor(goos, goarch)
		if assetErr != nil {
			return "", assetErr
		}
		return checker.Download(ctx, a, dir)
	}
	return nil
}

func NewWorkerRemoveCmd() *gcli.Command {
	return &gcli.Command{
		Name: "remove", Desc: cliText("cli.worker.remove.desc"),
		Config: func(c *gcli.Command) {
			bindConfigFlag(c)
			bindServerFlags(c)
			c.AddArg("id", "worker id", true)
		},
		Func: runWorkerRemove,
	}
}

func runWorkerRemove(c *gcli.Command, _ []string) error {
	id := strings.TrimSpace(c.Arg("id").String())
	cli, err := newClient(config.InputCfgFile, jobConnOpts.server, jobConnOpts.token)
	if err != nil {
		return err
	}
	if err := cli.RemoveWorker(id); err != nil {
		return err
	}
	c.Printf("worker %s removed and disconnected\n", id)
	return nil
}

func NewWorkerShowCmd() *gcli.Command {
	return &gcli.Command{Name: "show", Desc: cliText("cli.worker.show.desc"), Config: func(c *gcli.Command) {
		bindConfigFlag(c)
		bindServerFlags(c)
		c.BoolOpt(&workerShowOpts.verbose, "verbose", "v", false, "also show each declared tool's description and executable")
		c.AddArg("id", "worker id", true)
	}, Func: runWorkerShow}
}

func runWorkerShow(c *gcli.Command, _ []string) error {
	id := strings.TrimSpace(c.Arg("id").String())
	cli, err := newClient(config.InputCfgFile, jobConnOpts.server, jobConnOpts.token)
	if err != nil {
		return err
	}
	w, err := cli.GetWorker(id)
	if err != nil {
		return err
	}
	status := "disconnected"
	if w.Connected {
		status = "connected"
	}
	c.Printf("worker: %s\nstatus: %s\n", w.WorkerID, status)
	if w.Upgrade != nil {
		c.Printf("last_upgrade: %s %s %s\n", upgradeTime(*w.Upgrade), w.Upgrade.State, describeWorkerUpgrade(*w.Upgrade))
	}
	if r := w.LastReplaced; r != nil {
		c.Printf("last_replaced: %s by instance %s from %s (was %s from %s); another process uses this worker_id\n",
			time.Unix(r.At, 0).Format("2006-01-02 15:04:05"), r.NewInstance, r.NewRemote, r.OldInstance, r.OldRemote)
	}
	if len(w.UpgradeHistory) > 0 {
		c.Printf("upgrade_history (latest %d):\n", min(len(w.UpgradeHistory), workerUpgradeHistoryShown))
		for i, item := range w.UpgradeHistory {
			if i >= workerUpgradeHistoryShown {
				break
			}
			c.Printf("- %s %s %s\n", upgradeTime(item), item.State, describeWorkerUpgrade(item))
		}
	}
	if w.Worker == nil {
		return nil
	}
	if w.Worker.Draining {
		c.Printf("draining: true (upgrading, takes no new jobs)\n")
	}
	messengerStatus := w.Worker.MessengerStatus
	if w.Worker.MessengerDetail != nil {
		messengerStatus = w.Worker.MessengerDetail.Status // the heartbeat value is the live one
	}
	c.Printf("gofer: %s\nprotocol: v%d\nin_flight: %d\nprojects: %s\nagents: %s\nmessenger: %s\n", w.Worker.GoferVersion, w.Worker.ProtocolVersion, w.Worker.InFlight, strings.Join(w.Worker.Projects, ","), strings.Join(w.Worker.Agents, ","), workerMessengerStatus(messengerStatus))
	printWorkerTools(c, w.Worker.Tools, workerShowOpts.verbose)
	if d := w.Worker.Dirs; d != nil && d.Workspace != nil {
		missing := ""
		if !d.Workspace.Exists {
			missing = " (missing: mkdir it or set GOFER_WORKSPACE)"
		}
		c.Printf("workspace: %s%s\n", d.Workspace.Path, missing)
	}
	c.Printf("policy_rev: %d\napplied_rev: %d\npolicy_pending: %t\n", w.Worker.PolicyRev, w.Worker.AppliedRev, w.Worker.PolicyPending)
	for _, item := range w.Worker.PolicyRejected {
		c.Printf("rejected: %s (%s)\n", item.Key, item.Reason)
	}
	for _, item := range w.Worker.PolicyDegraded {
		c.Printf("degraded: %s (%s)\n", item.Key, item.Gate)
	}
	return nil
}

func workerMessengerStatus(status string) string {
	switch strings.TrimSpace(status) {
	case "stopped", "idle", "busy":
		return status
	case "":
		return "stopped"
	default:
		return status
	}
}

func NewWorkerProjectsCmd() *gcli.Command {
	return &gcli.Command{Name: "projects", Desc: cliText("cli.worker.projects.desc"), Config: func(c *gcli.Command) { bindConfigFlag(c); bindServerFlags(c); c.AddArg("id", "worker id", true) }, Func: runWorkerProjects}
}

func runWorkerProjects(c *gcli.Command, _ []string) error {
	id := strings.TrimSpace(c.Arg("id").String())
	cli, err := newClient(config.InputCfgFile, jobConnOpts.server, jobConnOpts.token)
	if err != nil {
		return err
	}
	w, err := cli.GetWorkerProjects(id)
	if err != nil {
		return err
	}
	status := "disconnected"
	if w.Connected {
		status = "connected"
	}
	c.Printf("worker: %s\nstatus: %s\nprojects:\n", w.WorkerID, status)
	var rejected []client.WorkerPolicyRejection
	if w.Worker != nil {
		rejected = w.Worker.PolicyRejected
		effective, _ := workerEffectiveProjects(w.Worker.Projects, rejected)
		for _, p := range effective {
			c.Printf("- %s\n", p)
		}
	}
	// A rejected project is NOT listed above on purpose: the worker cannot run it, so
	// naming it under `projects:` reads as "dispatch here". Its reason is the actionable
	// half — a project whose host_path is not under any root needs a root mapping on
	// that machine (gofer-l1kn).
	if len(rejected) > 0 {
		c.Printf("rejected:\n")
		for _, r := range rejected {
			c.Printf("- %s (%s)\n", r.Key, r.Reason)
		}
	}
	return nil
}

// workerEffectiveProjects splits a worker's advertised project list into the projects it
// can actually run and a compact summary of the ones its policy push REJECTED
// (gofer-l1kn). A rejected project stays in the advertised list — a POLICY worker
// injects its built-in `default` over a rejected `default` key, so the set says "served"
// while the real project lives elsewhere — so a display that joins the list verbatim
// names a project every dispatch to it fails on. The summary is "key(reason),…" and
// empty when nothing was rejected, which keeps the existing output byte-identical.
func workerEffectiveProjects(projects []string, rejected []client.WorkerPolicyRejection) ([]string, string) {
	if len(rejected) == 0 {
		return projects, ""
	}
	burned := make(map[string]struct{}, len(rejected))
	summary := make([]string, 0, len(rejected))
	for _, r := range rejected {
		burned[r.Key] = struct{}{}
		summary = append(summary, fmt.Sprintf("%s(%s)", r.Key, r.Reason))
	}
	effective := make([]string, 0, len(projects))
	for _, p := range projects {
		if _, ok := burned[p]; ok {
			continue
		}
		effective = append(effective, p)
	}
	return effective, strings.Join(summary, ",")
}

// NewWorkerListCmd builds `gofer worker list`, a read-only server view of all
// configured workers (including disconnected workers).
func NewWorkerListCmd() *gcli.Command {
	return &gcli.Command{
		Name:    "list",
		Aliases: []string{"ls"},
		Desc:    cliText("cli.worker.list.desc"),
		Config: func(c *gcli.Command) {
			bindConfigFlag(c)
			bindServerFlags(c)
		},
		Func: runWorkerList,
	}
}

func runWorkerList(c *gcli.Command, _ []string) error {
	cli, err := newClient(config.InputCfgFile, jobConnOpts.server, jobConnOpts.token)
	if err != nil {
		return err
	}
	workers, err := cli.ListWorkers()
	if err != nil {
		return err
	}
	if len(workers) == 0 {
		c.Println("(no workers registered on server)")
		return nil
	}
	sort.Slice(workers, func(i, j int) bool { return workers[i].ID < workers[j].ID })
	for _, w := range workers {
		status := "disconnected"
		if w.Connected {
			status = "connected"
		}
		projects, rejected := workerEffectiveProjects(w.Projects, w.Rejected)
		line := fmt.Sprintf("%-24s status=%-12s labels=%s projects=%s agents=%s",
			w.ID, status, strings.Join(w.Labels, ","), strings.Join(projects, ","), strings.Join(w.Agents, ","))
		// The rejected segment only appears when this worker's policy push left a project
		// out, so every other line keeps its exact previous shape. Without it `default`
		// looks runnable on a worker that refused it (gofer-l1kn).
		if rejected != "" {
			line += " rejected=" + rejected
		}
		c.Printf("%s\n", line)
	}
	return nil
}

// NewWorkerStopCmd builds `gofer worker stop [<id>]`: stop the running worker
// through its id-namespaced pidfile (the -d child, or a foreground instance). When
// <id> is omitted and exactly one worker is running it is auto-detected, so the
// common single-worker host can just run `gofer worker stop`
// (resolveDefaultWorkerID).
func NewWorkerStopCmd() *gcli.Command {
	return &gcli.Command{
		Name: "stop",
		Desc: cliText("cli.worker.stop.desc"),
		Config: func(c *gcli.Command) {
			c.StrOpt(&workerStopOpts.config, "worker-config", "", "", "worker config to resolve the default worker_id when none is running (default: <config-dir>/worker.yaml)")
			c.AddArg("id", "worker id (optional; auto-detected when a single worker is running)", false)
		},
		Func: runWorkerStop,
	}
}

// NewWorkerReloadCmd builds `gofer worker reload <id>`: ask a CONNECTED worker to
// re-read its own worker.yaml, without restarting it (its running jobs keep going).
//
// Unlike `worker stop`, this is a SERVER-side operation — it goes over HTTP to the
// hub, which relays the request down the worker's live connection — so it runs
// wherever the CLI can reach the server, not necessarily on the worker's host.
// It waits for the worker's receipt and reports what the worker said: a config the
// worker refuses fails the command (non-zero exit) with the worker's own reason.
func NewWorkerReloadCmd() *gcli.Command {
	return &gcli.Command{
		Name:    "reload",
		Desc:    cliText("cli.worker.reload.desc"),
		Aliases: []string{"rl"},
		Config: func(c *gcli.Command) {
			bindConfigFlag(c) // G011: one shared -c/--config binding
			bindServerFlags(c)
			c.StrOpt(&workerReloadOpts.reason, "reason", "", "", "why the reload was triggered (forwarded to the worker, logged)")
			c.IntOpt(&workerReloadOpts.timeout, "timeout", "", 0, "seconds to wait for the worker's receipt (0 = server default)")
			c.BoolOpt(&workerReloadOpts.local, "local", "", false, "reload a worker process on this host through its pidfile")
			c.AddArg("id", "worker id (required remotely; optional locally when one worker is running)", false)
		},
		Func: runWorkerReload,
	}
}

// NewWorkerUpgradeCmd builds the remote worker upgrade entry point (protocol v15+).
// Without --file the server picks the binary by platform (--source auto): its own
// executable for a worker of its platform, the release source for any other. With --file
// the binary is uploaded to the server first. The command waits for the final outcome
// unless --no-wait is given.
func NewWorkerUpgradeCmd() *gcli.Command {
	return &gcli.Command{Name: "upgrade", Desc: cliText("cli.worker.upgrade.desc"), Config: func(c *gcli.Command) {
		bindConfigFlag(c)
		bindServerFlags(c)
		c.StrOpt(&workerUpgradeOpts.file, "file", "", "", "replacement worker binary to upload (overrides --source)")
		c.StrOpt(&workerUpgradeOpts.source, "source", "", workerUpgradeSourceAuto, "where the binary comes from: auto | server (this server's executable) | mirror (the download source, server.update)")
		c.StrOpt(&workerUpgradeOpts.version, "version", "", "", "release version to download for another platform (default: the server's version)")
		c.BoolOpt(&workerUpgradeOpts.force, "force", "", false, "do not wait for in-flight jobs to finish; they are treated like a worker restart")
		c.BoolOpt(&workerUpgradeOpts.noWait, "no-wait", "", false, "return once the worker accepted the new binary instead of waiting for the final result")
		c.IntOpt(&workerUpgradeOpts.drainTimeout, "drain-timeout", "", wsproto.DefaultUpgradeDrainSec, "seconds to wait for in-flight jobs before giving up the upgrade")
		c.IntOpt(&workerUpgradeOpts.wait, "timeout", "", 0, "seconds to wait for the final result (0 = drain timeout + 90s)")
		c.AddArg("id", "worker id", true)
	}, Func: runWorkerUpgrade}
}

// Worker upgrade sources `gofer worker upgrade --source` accepts (the wire values of
// POST /v1/workers/{id}/upgrade; "staged" is implied by --file).
const (
	workerUpgradeSourceAuto   = "auto"
	workerUpgradeSourceServer = "server"
	workerUpgradeSourceMirror = "mirror"
)

// workerUpgradePollInterval is how often the final result is polled.
const workerUpgradePollInterval = time.Second

func runWorkerUpgrade(c *gcli.Command, _ []string) error {
	id := strings.TrimSpace(c.Arg("id").String())
	cli, err := newClient(config.InputCfgFile, jobConnOpts.server, jobConnOpts.token)
	if err != nil {
		return err
	}
	opt := client.WorkerUpgradeOptions{Force: workerUpgradeOpts.force, DrainTimeoutSec: workerUpgradeOpts.drainTimeout, Version: workerUpgradeOpts.version}
	if workerUpgradeOpts.file != "" {
		sha, size, err := cli.StageWorkerUpgrade(id, workerUpgradeOpts.file)
		if err != nil {
			return fmt.Errorf("upload %s: %w", workerUpgradeOpts.file, err)
		}
		c.Printf("uploaded %s (%d bytes, sha256 %s)\n", workerUpgradeOpts.file, size, sha)
		opt.Source = "staged"
	} else {
		switch workerUpgradeOpts.source {
		case "", workerUpgradeSourceAuto:
			opt.Source = workerUpgradeSourceAuto
		case workerUpgradeSourceServer, workerUpgradeSourceMirror:
			opt.Source = workerUpgradeOpts.source
		default:
			return fmt.Errorf("--source %q: want auto, server or mirror", workerUpgradeOpts.source)
		}
	}
	rec, err := cli.StartWorkerUpgrade(id, opt)
	if err != nil {
		return err
	}
	c.Printf("worker %s accepted the new binary (%s), upgrading...\n", id, orDash(rec.TargetVersion))
	if workerUpgradeOpts.noWait {
		c.Printf("upgrade id: %s (poll with: gofer worker show %s)\n", rec.UpgradeID, id)
		return nil
	}
	wait := time.Duration(workerUpgradeOpts.wait) * time.Second
	if wait <= 0 {
		wait = time.Duration(workerUpgradeOpts.drainTimeout+90) * time.Second
	}
	final, err := waitWorkerUpgrade(func() (client.WorkerDetail, error) { return cli.GetWorker(id) },
		id, rec.UpgradeID, wait, workerUpgradePollInterval, time.Sleep)
	if err != nil {
		return err
	}
	c.Printf("%s\n", describeWorkerUpgrade(final))
	if final.State != client.WorkerUpgradeSucceeded {
		return fmt.Errorf("worker %s upgrade did not complete: %s", id, final.State)
	}
	return nil
}

// waitWorkerUpgrade polls the worker's detail until the upgrade identified by
// upgradeID reaches a terminal state or wait runs out. Transient request errors are
// tolerated: the worker restarts during a handover and the server may be busy.
func waitWorkerUpgrade(get func() (client.WorkerDetail, error), workerID, upgradeID string, wait, interval time.Duration, sleep func(time.Duration)) (client.WorkerUpgradeRecord, error) {
	var waited time.Duration
	var lastErr error
	for {
		d, err := get()
		if err != nil {
			lastErr = err
		} else if d.Upgrade != nil && d.Upgrade.UpgradeID == upgradeID && d.Upgrade.State != client.WorkerUpgradePending {
			return *d.Upgrade, nil
		}
		if waited >= wait {
			msg := fmt.Sprintf("timed out after %s waiting for worker %s to finish upgrading (it may still complete: gofer worker show %s)", wait, workerID, workerID)
			if lastErr != nil {
				msg += "; last error: " + lastErr.Error()
			}
			return client.WorkerUpgradeRecord{}, errors.New(msg)
		}
		sleep(interval)
		waited += interval
	}
}

// workerUpgradeHistoryShown is how many past upgrades `worker show` lists (newest first).
const workerUpgradeHistoryShown = 5

// upgradeTime is when an upgrade started, local time to the minute ("-" if unknown).
func upgradeTime(r client.WorkerUpgradeRecord) string {
	if r.StartedAt <= 0 {
		return "-"
	}
	return time.UnixMilli(r.StartedAt).Local().Format("2006-01-02 15:04")
}

// describeWorkerUpgrade renders the one-line outcome of a finished upgrade.
func describeWorkerUpgrade(r client.WorkerUpgradeRecord) string {
	if r.State == client.WorkerUpgradePending {
		return cliText("cli.worker.upgrade.pending", "version", orDash(r.TargetVersion), "sha", orDash(r.TargetSHA256))
	}
	took := (time.Duration(r.DurationMS) * time.Millisecond).Round(100 * time.Millisecond)
	switch r.State {
	case client.WorkerUpgradeSucceeded:
		return cliText("cli.worker.upgrade.succeeded", "version", orDash(r.TargetVersion), "took", took)
	case client.WorkerUpgradeRolledBack:
		return cliText("cli.worker.upgrade.rolled_back", "err", r.Error, "from", orDash(r.FromVersion), "took", took)
	default:
		return cliText("cli.worker.upgrade.failed", "err", r.Error, "from", orDash(r.FromVersion), "took", took)
	}
}

// runWorkerReload posts the reload and prints the outcome. On failure the error is
// surfaced VERBATIM (it carries the worker's own words — the bad key, the yaml line);
// summarising it would hide the only actionable part.
func runWorkerReload(c *gcli.Command, _ []string) error {
	id := ""
	if a := c.Arg("id"); a != nil {
		id = strings.TrimSpace(a.String())
	}
	if workerReloadOpts.local {
		if id == "" {
			resolved, err := resolveDefaultWorkerID()
			if err != nil {
				return errorx.Failf(workerExitErr, "%v", err)
			}
			id = resolved
		}
		pid, err := daemon.ReadPIDFile(workerPIDFile(id))
		if err != nil {
			return errorx.Failf(workerExitErr, "worker %s reload: %v", id, err)
		}
		if !daemon.PIDAlive(pid) {
			return errorx.Failf(workerExitErr, "worker %s reload: pid=%d is not running", id, pid)
		}
		resultPath := workerReloadResultFile(id)
		since := time.Now()
		if err := daemon.RequestReload(pid); err != nil {
			return errorx.Failf(workerExitErr, "worker %s reload (pid=%d): %v", id, pid, err)
		}
		wait := time.Duration(workerReloadOpts.timeout) * time.Second
		result, err := waitForReloadResult(resultPath, since, wait)
		if err != nil {
			return errorx.Failf(workerExitErr, "worker %s reload (pid=%d): %v", id, pid, err)
		}
		printReloadResult(c, result)
		if result.Error != "" {
			return errorx.Failf(workerExitErr, "worker %s reload (pid=%d): %s", id, pid, result.Error)
		}
		return nil
	}
	if id == "" {
		// gofer-wvyo: like --local, an omitted id means the one worker running on this
		// machine (its pidfile / worker.yaml); only then is the id truly required.
		resolved, err := resolveDefaultWorkerID()
		if err != nil {
			return errorx.Failf(workerExitErr, "worker id is required: gofer worker reload <id> (%v)", err)
		}
		id = resolved
	}
	cli, err := newClient(config.InputCfgFile, jobConnOpts.server, jobConnOpts.token)
	if err != nil {
		return err
	}
	wait := time.Duration(workerReloadOpts.timeout) * time.Second
	out, err := cli.ReloadWorker(id, workerReloadOpts.reason, wait)
	if err != nil {
		return errorx.Failf(workerExitErr, "worker %s reload failed: %v", id, err)
	}
	c.Printf("worker %s reloaded its config\n", id)
	if out.Caps != nil {
		c.Printf("  agents:         %s\n", strings.Join(out.Caps.Agents, ", "))
		c.Printf("  projects:       %s\n", strings.Join(out.Caps.Projects, ", "))
		if len(out.Caps.Labels) > 0 {
			c.Printf("  labels:         %s\n", strings.Join(out.Caps.Labels, ", "))
		}
		c.Printf("  max_concurrent: %d\n", out.Caps.MaxConcurrent)
	}
	return nil
}

func runWorkerStop(c *gcli.Command, _ []string) error {
	id := ""
	if a := c.Arg("id"); a != nil {
		id = a.String()
	}
	if id == "" {
		resolved, err := resolveDefaultWorkerID()
		if err != nil {
			return errorx.Failf(stopExitErr, "%v", err)
		}
		id = resolved
	}
	return stopDaemon(c, workerPIDFile(id), "worker-"+id)
}

// resolveDefaultWorkerID picks the worker to stop when no <id> is given, so a
// single-worker host can run a bare `gofer worker stop`:
//  1. exactly one worker currently running (live worker-*.pid) → that one;
//  2. several running → error listing them (ambiguous, the <id> is required);
//  3. none running → fall back to worker.yaml's worker_id, so stopDaemon can
//     report "not running" for the canonical worker (and clean a stale pidfile).
func resolveDefaultWorkerID() (string, error) {
	ids, err := runningWorkerIDs()
	if err != nil {
		return "", err
	}
	switch len(ids) {
	case 1:
		return ids[0], nil
	case 0:
		wc, cErr := loadWorkerConfig(workerStopOpts.config)
		if cErr != nil {
			return "", fmt.Errorf("no running worker; pass an <id> or provide a readable worker config: %v", cErr)
		}
		if wc.WorkerID == "" {
			return "", fmt.Errorf("no running worker and worker config has no worker_id; pass an <id>")
		}
		return wc.WorkerID, nil
	default:
		return "", fmt.Errorf("multiple workers running (%s); pass the <id> to stop one", strings.Join(ids, ", "))
	}
}

// runningWorkerIDs returns the ids of currently-alive workers by scanning the
// runtime dir for worker-<id>.pid files whose recorded pid is still alive. Stale
// pidfiles (dead pid) are skipped so they never create false ambiguity.
func runningWorkerIDs() ([]string, error) {
	// run dir = parent of any worker pidfile path.
	runDir := filepath.Dir(workerPIDFile("x"))
	matches, err := filepath.Glob(filepath.Join(runDir, "worker-*.pid"))
	if err != nil {
		return nil, fmt.Errorf("scan worker pidfiles: %w", err)
	}
	var ids []string
	for _, p := range matches {
		base := filepath.Base(p)
		id := strings.TrimSuffix(strings.TrimPrefix(base, "worker-"), ".pid")
		if id == "" {
			continue
		}
		pid, rErr := daemon.ReadPIDFile(p)
		if rErr != nil || !daemon.PIDAlive(pid) {
			continue
		}
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids, nil
}

func runWorker(c *gcli.Command, _ []string, info buildinfo.Info) error {
	// A worker is a local node with its own worker.yaml (roots/projects to run);
	// a client node has no such config, so refuse before the daemon re-exec instead
	// of failing later with "worker.yaml not found".
	if config.IsClientRunMode() {
		return clientModeRefusal("worker runs a local node from worker.yaml")
	}
	wc, err := loadWorkerConfig(workerOpts.config)
	if err != nil {
		return errorx.Failf(workerExitErr, "%v", err)
	}
	if wc.WorkerID == "" {
		return errorx.Failf(workerExitErr, "worker config: worker_id is required")
	}
	if len(wc.ServerLink.URLs) == 0 {
		return errorx.Failf(workerExitErr, "worker config: server_link.urls is required")
	}

	// -d/--daemon: the parent re-execs itself detached, prints the child pid and
	// returns; the detached child re-enters runWorker with daemon.Daemonized()==true
	// and runs the dispatch loop below. The pidfile is namespaced by worker id
	// (multiple workers per host) and claimed by the real process, foreground or
	// child (c44/SVC-01).
	if workerOpts.daemon && !daemon.Daemonized() {
		warnSharedServerBinary(c)
		pid, err := daemon.Spawn(daemon.Options{
			Name:    "worker-" + wc.WorkerID,
			PIDPath: workerPIDFile(wc.WorkerID),
			LogPath: workerOutFile(wc.WorkerID),
			// Report a child that dies at startup (with its log tail) instead of success.
			Settle: 3 * time.Second,
		})
		if err != nil {
			return errorx.Failf(workerExitErr, "%v", err)
		}
		c.Printf("%s\n", cliText("cli.worker.daemon.started", "id", wc.WorkerID, "pid", pid, "log", workerLogFile(wc.WorkerID)))
		return nil
	}
	// The real worker process (foreground or the -d child) records itself in the
	// pidfile so `worker stop` / runningWorkerIDs see it either way; a pidfile
	// another live worker holds is left alone (never refuse startup over it).
	release, owned := daemon.Claim(workerPIDFile(wc.WorkerID))
	// pidRelease is swapped once by an upgrade handover (the replacement takes the
	// pidfile over from the process it replaces), hence the indirection.
	var pidMu sync.Mutex
	pidRelease := release
	defer func() {
		pidMu.Lock()
		rel := pidRelease
		pidMu.Unlock()
		rel()
	}()
	handover := (*worker.Handover)(nil)
	if workerOpts.upgradeID != "" {
		// Started by an upgrade handover: the old process still holds the pidfile
		// (expected, not a clash) until this one has registered.
		handover = &worker.Handover{
			UpgradeID: workerOpts.upgradeID, FromPID: workerOpts.upgradeFrom, ReadyPath: workerOpts.upgradeReady,
			OnReady: func() {
				rel := daemon.Takeover(workerPIDFile(wc.WorkerID))
				pidMu.Lock()
				pidRelease = rel
				pidMu.Unlock()
			},
		}
	} else if !owned {
		slog.Warn("daemon.pidfile_busy", "component", "worker", "worker_id", wc.WorkerID, "pidfile", workerPIDFile(wc.WorkerID))
	}
	logPath := wc.Log.File
	if logPath, err = config.ResolveLocalPath("log.file", logPath); err != nil {
		return errorx.Failf(workerExitErr, "%v", err)
	}
	if logPath == "" {
		logPath = workerLogFile(wc.WorkerID)
	}
	if wc.Log.Dir != "" && wc.Log.File == "" {
		logDir, pathErr := config.ResolveLocalPath("log.dir", wc.Log.Dir)
		if pathErr != nil {
			return errorx.Failf(workerExitErr, "%v", pathErr)
		}
		logPath = filepath.Join(logDir, "worker-"+wc.WorkerID+".log")
	}
	if err := logx.ConfigureFile(logx.FileOptions{Path: logPath, MaxSizeMB: wc.Log.MaxSizeMB, MaxAgeDays: wc.Log.MaxAgeDays, MaxBackups: wc.Log.MaxBackups, Explicit: wc.Log.File != "" || wc.Log.Dir != "", Component: "worker"}); err != nil {
		return errorx.Failf(workerExitErr, "%v", err)
	}

	// Build the worker's LOCAL core (projects/agents/local runner/job.Service)
	// from its own config — this is what re-validates dispatched jobs (review #8).
	// wcfg is kept: the capability report below is resolved from the SAME snapshot,
	// so what the worker advertises is exactly what it will accept on dispatch.
	//
	// The detector is wrapped in a recorder rather than left to core.Build's default:
	// the caps report needs the availability/version the resolve pass produced, and the
	// only alternative — probing the host a second time from workerCaps — would break
	// "advertise exactly what was applied" (a CLI installed between the two passes would
	// be reported but not merged) on top of doubling the startup/reload cost.
	det := &availabilityRecorder{inner: agent.DefaultDetector()}
	// T5-A: the initial config depends on the mode. LEGACY keeps its local projects;
	// POLICY starts from the last-known-good cache (server-pushed projects survive a
	// restart) or empty until the first policy arrives; EMPTY runs nothing.
	mode := workerModeOf(wc)
	cachePath := workerPolicyCachePath(wc.WorkerID)
	wcfg, initialProjects, initialPolicy := initialWorkerConfig(mode, wc, cachePath)
	cr, err := core.Build(wcfg, core.WithAgentDetector(det), core.WithBuiltinDefaultProject())
	if err != nil {
		return errorx.Failf(workerExitErr, "%v", err)
	}
	cr.Jobs.SetUncommittedDecisionOnly(true)
	defer func() { _ = cr.Close() }()

	setWorkerRoots(wc.Roots)
	rc := wc.ServerLink.Reconnect
	caps := workerCaps(wc, wcfg, det.snapshot(), initialProjects)
	policyCachePath := ""
	if mode == modePolicy {
		policyCachePath = cachePath // only POLICY workers persist a last-known-good cache
	}
	cl := worker.New(worker.Config{
		WorkerID:            wc.WorkerID,
		URLs:                wsDialURLs(wc.ServerLink.URLs),
		Token:               resolveWorkerToken(wc.ServerLink),
		Labels:              caps.Labels,
		Projects:            caps.Projects,
		InteractiveProjects: caps.InteractiveProjects,
		Agents:              caps.Agents,
		AgentCaps:           caps.AgentCaps,
		Tools:               caps.Tools,
		// Config hot-reload (SIGHUP / hub request) + policy apply: the command owns "how
		// to read worker.yaml / how to project a policy", the worker package owns
		// when/how a reload or policy is applied (G021).
		Reload: newWorkerReloadFn(cr, det, workerOpts.config, wc.WorkerID),
		// Heartbeat state report (protocol v16): roots + the directory each served
		// project resolved to, read from the live config on every ping.
		Dirs: workerDirsFn(cr),
		// Remote binary upgrade (protocol v15): the command layer only supplies the
		// run-dir paths; download/verify/drain/handover/rollback live in internal/worker.
		UpgradeDeps: &worker.UpgradeDeps{
			ReadyPath: func(string) string { return config.RuntimeFilePath("run", "worker-"+wc.WorkerID+".upgrade-ready") },
			LogPath:   workerOutFile(wc.WorkerID),
			SharedWithServer: func(exe string) bool {
				_, shared := servicemgr.FindServerUsingExe(exe)
				return shared
			},
		},
		Handover:      handover,
		PolicyMode:    mode == modePolicy,
		CachePath:     policyCachePath,
		InitialPolicy: initialPolicy,
		GoferVersion:  info.DisplayVersion(),
		MaxConc:       caps.MaxConc,
		// XFER-01 X2: this worker's file-transfer caps (its OWN config's server.xfer,
		// resolved by the same core.Build that built its transfer manager). worker.New
		// wires them into the job file seam — a staged upload is fetched from the hub
		// over HTTP with this worker's token, a collected file is reported for the hub
		// to pull back.
		XferLimits:     cr.Xfer().Limits(),
		Tunnel:         wc.Tunnel,
		InitialBackoff: msToDuration(rc.InitialBackoffMS),
		MaxBackoff:     msToDuration(rc.MaxBackoffMS),
		PingInterval:   secToDuration(rc.PingIntervalSec),
		ReadDeadline:   secToDuration(rc.ReadDeadlineSec),
	}, cr.Jobs)

	// Wire the worker Client as the pty session observer so an interactive local
	// job hands its pty output to the worker's pump (D-P2-3). Serve wires its own
	// observer for local browser attach; this worker observer is only for jobs
	// dispatched to a worker process. core.Build registers PtyRunner under
	// ptyrunner.Name only when a pty backend is available.
	if pr, ok := cr.Runners[ptyrunner.Name].(*ptyrunner.PtyRunner); ok {
		pr.SetObserver(cl)
	}

	// Run until SIGINT/SIGTERM; the signal/ctx start-stop orchestration lives in
	// internal/worker (D-B4), the command keeps only config loading + assembly.
	if err := worker.Serve(cl, wc); err != nil {
		return errorx.Failf(workerExitErr, "%v", err)
	}
	return nil
}

// newWorkerReloadFn builds the worker's ReloadFunc: re-read worker.yaml from the
// SAME path the process started from, rebuild the config, apply it to the running
// core and report the capabilities of the config it applied.
//
// Order is the whole point (worker.ReloadFunc contract): read + decode + validate
// FIRST, and only then apply. Every failure returns before core.ReloadWith is
// reached, so a broken worker.yaml leaves the worker running its previous config
// instead of half-applying a bad one — the apply itself cannot fail and therefore
// cannot roll back. The caps are derived from the very config that was applied, so
// what the worker advertises is exactly what it will accept on dispatch.
//
// Reload scope mirrors core.ReloadWith: projects / agents / labels / max_concurrent
// take effect; process-level facts (worker id, hub urls/token, storage db path) are
// frozen at startup and need a restart.
func newWorkerReloadFn(cr *core.Core, det *availabilityRecorder, path, workerID string) worker.ReloadFunc {
	writeReceipt := func(result config.ReloadResult, err error) error {
		result.Path = path
		if err != nil {
			result.Rev = cr.Snapshot().Rev
			result.Error = err.Error()
		}
		if writeErr := config.WriteReloadResult(workerReloadResultFile(workerID), result); writeErr != nil {
			slog.Warn("worker reload result write failed", "worker_id", workerID, "error", writeErr)
		}
		slog.Info("worker config reload result", "worker_id", workerID, "rev", result.Rev, "path", result.Path, "changed", result.Changed, "restart_required", result.RestartRequired, "error", result.Error)
		return err
	}
	return func(p *wsproto.Policy) (worker.ReloadOutcome, error) {
		wc, err := loadWorkerConfig(path)
		if err != nil {
			_ = writeReceipt(config.ReloadResult{}, err)
			return worker.ReloadOutcome{}, err
		}
		setWorkerRoots(wc.Roots)
		if wc.WorkerID != workerID {
			err := fmt.Errorf(
				"worker config: worker_id changed (%q -> %q); restart the worker to change its identity",
				workerID, wc.WorkerID)
			_ = writeReceipt(config.ReloadResult{}, err)
			return worker.ReloadOutcome{}, err
		}
		switch workerModeOf(wc) {
		case modePolicy:
			// A policy to apply (a server push, or a SIGHUP re-projecting the in-memory
			// last-known-good). Project it, apply, report caps from the PROJECTION.
			if p != nil {
				cfg, rejected := projectPolicy(wc, *p)
				result, err := cr.ReloadWithReport(cfg, path)
				if err := writeReceipt(result, err); err != nil {
					return worker.ReloadOutcome{}, err
				}
				detected := det.snapshot()
				return worker.ReloadOutcome{
					Caps:       workerCaps(wc, cfg, detected, mapKeys(cfg.Projects)),
					AppliedRev: p.Rev,
					Rejected:   rejected,
					Degraded:   diagnosePolicy(cfg, *p, wc, detected),
					Tunnel:     &wc.Tunnel,
				}, nil
			}
			// p == nil: a SIGHUP with no last-known-good yet (fresh POLICY worker, or one
			// just switched from LEGACY). NO-OP on the project set (E-B2): keep whatever is
			// running, re-report its caps — NEVER construct an empty cfg + ReloadWith, which
			// would silently wipe the running projects. roots/guards changes take effect the
			// next time a real policy is projected.
			active := cr.Config()
			_ = writeReceipt(config.ReloadResult{Rev: cr.Snapshot().Rev}, nil)
			return worker.ReloadOutcome{
				Caps:   workerCaps(wc, active, det.snapshot(), mapKeys(active.Projects)),
				Tunnel: &wc.Tunnel,
			}, nil
		default:
			// LEGACY / EMPTY: source projects from the worker's own config. ReloadWith runs
			// THE resolve pass for this snapshot (one detect, reusing the recorder it was
			// built with), so the caps read straight after come from that same probe.
			cfg := workerConfigToConfig(wc)
			result, err := cr.ReloadWithReport(cfg, path)
			if err := writeReceipt(result, err); err != nil {
				return worker.ReloadOutcome{}, err
			}
			return worker.ReloadOutcome{
				Caps:   workerCaps(wc, cfg, det.snapshot(), mapKeys(wc.Projects)),
				Tunnel: &wc.Tunnel,
			}, nil
		}
	}
}

// availabilityRecorder is the seam that carries ONE detect pass from the resolve that
// applied it (core.Build / core.ReloadWith) to the capability report built from the
// same config snapshot. It is a Detector decorator, not a second probe: it forwards to
// inner and remembers what came back.
//
// Why a decorator and not a Core accessor: the merge point (agent.Resolve) is owned by
// core and must stay the only one; the worker command needs the DetectResult map that
// pass produced, and the injected Detector is the only handle it already holds on it.
type availabilityRecorder struct {
	inner agent.Detector
	mu    sync.Mutex
	last  map[string]agent.DetectResult
}

// Detect implements agent.Detector.
func (r *availabilityRecorder) Detect(agents map[string]config.AgentConfig) map[string]agent.DetectResult {
	res := r.inner.Detect(agents)
	r.mu.Lock()
	r.last = res
	r.mu.Unlock()
	return res
}

// snapshot returns the most recent detect result (nil before the first pass). The map
// is never mutated after Detect returns it, so handing it out unlocked is safe; the
// lock only guards the pointer swap against a reload racing a register.
func (r *availabilityRecorder) snapshot() map[string]agent.DetectResult {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.last
}

// workerCaps derives the capability report from ONE worker config snapshot (the
// raw worker.yaml for labels/max_concurrent, the mapped config.Config for the
// resolved agent keys/briefs) plus the detect result of the SAME resolve pass that
// produced that snapshot. Startup register and every reload go through it, so the two
// can never drift.
//
// projects is passed EXPLICITLY (rather than read from wc.Projects) because the source
// differs by mode (T5-F): LEGACY reports mapKeys(wc.Projects); POLICY reports the
// PROJECTED mapKeys(cfg.Projects). Making it a parameter forces each call site to name
// its source instead of silently reporting the wrong one.
//
// detected is display detail only (availability/version): the agent SET comes from the
// resolved config, never from the probe. That is the iron rule — an agent the operator
// declared stays in the caps report whether or not its CLI was found (only
// template-injected agents are detect-gated, and that gating already happened in
// agent.Resolve, before this config snapshot existed). A nil map simply leaves every
// availability unknown.
func workerCaps(wc *config.WorkerConfig, cfg *config.Config, detected map[string]agent.DetectResult, projects []string) wsproto.Caps {
	interactiveProjects := make([]string, 0, len(projects))
	for _, key := range projects {
		if p, ok := cfg.Projects[key]; ok && p.IsInteractiveAllowed() {
			interactiveProjects = append(interactiveProjects, key)
		}
	}
	return wsproto.Caps{
		Labels:              wc.Labels,
		Projects:            projects,
		InteractiveProjects: interactiveProjects,
		Agents:              agentKeys(cfg),
		AgentCaps:           agentBriefs(cfg, detected),
		MaxConc:             wc.MaxConcurrent,
		// CFG-16: read from the APPLIED cfg (workerConfigToConfig copies them), not
		// from wc, so the report always matches what this worker's jobs are told.
		Tools: toolBriefs(cfg.Tools),
	}
}

// workerMode is the worker's project-sourcing mode, derived from worker.yaml (T5-A).
type workerMode int

const (
	// modeLegacy: no roots, has local projects → the worker sources projects from its
	// own worker.yaml and IGNORES any pushed policy (verification 1). The zero value.
	modeLegacy workerMode = iota
	// modePolicy: roots are configured → the server-pushed policy is authoritative and
	// projected onto the roots; any local `projects:` is ignored.
	modePolicy
	// modeEmpty: neither roots nor projects → the worker can run nothing (loud WARN).
	modeEmpty
)

// workerModeOf classifies a worker.yaml into its project-sourcing mode (T5-A):
// roots present ⇒ POLICY (regardless of any leftover projects); else projects ⇒
// LEGACY; else EMPTY.
func workerModeOf(wc *config.WorkerConfig) workerMode {
	switch {
	case len(wc.Roots) > 0:
		return modePolicy
	case len(wc.Projects) > 0:
		return modeLegacy
	default:
		return modeEmpty
	}
}

// projectPolicy projects a server Policy onto the worker's LOCAL config (T5-E). The
// project set is a COMPLETE-SNAPSHOT REPLACEMENT (E-B1): the returned cfg carries
// exactly the policy's projects (a shorter/empty policy revokes the missing ones —
// never a merge). A project whose host_path maps to no local root is REJECTED (never
// admitted with an empty HostPath, which filepath.Abs would resolve to the process
// CWD — verification 8). Everything else is a straight structure map:
//
//   - AllowedRunners is ALWAYS ["local"] (a worker executes dispatches locally);
//   - AllowExec is the policy's AND the worker's exec guard (guards only tighten);
//   - AllowedAgents is passed through VERBATIM — no intersection with cfg.Agents, whose
//     empty-list-means-all semantics would silently open every agent (D6, verification 13);
//   - AllowInteractive is the resolved project switch AND the worker's interactive
//     guard (guards only tighten; a pre-AGT-02 server sends no switch and then the
//     deprecated wire list decides — policyAllowsInteractive). AGT-02 0.3 removed the
//     narrowing list, so the worker's local project carries ONLY this switch — there is
//     no second gate left to clear;
//   - MaxConcurrentJobs / CaptureDiff are passed through verbatim (H2: dropping them
//     would silently mean unlimited concurrency / diff-on, verification 14).
//
// container_path / default_agent / storage / exchange_subdir / result_subdir / agent
// definitions are deliberately NOT projected (§4.4): the worker's own workerConfigToConfig
// supplies them, and cfg.Agents is left to agent.Resolve inside core.ReloadWith.
func projectPolicy(wc *config.WorkerConfig, p wsproto.Policy) (*config.Config, []wsproto.AppliedRejection) {
	cfg := workerConfigToConfig(wc) // storage/agents/runners/db/defaults; Projects replaced below
	projects := make(map[string]config.ProjectConfig, len(p.Projects))
	var rejected []wsproto.AppliedRejection
	for _, pp := range p.Projects {
		host, ok := wc.MapRoot(pp.HostPath)
		if !ok {
			rejected = append(rejected, wsproto.AppliedRejection{Key: pp.Key, Reason: "path_outside_roots"})
			continue // never admit an empty HostPath (verification 8)
		}
		projects[pp.Key] = config.ProjectConfig{
			HostPath:          host,
			AllowedRunners:    []string{"local"},
			AllowExec:         pp.AllowExec && wc.Guards.IsExecAllowed(),
			AllowedAgents:     pp.AllowedAgents,
			AllowInteractive:  policyAllowInteractive(pp, wc),
			MaxConcurrentJobs: pp.MaxConcurrentJobs,
			CaptureDiff:       pp.CaptureDiff,
			// The worker needs the original mode to check remaining dirty files
			// after an automatic continuation; it never owns review/resume.
			OnUncommitted:     pp.OnUncommitted,
			UncommittedIgnore: pp.UncommittedIgnore,
			// The server's RESOLVED job-timeout ceiling (bd h-aii-s9ck). Adopting it
			// makes the worker's own submit clamp a no-op on a dispatched job whose
			// timeout the server already admitted — the server stays the single source
			// of truth for a worker job's timeout. 0 (pre-change server) => the worker
			// keeps its own config ceiling.
			MaxTimeoutSec: pp.MaxTimeoutSec,
			// GATE-01: the acp-agent job runs HERE, so the approval gate must ride the
			// policy. The server already resolved the defaults; a pre-GATE server sends
			// nothing (nil) and the worker's own default (off) applies.
			Approval: approvalFromPolicy(pp.Approval),
		}
	}
	cfg.Projects = projects // COMPLETE snapshot replace (E-B1); empty policy ⇒ empty set
	return cfg, rejected
}

// approvalFromPolicy maps the pushed approval gate onto the worker's local project
// config (GATE-01 §1). A nil wire block (pre-GATE server) stays nil, so the worker's
// ProjectConfig.ApprovalPolicy resolves its own default; the kind lists are copied
// verbatim — nil means "unset" (defaults) while an explicitly empty list means "none",
// which is why the server forces empty lists to `[]` rather than null.
func approvalFromPolicy(ap *wsproto.ApprovalPolicy) *config.ApprovalConfig {
	if ap == nil {
		return nil
	}
	remember := ap.RememberAllowAlways
	return &config.ApprovalConfig{
		Mode:                ap.Mode,
		AutoAllowKinds:      ap.AutoAllowKinds,
		AskKinds:            ap.AskKinds,
		AutoAllowTools:      ap.AutoAllowTools,
		AskTools:            ap.AskTools,
		TimeoutSec:          ap.TimeoutSec,
		OnTimeout:           ap.OnTimeout,
		RememberAllowAlways: &remember,
	}
}

// policyAllowsInteractive reports whether the POLICY's project asks for interactive
// jobs, ignoring the worker guard: the server's resolved allow_interactive, absent
// meaning denied. (The pre-AGT-02 fallback that read the wire narrowing list was
// removed in v0.47 — G032.)
func policyAllowsInteractive(pp wsproto.PolicyProject) bool {
	return pp.AllowInteractive != nil && *pp.AllowInteractive
}

// policyAllowInteractive resolves the worker-side project switch: the server's ask
// AND the worker's own guard (a guard only ever tightens, so an explicit
// guards.allow_interactive:false denies regardless of the pushed policy). The result is
// always explicit, so the worker's local project never depends on the wire field again.
func policyAllowInteractive(pp wsproto.PolicyProject, wc *config.WorkerConfig) *bool {
	allowed := policyAllowsInteractive(pp) && wc.Guards.IsInteractiveAllowed()
	return &allowed
}

// diagnosePolicy computes the READ-ONLY Applied.Degraded list: projects the worker
// applied but with a capability the policy asked for gated off (guards) or an allowed
// agent the host does not have. It runs AFTER ReloadWith on the applied cfg, so it
// never writes config — pure diagnostics for the Cluster page, never routing.
func diagnosePolicy(cfg *config.Config, p wsproto.Policy, wc *config.WorkerConfig, detected map[string]agent.DetectResult) []wsproto.AppliedDegrade {
	var out []wsproto.AppliedDegrade
	for _, pp := range p.Projects {
		if _, ok := cfg.Projects[pp.Key]; !ok {
			continue // rejected (path_outside_roots); not applied, not degraded
		}
		if pp.AllowExec && !wc.Guards.IsExecAllowed() {
			out = append(out, wsproto.AppliedDegrade{Key: pp.Key, Gate: "exec"})
		}
		if policyAllowsInteractive(pp) && !wc.Guards.IsInteractiveAllowed() {
			out = append(out, wsproto.AppliedDegrade{Key: pp.Key, Gate: "interactive"})
		}
		for _, a := range pp.AllowedAgents {
			if !workerAgentAvailable(cfg, detected, a) {
				out = append(out, wsproto.AppliedDegrade{Key: pp.Key, Gate: "agent_unavailable:" + a})
			}
		}
	}
	return out
}

// workerAgentAvailable reports whether agent key resolves on this worker AND (when
// probed) its CLI was found. Unresolvable ⇒ unavailable; resolvable-but-unprobed ⇒
// assumed available (do not over-report a degrade for an agent we simply did not probe).
func workerAgentAvailable(cfg *config.Config, detected map[string]agent.DetectResult, key string) bool {
	if _, ok := agent.ResolveAgent(cfg, key); !ok {
		return false
	}
	if res, probed := detected[key]; probed {
		return res.Available
	}
	return true
}

// loadWorkerConfig reads and decodes the worker.yaml at path (the
// --worker-config flag). When path is empty it falls back to the user-level
// default <config-dir>/worker.yaml (config.UserWorkerConfigPath) — so a worker
// launched from a fixed config home needs no flag. There is still no current-dir
// discovery chain (the worker home is the config dir, not the cwd).
func loadWorkerConfig(path string) (*config.WorkerConfig, error) {
	if path == "" {
		def, err := config.UserWorkerConfigPath()
		if err != nil {
			return nil, fmt.Errorf("worker requires --worker-config <worker.yaml> (default path unresolved: %w)", err)
		}
		path = def
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read worker config %s: %w", path, err)
	}
	return config.DecodeWorkerConfig(path, data)
}

// workerConfigToConfig maps a WorkerConfig onto the server-shaped config.Config
// so buildCore can assemble the worker's local job service. The worker has no
// server.workers / token / web console; its hub singleton stays idle (no worker
// runners are configured locally).
//
// It is a pure STRUCTURE mapping and must stay one: it does NOT detect agent CLIs and
// does NOT merge the built-in agent templates (P2 T0-B). That merge belongs to
// agent.Resolve, invoked exactly once per config snapshot by core.Build / core.ReloadWith,
// both of which every caller here runs immediately afterwards. Merging here as well
// would (a) probe the host twice per startup and (b) hand Build a config whose injected
// keys already exist — which Build would read as operator declarations and promote to
// un-gated escape hatches, leaving the detect gate effective only on the first pass.
func workerConfigToConfig(wc *config.WorkerConfig) *config.Config {
	cfg := &config.Config{
		Storage:  wc.Storage,
		Projects: wc.Projects,
		Agents:   wc.Agents,
		Runners:  wc.Runners,
		// CFG-16: the job service renders cfg.Tools into the prompt on whichever
		// machine runs the job, so the worker's own declaration lands here.
		Tools: wc.Tools,
	}
	// Pin the worker's metadata db to its id-namespaced path (<config-dir>/worker/
	// <worker-id>.db by default) so it never collides with a serve's gofer.db in a
	// shared config dir; an explicit db_path / root is honoured (ResolveWorkerDBPath).
	cfg.Storage.DBPath = cfg.ResolveWorkerDBPath(wc.WorkerID)
	// Defaults (result subdirs / nil maps) so the local store + registries behave
	// identically to a serve process.
	config.ApplyDefaults(cfg)
	return cfg
}

// workerPolicyCachePath is the last-known-good policy cache file for a worker
// (<config-dir>/run/worker-<id>.policy.json). It is where a POLICY worker persists the
// applied policy so a restart with an unreachable server keeps its projects (T5-F);
// the T6 CLI reads the same path.
func workerPolicyCachePath(workerID string) string {
	return config.RuntimeFilePath("run", "worker-"+workerID+".policy.json")
}

// initialWorkerConfig builds the worker's STARTUP config per mode (T5-A), returning
// the config, the projects to advertise on the first register, and the policy to seed
// as the in-memory last-known-good (POLICY cold start from cache; nil otherwise). It
// logs the migration/error hints that the three-state model requires.
func initialWorkerConfig(mode workerMode, wc *config.WorkerConfig, cachePath string) (*config.Config, []string, *wsproto.Policy) {
	switch mode {
	case modePolicy:
		if len(wc.Projects) > 0 {
			slog.Warn("worker in policy mode ignores its local projects (the server pushes policy); delete `projects:` from worker.yaml",
				"worker_id", wc.WorkerID, "ignored_projects", len(wc.Projects))
		}
		p, rerr := worker.ReadPolicyCacheFile(cachePath, wc.WorkerID)
		if rerr != nil {
			slog.Warn("worker ignoring unusable policy cache; starting with no projects until a policy arrives",
				"worker_id", wc.WorkerID, "err", rerr)
		}
		if p != nil {
			cfg, _ := projectPolicy(wc, *p)
			slog.Info("worker recovered last-known-good policy from cache",
				"worker_id", wc.WorkerID, "rev", p.Rev, "projects", len(cfg.Projects))
			return cfg, mapKeys(cfg.Projects), p
		}
		// No usable cache: start empty (the projection of an empty policy) — the worker
		// registers with zero projects and converges once the server pushes one.
		cfg, _ := projectPolicy(wc, wsproto.Policy{})
		return cfg, nil, nil
	case modeEmpty:
		slog.Error("worker has neither roots (policy mode) nor projects (legacy) — it will run no jobs",
			"worker_id", wc.WorkerID)
		return workerConfigToConfig(wc), nil, nil
	default: // modeLegacy
		slog.Warn("worker running in legacy local-projects mode; migrate by adding `roots:` and letting the server push policy",
			"worker_id", wc.WorkerID, "projects", len(wc.Projects))
		cfg := workerConfigToConfig(wc)
		return cfg, mapKeys(wc.Projects), nil
	}
}

// resolveWorkerToken resolves the hub Bearer token from the server_link (env var
// takes precedence over a literal token).
func resolveWorkerToken(link config.WorkerServerLink) string {
	if link.TokenEnv != "" {
		if v := os.Getenv(link.TokenEnv); v != "" {
			return v
		}
	}
	return link.Token
}

// wsDialURLs normalises the hub URL list for dialing (C7 multi-address). Each
// ws:// or wss:// URL passes through; a bare http(s):// is left as-is
// (coder/websocket.Dial accepts http/https too). The order is preserved — the
// client rotates through them on connect failure.
func wsDialURLs(urls []string) []string {
	out := make([]string, len(urls))
	copy(out, urls)
	return out
}

// msToDuration converts a milliseconds config value to a Duration (<= 0 → 0, the
// client then applies its default).
func msToDuration(ms int) time.Duration {
	if ms <= 0 {
		return 0
	}
	return time.Duration(ms) * time.Millisecond
}

// secToDuration converts a seconds config value to a Duration (<= 0 → 0, the
// client then applies its default).
func secToDuration(sec int) time.Duration {
	if sec <= 0 {
		return 0
	}
	return time.Duration(sec) * time.Second
}

// mapKeys returns the keys of a project map (for the register capability hint).
func mapKeys(m map[string]config.ProjectConfig) []string {
	if len(m) == 0 {
		return nil
	}
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// resolvedAgentKeys returns every agent key the worker can ACTUALLY run: the keys
// declared in its config PLUS the built-in exec agent, which agent.ResolveAgent
// makes available even when undeclared (agent.ExecAgentKey). Reporting only the raw
// config map would under-report the canonical exec-only worker — whose agents block
// is typically absent entirely — and the hub now treats this report as authoritative
// for validation/routing. Sorted for a stable report (Go map iteration is not).
func resolvedAgentKeys(cfg *config.Config) []string {
	seen := map[string]bool{agent.ExecAgentKey: true}
	if cfg != nil {
		for k := range cfg.Agents {
			seen[k] = true
		}
	}
	out := make([]string, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// agentKeys returns the worker's runnable agent keys for the register frame's
// back-compat key list (Register.Agents). It is the same key set as agentBriefs so
// the two never drift.
func agentKeys(cfg *config.Config) []string { return resolvedAgentKeys(cfg) }

// agentBriefs builds the TYPED capability report the worker sends on register
// (wsproto.Register.AgentCaps): the hub/UI needs each agent's type + interactive
// flag, not just its key, and the worker is the authority for its own agents.
//
// It resolves each key through agent.ResolveAgent — the SAME resolution the worker's
// job service applies when it re-validates a dispatch — rather than reading the raw
// config map. That is what makes the report true: the built-in exec agent is included
// even when undeclared, and a bare `exec:` block with no explicit `type:` is reported
// with its normalised Type (agent.TypeExec), not an empty string.
//
// detected (the result of the one resolve pass this cfg came out of) fills the
// DISPLAY-ONLY availability/version. It NEVER filters: a key present in the resolved
// config is advertised even when its probe failed — see workerCaps and
// wsproto.AgentBrief.Available. A key absent from detected keeps Available nil
// (unknown), which is exactly what an old worker reports.
func agentBriefs(cfg *config.Config, detected map[string]agent.DetectResult) []wsproto.AgentBrief {
	keys := resolvedAgentKeys(cfg)
	out := make([]wsproto.AgentBrief, 0, len(keys))
	for _, k := range keys {
		ac, ok := agent.ResolveAgent(cfg, k)
		if !ok {
			continue
		}
		batch, interactive := agent.Modes(ac)
		b := wsproto.AgentBrief{Key: k, Type: ac.Type, Interactive: interactive, Batch: batch}
		if res, probed := detected[k]; probed {
			avail := res.Available
			b.Available = &avail
			b.Version = res.Version
		}
		out = append(out, b)
	}
	return out
}

// workerRoots is the roots mapping of the worker.yaml most recently loaded (at
// start and on every reload); the heartbeat reads it without touching the disk.
var workerRoots atomic.Pointer[[]config.WorkerRoot]

func setWorkerRoots(roots []config.WorkerRoot) {
	cp := append([]config.WorkerRoot(nil), roots...)
	workerRoots.Store(&cp)
}

// workerDirsFn adapts the running core to the worker's heartbeat directory
// report: the roots mapping plus, per served project, the path this process
// executes in (Config.ExecPath — the same view dispatch uses).
func workerDirsFn(cr *core.Core) worker.DirsFunc {
	return func() ([]config.WorkerRoot, map[string]string) {
		var roots []config.WorkerRoot
		if p := workerRoots.Load(); p != nil {
			roots = *p
		}
		projects := workerProjectDirs(cr.Config())
		return roots, projects
	}
}

// workerProjectDirs maps each project this worker may run (project.AllowsLocalRunner —
// the admission predicate) to the path it executes in; projects reserved for other
// runners are left out, their paths belong to another machine.
func workerProjectDirs(cfg *config.Config) map[string]string {
	projects := make(map[string]string, len(cfg.Projects))
	for key, proj := range cfg.Projects {
		if !project.AllowsLocalRunner(proj.AllowedRunners) {
			continue
		}
		projects[key] = cfg.ExecPath(proj)
	}
	return projects
}

// warnSharedServerBinary prints a warning (never an error) when this process runs
// from the managed server's registered program file: a later worker self-upgrade
// would replace the file the server is running from, so it is refused.
func warnSharedServerBinary(c *gcli.Command) {
	exe, err := os.Executable()
	if err != nil {
		return
	}
	if _, shared := servicemgr.FindServerUsingExe(exe); shared {
		c.Printf("%s\n", cliText("cli.worker.upgrade.shared_binary_warn", "exe", exe))
	}
}
