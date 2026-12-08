// Package local implements the in-process (local host) runner. It executes the
// resolved command as a child process via exec.CommandContext and streams its
// stdout/stderr straight into the writers the job service provides. See plan
// §6.3 (Stdout/Stderr local-only convention) and §9 (P4).
package local

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/inhere/gofer/internal/procattr"
	"github.com/inhere/gofer/internal/proctree"
	"github.com/inhere/gofer/internal/runner"
	"github.com/inhere/gofer/internal/util"
)

// Name is the runner identifier ("local").
const Name = "local"

// stdioWaitDelay bounds how long cmd.Wait blocks on stdout/stderr copy after the
// process exits. When Stdout/Stderr are not *os.File (e.g. the C4 rotation-aware
// log writer), os/exec wires them through an OS pipe + copy goroutine; a killed
// process whose orphaned grandchildren still hold the pipe's write end would
// otherwise block Wait until they exit. WaitDelay forces Wait to return shortly
// after the process exits, closing the pipe so the job reaches a terminal state
// promptly (matches the previous *os.File fast-path behaviour for cancel/timeout).
const stdioWaitDelay = 2 * time.Second

// Runner runs commands as local child processes.
type Runner struct{}

// New returns a local runner.
func New() *Runner { return &Runner{} }

// Name implements runner.Runner.
func (r *Runner) Name() string { return Name }

// Run executes req.Command with req.Args under ctx.
//
//   - The working directory is req.WorkDir (the job service passes a SafeJoin'd
//     absolute host path).
//   - The environment is the process env (os.Environ) with req.Env layered on
//     top, so agent-configured vars override inherited ones.
//   - Stdout/Stderr are wired directly to the provided writers (the job
//     service's stdout.log / stderr.log files) for live streaming.
//
// Exit handling: a zero exit yields ExitCode 0. A non-zero process exit is read
// from *exec.ExitError. A context cancel/timeout surfaces as a non-zero exit
// with Err set to ctx.Err(); the job service inspects the context reason to
// distinguish cancelled vs timeout. A failure to start the process returns a
// synthetic exit code (-1) with the start error.
func (r *Runner) Run(ctx context.Context, req runner.Request) runner.Result {
	cmd := exec.CommandContext(ctx, req.Command, req.Args...)
	procattr.Background(cmd)
	cmd.Dir = req.WorkDir
	cmd.Env = util.EnvironWithout(req.EnvDeny, req.EnvAllow, req.Env)
	cmd.Stdout = req.Stdout
	cmd.Stderr = req.Stderr
	if req.Stdin != "" {
		cmd.Stdin = strings.NewReader(req.Stdin)
	}
	// Bound the post-exit wait on pipe copy goroutines so an orphaned descendant
	// holding the stdout/stderr pipe cannot wedge Wait (see stdioWaitDelay).
	cmd.WaitDelay = stdioWaitDelay
	// F12: contain the command's whole process tree, so a cancel/timeout kills the
	// descendants too instead of leaving orphans behind (proven by
	// TestLocalCancelKillsProcessTree: the survivor held the job's own log file).
	tree, killTree := containment(req, cmd.Path)
	tree.Configure(cmd)
	defer tree.Release()

	if err := cmd.Start(); err != nil {
		return runner.Result{ExitCode: -1, Err: err}
	}
	if err := tree.Attach(cmd); err != nil {
		slog.Warn("local runner: cannot contain the process tree", "pid", cmd.Process.Pid, "err", err)
	}
	if req.OnProcessStarted != nil {
		req.OnProcessStarted(cmd.Process.Pid)
	}
	err := cmd.Wait()

	// A ctx that ended is a kill: exec.CommandContext killed the direct child, and the
	// tree kill finishes the job — no descendant of a cancelled/timed-out job may
	// survive it. A command that exited on its own is left alone (whatever it detached
	// deliberately is not ours to kill).
	if killTree && ctx.Err() != nil {
		tree.Kill()
	}
	if err == nil {
		return runner.Result{ExitCode: 0}
	}

	// Prefer the context error so the job service can classify timeout/cancel
	// regardless of how the killed process surfaced (it usually appears as an
	// ExitError with a non-zero code on Linux).
	if ctxErr := ctx.Err(); ctxErr != nil {
		code := -1
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			code = exitErr.ExitCode()
		}
		return runner.Result{ExitCode: code, Err: ctxErr}
	}

	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		// Process ran and exited non-zero; not a runner-level error.
		return runner.Result{ExitCode: exitErr.ExitCode()}
	}

	// gofer-uyou: the command exited on its own, but a descendant still held its
	// stdout/stderr when WaitDelay ran out (os/exec then closed the pipes). The exit
	// status is the command's own; only output written after that moment is lost, so
	// say so instead of failing a job whose answer is complete.
	if errors.Is(err, exec.ErrWaitDelay) && cmd.ProcessState != nil {
		note := "gofer: the command exited, but a process it started kept the output open; output written after the exit was not captured"
		if req.AllowDetach {
			note = "gofer: the command exited, but a background process it started still holds the job's output pipe; redirect that process's output to a file (output written after the exit was not captured)"
		}
		writeRunnerNote(req.Stderr, note)
		return runner.Result{ExitCode: cmd.ProcessState.ExitCode()}
	}

	// Could not start (command not found, bad cwd, etc.).
	return runner.Result{ExitCode: -1, Err: err}
}

// containment decides how the command's process tree is held. Normally it is contained
// (Windows job object, unix process group) and killed with a cancelled / timed-out job.
// With req.AllowDetach the descendants must outlive the job: Windows builds no job
// object (closing its handle would end them), unix still gives the command its own
// process group (so it is not in the server's group) but never signals it. The returned
// tree is nil-safe on every platform.
func containment(req runner.Request, path string) (tree *proctree.Tree, kill bool) {
	if req.AllowDetach {
		if runtime.GOOS == "windows" {
			return nil, false
		}
		return proctree.New(), false
	}
	if selfDetaching(path) {
		return proctree.NewAllowBreakaway(), true
	}
	return proctree.New(), true
}

// writeRunnerNote appends one line to the job's stderr (best effort).
func writeRunnerNote(w io.Writer, line string) {
	if w != nil {
		_, _ = io.WriteString(w, line+"\n")
	}
}

// selfDetaching reports whether a job's command is gofer itself. Only then may its
// descendants break away from the job's containment on Windows: `gofer serve upgrade`
// starts an upgrade helper and `gofer worker -d` a daemon, both meant to outlive the job.
// Anything else — a shell, an agent, a dev server — stays contained, so a timeout or a
// cancel ends all of it (the MSYS runtime behind Git Bash breaks away whenever allowed).
func selfDetaching(path string) bool {
	// Either separator: the decision must not depend on which OS reads the path.
	name := strings.ToLower(path[strings.LastIndexAny(path, `/\`)+1:])
	return strings.TrimSuffix(name, ".exe") == "gofer"
}
