package jobstore

import (
	"strings"
	"testing"
)

// TestTeamTimelineMailReadUsesIndex: the team timeline pages a team's letters newest first; on
// a mailbox with many letters that read must be an index search, not a scan of every letter.
func TestTeamTimelineMailReadUsesIndex(t *testing.T) {
	s := newMailFixture(t).store
	cur, args := teamCursor("created_at", "id", 10, 5)
	args = append([]any{"team-x"}, append(args, 50)...)
	rows, err := s.db.Query(`EXPLAIN QUERY PLAN `+selectMailCols+` WHERE team_id = ?`+cur+` ORDER BY created_at DESC, id DESC LIMIT ?`, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, notUsed int
		var detail string
		if err := rows.Scan(&id, &parent, &notUsed, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	joined := strings.Join(plan, " | ")
	if !strings.Contains(joined, "idx_mail_team") || strings.Contains(joined, "TEMP B-TREE") {
		t.Fatalf("team timeline mail plan = %s, want idx_mail_team without a sort", joined)
	}
}
