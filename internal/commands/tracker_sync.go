package commands

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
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

func tryAutoSync(c *gcli.Command, s *tracker.Store) {
	_ = c
	cfg, err := s.ReadConfig()
	if err != nil || !cfg.AutoSync {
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
