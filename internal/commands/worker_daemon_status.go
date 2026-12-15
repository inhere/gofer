package commands

import (
	"errors"
	"os"
	"path/filepath"

	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/daemon"
)

// inspectWorkerDaemonStatus fills state with the unmanaged `worker -d` process
// found through its pidfile (<config-dir>/run/worker-<id>.pid), the same file
// `worker stop` reads. It is only called when no OS service registration exists.
func inspectWorkerDaemonStatus(configDir, id string, state *workerServiceState) {
	pidPath := workerPIDFile(id)
	pid, err := daemon.ReadPIDFile(pidPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return
		}
		state.Background, state.DaemonStale, state.PIDFile = true, true, pidPath
		return
	}
	state.Background, state.PIDFile, state.PID = true, pidPath, pid
	if pid <= 0 || !daemonProcessAlive(pid) {
		state.DaemonStale = true
		return
	}
	state.Active, state.Verified = true, true
	state.LogFile = workerDaemonLogPath(configDir, id)
}

// workerDaemonLogPath resolves the log file a `worker -d` process writes, with the
// same precedence as runWorker: worker.yaml log.file, then log.dir/worker-<id>.log,
// then the default <config-dir>/run/worker-<id>.log.
func workerDaemonLogPath(configDir, id string) string {
	if wc, err := loadWorkerConfig(filepath.Join(configDir, config.WorkerConfigFileName)); err == nil && wc != nil {
		if wc.Log.File != "" {
			if resolved, err := config.ResolveLocalPath("log.file", wc.Log.File); err == nil && resolved != "" {
				return resolved
			}
			return wc.Log.File
		}
		if wc.Log.Dir != "" {
			if dir, err := config.ResolveLocalPath("log.dir", wc.Log.Dir); err == nil && dir != "" {
				return filepath.Join(dir, "worker-"+id+".log")
			}
		}
	}
	return workerLogFile(id)
}

// workerBackgroundLines renders the extra rows of an unmanaged `worker -d` status:
// the mode line, the log path and the stale pidfile hint.
func workerBackgroundLines(state workerServiceState) []string {
	if !state.Background {
		return nil
	}
	if state.DaemonStale {
		if state.PID > 0 {
			return []string{cliText("cli.worker.service.daemon_stale", "file", state.PIDFile, "pid", state.PID)}
		}
		return []string{cliText("cli.worker.service.daemon_stale_unreadable", "file", state.PIDFile)}
	}
	lines := []string{cliText("cli.worker.service.background_mode")}
	if state.PIDFile != "" {
		lines = append(lines, cliText("cli.worker.service.daemon_pidfile", "file", state.PIDFile))
	}
	if state.LogFile != "" {
		lines = append(lines, cliText("cli.worker.service.daemon_log", "file", state.LogFile))
	}
	return lines
}
