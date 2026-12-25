package job

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/gookit/goutil/x/assert"
	"github.com/inhere/gofer/internal/testutil/testcmd"
	"github.com/inhere/gofer/internal/testutil/wait"
)

func TestRunCmdWithIdleWatchdog(t *testing.T) {
	t.Parallel()
	bin := testcmd.Path(t)

	t.Run("terminates silent command after idle window", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), wait.Timeout(t, 5*time.Second))
		defer cancel()
		start := time.Now()
		_, _, err := runCmdWithIdleWatchdog(ctx, t.TempDir(), nil, 150*time.Millisecond, bin, "sleep", "5s")
		elapsed := time.Since(start)
		assert.Err(t, err)
		assert.Contains(t, err.Error(), "stalled: no output for 150ms")
		assert.True(t, elapsed < wait.Timeout(t, 3*time.Second), "expected watchdog to kill well before 5s sleep, took %s", elapsed)
	})

	t.Run("active output resets idle timer until normal exit", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), wait.Timeout(t, 10*time.Second))
		defer cancel()
		// 8 lines spaced 150ms apart (~1.05s total) must survive a 600ms idle window:
		// total duration > idle window proves output resets the timer, while 600ms leaves
		// headroom for process startup under heavy parallel / -race load.
		idle := wait.Timeout(t, 600*time.Millisecond)
		step := idle / 4
		out, _, err := runCmdWithIdleWatchdog(ctx, t.TempDir(), nil, idle, bin, "stdout-lines", "step", "8", step.String())
		assert.NoErr(t, err)
		assert.Contains(t, out, "step")
	})

	t.Run("preserves stderr tail on non-zero exit", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), wait.Timeout(t, 5*time.Second))
		defer cancel()
		_, tail, err := runCmdWithIdleWatchdog(ctx, t.TempDir(), nil, wait.Timeout(t, time.Second), bin, "stderr-exit", "1", "fatal: remote hung up")
		assert.Err(t, err)
		assert.Contains(t, tail, "fatal: remote hung up")
	})

	t.Run("tailBuffer retains only trailing cap bytes", func(t *testing.T) {
		tb := newTailBuffer(10)
		_, err := tb.Write([]byte("0123456789"))
		assert.NoErr(t, err)
		_, err = tb.Write([]byte("abcd"))
		assert.NoErr(t, err)
		assert.Eq(t, "456789abcd", tb.String())
		_, err = tb.Write([]byte(strings.Repeat("z", 15)))
		assert.NoErr(t, err)
		assert.Eq(t, strings.Repeat("z", 10), tb.String())
	})
}
