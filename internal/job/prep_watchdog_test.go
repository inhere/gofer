package job

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/gookit/goutil/x/assert"
	"github.com/inhere/gofer/internal/testutil/testcmd"
)

func TestRunCmdWithIdleWatchdog(t *testing.T) {
	t.Parallel()
	bin := testcmd.Path(t)

	t.Run("terminates silent command after idle window", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		start := time.Now()
		_, _, err := runCmdWithIdleWatchdog(ctx, t.TempDir(), nil, 150*time.Millisecond, bin, "sleep", "5s")
		elapsed := time.Since(start)
		assert.Err(t, err)
		assert.Contains(t, err.Error(), "stalled: no output for 150ms")
		assert.True(t, elapsed < 3*time.Second, "expected watchdog to kill well before 5s sleep, took %s", elapsed)
	})

	t.Run("active output resets idle timer until normal exit", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		// 6 lines spaced 45ms apart (~270ms total) must survive a 160ms idle window.
		out, _, err := runCmdWithIdleWatchdog(ctx, t.TempDir(), nil, 160*time.Millisecond, bin, "stdout-lines", "step", "6", "45ms")
		assert.NoErr(t, err)
		assert.Contains(t, out, "step")
	})

	t.Run("preserves stderr tail on non-zero exit", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, tail, err := runCmdWithIdleWatchdog(ctx, t.TempDir(), nil, time.Second, bin, "stderr-exit", "1", "fatal: remote hung up")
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
