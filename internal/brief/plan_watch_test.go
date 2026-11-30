package brief

import (
	"testing"
	"time"

	"github.com/inhere/gofer/internal/client"
	"github.com/inhere/gofer/internal/i18n"
)

// TestPlanSectionWatchFact: a watched plan reads 「观察中 · 到 <日期> · <原因>」, a plain
// pause keeps the old 「已暂停」.
func TestPlanSectionWatchFact(t *testing.T) {
	until := time.Date(2026, 12, 5, 12, 0, 0, 0, time.Local).Unix()
	sec := planSection(i18n.ZhCN, client.Plan{PlanID: "p1", Status: "open", Paused: true, PausedUntil: until, PausedReason: "看发布"})
	if got := sec.Lines[len(sec.Lines)-1]; got != "观察中 · 到 2026-12-05 · 看发布" {
		t.Fatalf("watch line = %q", got)
	}
	sec = planSection(i18n.ZhCN, client.Plan{PlanID: "p1", Status: "open", Paused: true})
	if got := sec.Lines[len(sec.Lines)-1]; got != "已暂停" {
		t.Fatalf("plain pause line = %q, want 已暂停", got)
	}
}
