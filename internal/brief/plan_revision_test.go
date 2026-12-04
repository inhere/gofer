package brief

// plan_revision_test.go pins how a sent-back plan item reads in `plan brief` / `issue brief`
// (design docs/design/2026-12-04-handoff-reliability-design.md §R1): the item says 「已打回」
// instead of nothing generic, and names the items that took its place — the one thing a
// reader needs, since its own status says nothing about whether the work is still moving.

import (
	"strings"
	"testing"

	"github.com/inhere/gofer/internal/client"
	"github.com/inhere/gofer/internal/i18n"
)

func TestTodoLineNamesTheReplacementsOfASentBackItem(t *testing.T) {
	todos := []client.Todo{
		{TodoID: "t1", Title: "原来的做法", Status: "revision"},
		{TodoID: "t2", Title: "补上缺失的测试", Status: "pending", Revises: "t1"},
		{TodoID: "t3", Title: "重新实现", Status: "pending", Revises: "t1"},
		{TodoID: "t4", Title: "普通条目", Status: "pending"},
	}

	zh := todoLine(i18n.ZhCN, todos[0], todos)
	if !strings.Contains(zh, "[已打回] 原来的做法") || !strings.Contains(zh, "接替项：补上缺失的测试, 重新实现") {
		t.Errorf("zh line = %q", zh)
	}
	en := todoLine(i18n.EN, todos[0], todos)
	if !strings.Contains(en, "[sent back] 原来的做法") || !strings.Contains(en, "replaced by: 补上缺失的测试, 重新实现") {
		t.Errorf("en line = %q", en)
	}

	// An ordinary item keeps the server's own status word and names no replacements.
	if got := todoLine(i18n.ZhCN, todos[3], todos); !strings.Contains(got, "[pending] 普通条目") {
		t.Errorf("ordinary line = %q", got)
	}
	// A replacement line is unchanged: the pointer to its predecessor is in the note.
	if got := todoLine(i18n.ZhCN, todos[1], todos); strings.Contains(got, "接替项") {
		t.Errorf("replacement line = %q, want no replacement list", got)
	}
}
