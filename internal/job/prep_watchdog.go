package job

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/inhere/gofer/internal/procattr"
)

const (
	prepIdleTailBytes = 4096
	prepKillGrace     = 5 * time.Second
)

// Prep-phase idle-output watchdog budgets (gofer-0hnb). Package vars so tests can
// shorten them (G052); production values stay conservative so normal checkouts and
// fetches never trip falsely while hung credential prompts or stalled remotes fail
// fast with the last output preserved.
var (
	prepFetchIdleTimeout       = 60 * time.Second
	prepWorktreeAddIdleTimeout = 120 * time.Second
)

// tailBuffer is a concurrency-safe io.Writer that retains at most capBytes of the
// trailing bytes written to it.
type tailBuffer struct {
	mu       sync.Mutex
	capBytes int
	buf      []byte
}

func newTailBuffer(capBytes int) *tailBuffer {
	if capBytes <= 0 {
		capBytes = prepIdleTailBytes
	}
	return &tailBuffer{capBytes: capBytes}
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(p) >= t.capBytes {
		t.buf = append(t.buf[:0], p[len(p)-t.capBytes:]...)
		return len(p), nil
	}
	over := len(t.buf) + len(p) - t.capBytes
	if over > 0 {
		copy(t.buf, t.buf[over:])
		t.buf = t.buf[:len(t.buf)-over]
	}
	t.buf = append(t.buf, p...)
	return len(p), nil
}

func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.buf)
}

type prepActivityWriter struct {
	dst      io.Writer
	activity chan<- struct{}
}

func (w prepActivityWriter) Write(p []byte) (int, error) {
	if len(p) > 0 {
		select {
		case w.activity <- struct{}{}:
		default:
		}
	}
	return w.dst.Write(p)
}

// runCmdWithIdleWatchdog executes a prep command with an optional idle-output watchdog.
// Whenever stdout or stderr produces bytes, the idle timer resets. If idleTimeout elapses
// without output, the command context is cancelled and an error starting with
// "stalled: no output for ..." is returned along with the trailing output bytes.
func runCmdWithIdleWatchdog(ctx context.Context, dir string, env []string, idleTimeout time.Duration, name string, args ...string) (string, string, error) {
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	cmd := exec.CommandContext(runCtx, name, args...)
	procattr.Background(cmd)
	cmd.Dir = dir
	cmd.Env = env

	var stdoutBuf bytes.Buffer
	stderrTail := newTailBuffer(prepIdleTailBytes)
	stdoutTail := newTailBuffer(prepIdleTailBytes)
	activity := make(chan struct{}, 1)

	cmd.Stdout = prepActivityWriter{dst: io.MultiWriter(&stdoutBuf, stdoutTail), activity: activity}
	cmd.Stderr = prepActivityWriter{dst: stderrTail, activity: activity}

	if err := cmd.Start(); err != nil {
		return "", "", err
	}

	done := make(chan error, 1)
	go func() {
		done <- cmd.Wait()
	}()

	var waitErr error
	stalled := false
	if idleTimeout <= 0 {
		waitErr = <-done
	} else {
		timer := time.NewTimer(idleTimeout)
		defer timer.Stop()
	loop:
		for {
			select {
			case waitErr = <-done:
				break loop
			case <-activity:
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				timer.Reset(idleTimeout)
			case <-timer.C:
				stalled = true
				cancel()
				select {
				case waitErr = <-done:
				case <-time.After(prepKillGrace):
				}
				break loop
			}
		}
	}

	tail := strings.TrimSpace(stderrTail.String())
	if tail == "" {
		tail = strings.TrimSpace(stdoutTail.String())
	}
	if stalled {
		suffix := ""
		if tail != "" {
			suffix = ": " + tail
		}
		return strings.TrimSpace(stdoutBuf.String()), tail, fmt.Errorf(
			"stalled: no output for %s (%s %s)%s", idleTimeout, name, strings.Join(args, " "), suffix,
		)
	}
	return strings.TrimSpace(stdoutBuf.String()), tail, waitErr
}

// gitOutWatchdog runs git with an idle-output watchdog (idleTimeout <= 0 disables the
// idle watchdog and relies solely on ctx). Error formatting matches gitOut so callers
// like isWorktreeRaceError keep working unchanged.
func gitOutWatchdog(ctx context.Context, dir string, idleTimeout time.Duration, args ...string) (string, error) {
	out, tail, err := runCmdWithIdleWatchdog(ctx, dir, gitOutEnv(), idleTimeout, "git", args...)
	if err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return "", err
		}
		if strings.HasPrefix(err.Error(), "stalled: ") {
			return "", err
		}
		msg := tail
		if msg == "" {
			msg = err.Error()
		}
		return "", fmt.Errorf("git %s: %s", strings.Join(args, " "), msg)
	}
	return out, nil
}
