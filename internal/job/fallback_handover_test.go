package job

import (
	"fmt"
	"testing"

	"github.com/gookit/goutil/x/assert"
	"github.com/inhere/gofer/internal/i18n"
)

func TestFallbackHandoverNote(t *testing.T) {
	t.Parallel()

	t.Run("empty snapshot leaves prompt byte-identical", func(t *testing.T) {
		orig := "implement feature X"
		got := appendFallbackHandover(i18n.ZhCN, orig, JobResult{ID: "job-empty"})
		assert.Eq(t, orig, got)
	})

	t.Run("assembles bounded commits, uncommitted files, and redacted report excerpt", func(t *testing.T) {
		files := make([]string, 0, 18)
		for i := 0; i < 18; i++ {
			files = append(files, fmt.Sprintf("pkg/file_%02d.go", i))
		}
		snap := JobResult{
			ID: "job-prev-1",
			Commits: []Commit{
				{SHA: "abcdef1234567890", Subject: "feat: add parser"},
				{SHA: "1234567890abcdef", Subject: "test: add cases"},
			},
			UncommittedFiles: files,
			UncommittedCount: 25,
			ResultJSON:       `{"summary":"finished step 1; token=ghp_123456789012345678901234567890123456"}`,
		}
		got := appendFallbackHandover(i18n.EN, "finish task", snap)
		assert.Contains(t, got, "Previous run handover (job job-prev-1, code-assembled):")
		assert.Contains(t, got, "Commits produced (2): abcdef12 feat: add parser; 12345678 test: add cases")
		assert.Contains(t, got, "Uncommitted modified files (25):")
		assert.Contains(t, got, "pkg/file_14.go (+10)")
		assert.NotContains(t, got, "pkg/file_15.go")
		assert.Contains(t, got, "Previous report excerpt: finished step 1")
		assert.NotContains(t, got, "ghp_123456789012345678901234567890123456")
	})

	t.Run("falls back to diff summary when uncommitted file list is empty", func(t *testing.T) {
		snap := JobResult{
			ID:           "job-prev-2",
			DiffSummary:  " internal/a.go | 12 +++++++-----\n 1 file changed",
			ResultReason: "stopped after partial migration",
		}
		got := fallbackHandoverNote(i18n.ZhCN, snap)
		assert.Contains(t, got, "上一轮进度交接（job job-prev-2，代码自动汇编）：")
		assert.Contains(t, got, "改动统计：internal/a.go | 12 +++++++----- 1 file changed")
		assert.Contains(t, got, "上一轮汇报摘录：stopped after partial migration")
	})
}
