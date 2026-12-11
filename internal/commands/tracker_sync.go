package commands

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/gookit/gcli/v3"
	"github.com/inhere/gofer/internal/client"
	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/tracker"
)

// autoSyncTimeout bounds the sync a write command runs behind the user's back
// (issue create / update / close, memory set …): 5s because a busy server often
// needs longer than 2s, while a failure is only reported and never blocks the
// command.
const autoSyncTimeout = 5 * time.Second

var (
	// autoSyncNotice is where the "auto_sync is off" hint goes: stderr, so a --json
	// payload on stdout stays parseable. Tests swap it for a buffer.
	autoSyncNotice io.Writer = os.Stderr
	autoSyncHintMu sync.Mutex
	// autoSyncHinted remembers the trackers already announced in this process, so a
	// command that writes several records says it once.
	autoSyncHinted = map[string]bool{}
)

func tryAutoSync(c *gcli.Command, s *tracker.Store) {
	_ = c
	cfg, err := s.ReadConfig()
	if err != nil {
		return
	}
	if !cfg.AutoSync {
		// auto_sync=false used to be a silent return, so a tracker whose config kept the
		// value (every one imported by the offline transfer, gofer-00cy) stopped reaching
		// the server after each write without a word. Say it once; never block the write.
		noteAutoSyncOff(s)
		return
	}
	cli, err := trackerClient()
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), autoSyncTimeout)
	defer cancel()
	report, err := tracker.SyncHTTPWithToken(ctx, s, strings.TrimRight(cli.BaseURL(), "/"), cli.Token())
	if err != nil {
		// The write already landed locally, so the command still succeeds; but the
		// change is server-invisible until a sync runs, which is what the message
		// says (and which command fixes it).
		fmt.Fprintln(os.Stderr, cliText("cli.repo.sync.failed", "error", err))
		return
	}
	if report.RepairedToServer > 0 || report.RepairedToLocal > 0 || len(report.Unresolved) > 0 {
		fmt.Fprintln(os.Stderr, "sync:", report.Summary)
	}
}

func trackerClient() (*client.Client, error) {
	return newClient(config.InputCfgFile, os.Getenv("GOFER_SERVER_ADDR"), os.Getenv("GOFER_SERVER_TOKEN"))
}

// noteAutoSyncOff prints the one-line notice that this tracker does not sync by itself.
// It is limited to once per process and tracker, and only when a server is configured
// (without one there is nothing the write could have reached).
func noteAutoSyncOff(s *tracker.Store) {
	if !autoSyncServerConfigured() {
		return
	}
	autoSyncHintMu.Lock()
	seen := autoSyncHinted[s.Dir]
	autoSyncHinted[s.Dir] = true
	autoSyncHintMu.Unlock()
	if seen {
		return
	}
	fmt.Fprintln(autoSyncNotice, cliText("cli.repo.sync.auto_off", "config", filepath.Join(s.Dir, "config.yaml"), "cmd", autoSyncCommand(s)))
}

// autoSyncServerConfigured reports whether this machine names a gofer server for write
// commands: an explicit GOFER_SERVER_ADDR, or a client config file that exists. A config
// path that merely got defaulted would name an address nobody serves, and the hint would
// be noise on a machine that never had a server.
func autoSyncServerConfigured() bool {
	if strings.TrimSpace(os.Getenv("GOFER_SERVER_ADDR")) != "" {
		return true
	}
	path, err := config.Resolve(config.InputCfgFile)
	if err != nil || path == "" {
		return false
	}
	_, statErr := os.Stat(path)
	return statErr == nil
}

// autoSyncCommand is the command that pushes this tracker: the global memory copy has
// its own sync; a repository tracker uses `gofer repo sync`.
func autoSyncCommand(s *tracker.Store) string {
	if dir, err := config.ConfigDir(); err == nil && filepath.Join(dir, tracker.GlobalDirName) == s.Dir {
		return "gofer memory sync --global"
	}
	return "gofer repo sync"
}

// globalMemoryStore opens this machine's copy of the global memories
// (<config-dir>/tracker, gofer-j6qn). A copy that never synced pulls the server's
// memories first (best effort), so a new machine does not start empty.
func globalMemoryStore() (*tracker.Store, error) {
	s, err := openGlobalMemoryStore()
	if err != nil {
		return nil, err
	}
	if !s.SyncedBefore() {
		if _, err := syncGlobalMemories(s, 5*time.Second); err != nil && !errors.Is(err, errNoServer) {
			fmt.Fprintln(os.Stderr, "global memories: first sync with the server failed (using the local copy):", err)
		}
	}
	return s, nil
}

// errNoServer is a sync that had no server to talk to.
var errNoServer = errors.New("no gofer server configured")

// syncGlobalMemories syncs the global copy with the server within timeout.
func syncGlobalMemories(s *tracker.Store, timeout time.Duration) (tracker.SyncReport, error) {
	cli, err := trackerClient()
	if err != nil || cli.BaseURL() == "" {
		return tracker.SyncReport{}, errNoServer
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return tracker.SyncHTTPWithToken(ctx, s, strings.TrimRight(cli.BaseURL(), "/"), cli.Token())
}

// jobCredentialEnv reports whether this CLI runs inside a gofer job (its credential
// is the job's own).
func jobCredentialEnv() bool { return strings.TrimSpace(os.Getenv(config.EnvJobToken)) != "" }

// openGlobalMemoryStore opens the global copy without syncing it.
func openGlobalMemoryStore() (*tracker.Store, error) {
	dir, err := config.ConfigDir()
	if err != nil {
		return nil, fmt.Errorf("locate the gofer config directory: %w", err)
	}
	return tracker.OpenGlobal(filepath.Join(dir, tracker.GlobalDirName))
}

// localGlobalMemories reads the global memories from this machine's copy, with no
// network (session prime, hooks, brief). A copy that never synced and holds nothing
// returns tracker.ErrGlobalNotSynced, so the caller can ask the server instead.
func localGlobalMemories() ([]tracker.Memory, error) {
	s, err := openGlobalMemoryStore()
	if err != nil {
		return nil, err
	}
	return localGlobalMemoriesFrom(s)
}

func localGlobalMemoriesFrom(s *tracker.Store) ([]tracker.Memory, error) {
	items, err := s.ReadMemories()
	if err != nil {
		return nil, err
	}
	if len(items) == 0 && !s.SyncedBefore() {
		return nil, tracker.ErrGlobalNotSynced
	}
	return items, nil
}
