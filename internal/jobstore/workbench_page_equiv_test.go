package jobstore

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"github.com/gookit/goutil/testutil/assert"
)

// refListWorkbenchJobsByThread is the rows query as it was before it was split into two
// index-friendly branches: one OR over both shapes (a table scan).
func refListWorkbenchJobsByThread(t *testing.T, s *Store, sessionIDs, jobIDs []string, includeInternal bool) []string {
	t.Helper()
	if len(sessionIDs) == 0 && len(jobIDs) == 0 {
		return nil
	}
	visible := workbenchVisibleSQL
	if includeInternal {
		visible = `1=1`
	}
	sessions, _ := json.Marshal(append([]string{}, sessionIDs...))
	jobs, _ := json.Marshal(append([]string{}, jobIDs...))
	rows, err := s.db.Query(selectCols+` WHERE `+visible+` AND (
	(COALESCE(session_id,'')<>'' AND session_id IN (SELECT value FROM json_each(?1)))
	OR (COALESCE(session_id,'')='' AND id IN (SELECT value FROM json_each(?2))))
  ORDER BY started_at ASC, id ASC`, string(sessions), string(jobs))
	assert.NoErr(t, err)
	defer rows.Close()
	var out []string
	for rows.Next() {
		rec, err := scanJob(rows)
		assert.NoErr(t, err)
		out = append(out, rec.ID)
	}
	assert.NoErr(t, rows.Err())
	return out
}

// refWorkbenchPage is the page the old implementation returned: the full thread CTE (a
// GROUP BY over every job), sliced, and the old rows query.
func refWorkbenchPage(t *testing.T, s *Store, q WorkbenchPageQuery) (WorkbenchPage, []string) {
	t.Helper()
	pinned, _ := json.Marshal(append([]string{}, q.PinnedIDs...))
	keys, err := s.queryWorkbenchKeys(workbenchThreadCTE(q.IncludeInternal)+`SELECT tid, act, exc FROM t ORDER BY act DESC, tid DESC`,
		string(pinned), q.Project)
	assert.NoErr(t, err)
	page := sliceWorkbenchKeys(keys, q)
	var sessionIDs, jobIDs []string
	for _, k := range page.Keys {
		switch {
		case strings.HasPrefix(k.ID, "s:"):
			sessionIDs = append(sessionIDs, k.ID[2:])
		case strings.HasPrefix(k.ID, "j:"):
			jobIDs = append(jobIDs, k.ID[2:])
		}
	}
	return page, refListWorkbenchJobsByThread(t, s, sessionIDs, jobIDs, q.IncludeInternal)
}

func seedWorkbenchEquivalence(t *testing.T, s *Store, seed int64) (pins []string) {
	t.Helper()
	rng := rand.New(rand.NewSource(seed))
	statuses := []string{"done", "done", "done", "failed", "cancelled", "running", "queued", "awaiting_input"}
	projects := []string{"alpha", "beta"}
	// Activity values come from a coarse grid so ties exercise the id tiebreak.
	stamp := func() int64 { return int64(rng.Intn(100)) * 100 }
	n := 0
	add := func(sessionID string, interactive, state bool, internal bool) string {
		n++
		id := fmt.Sprintf("job-%03d", n)
		rec := sampleJob(id, projects[rng.Intn(len(projects))], stamp())
		rec.Status = statuses[rng.Intn(len(statuses))]
		rec.UpdatedAt = stamp()
		rec.SessionID, rec.Interactive = sessionID, interactive
		if state {
			rec.SessionStateJSON = `{"turn":1}`
		}
		if internal {
			rec.TagsJSON = `["` + TagSessionMessenger + `"]`
		}
		assert.NoErr(t, s.UpsertJob(rec))
		return id
	}
	var firstJobs []string
	for i := 0; i < 40; i++ { // session chains of 1..5 jobs, a few rows not thread rows / internal
		sid := fmt.Sprintf("sess-%02d", i)
		for j, jobs := 0, 1+rng.Intn(5); j < jobs; j++ {
			id := add(sid, rng.Intn(5) != 0, rng.Intn(3) == 0, rng.Intn(8) == 0)
			if j == 0 {
				firstJobs = append(firstJobs, id)
			}
		}
	}
	var lone []string
	for i := 0; i < 25; i++ { // lone interactive / stateful jobs
		lone = append(lone, add("", rng.Intn(4) != 0, rng.Intn(3) == 0, rng.Intn(8) == 0))
	}
	for i := 0; i < 15; i++ { // batch jobs: never a thread
		add("", false, false, false)
	}
	for i := 0; i < 6; i++ {
		state := []string{SessionEnded, SessionIdle, SessionOffline}[rng.Intn(3)]
		sid := fmt.Sprintf("relay-%d", i)
		_, err := s.UpsertAgentSession(AgentSession{SessionID: sid, Agent: "claude", ProjectKey: projects[i%2], State: state, RelayMode: RelayModeOn, StartedAt: 10, LastSeenAt: 1})
		assert.NoErr(t, err)
		_, err = s.db.Exec(`UPDATE agent_sessions SET last_seen_at=? WHERE session_id=?`, stamp(), sid)
		assert.NoErr(t, err)
	}
	return []string{"s:sess-03", "s:sess-17", "s:missing", "j:" + firstJobs[5], "j:" + firstJobs[30], "j:" + lone[2], "j:" + lone[9], "j:nope", "r:relay-1"}
}

func pageSig(p WorkbenchPage) string {
	var b strings.Builder
	for _, k := range p.Keys {
		fmt.Fprintf(&b, "%s@%d/%v ", k.ID, k.Activity, k.Exception)
	}
	fmt.Fprintf(&b, "more=%v below=%v", p.HasMore, p.BelowFloor)
	return b.String()
}

// TestLoadWorkbenchPageMatchesFullScan: the windowed key list and the split rows query
// return exactly what the full-scan implementation returned, over many windows, cursors,
// projects, pins, limits and with the internal rows shown or hidden.
func TestLoadWorkbenchPageMatchesFullScan(t *testing.T) {
	for _, seed := range []int64{1, 2} {
		s := openTest(t)
		pins := seedWorkbenchEquivalence(t, s, seed)
		pinSets := [][]string{nil, pins[:1], pins}
		for _, since := range []int64{0, 1, 2, 5000, 7300, 20000} {
			for _, project := range []string{"", "alpha"} {
				for _, internal := range []bool{false, true} {
					for pi, pinned := range pinSets {
						for _, limit := range []int{2, 500} {
							name := fmt.Sprintf("seed%d/since%d/%s/int%v/pin%d/lim%d", seed, since, project, internal, pi, limit)
							var shared *WorkbenchSnapshot
							var curAt int64
							var curID string
							for step := 0; step < 80; step++ {
								q := WorkbenchPageQuery{Since: since, CursorAt: curAt, CursorID: curID, Limit: limit,
									Project: project, PinnedIDs: pinned, IncludeInternal: internal, Shared: shared}
								got, err := s.LoadWorkbenchPage("alice", q)
								assert.NoErr(t, err)
								want, wantJobs := refWorkbenchPage(t, s, q)
								if pageSig(got) != pageSig(want) {
									t.Fatalf("%s step %d keys differ:\n got  %s\n want %s", name, step, pageSig(got), pageSig(want))
								}
								var gotJobs []string
								for _, rec := range got.Snapshot.Jobs {
									gotJobs = append(gotJobs, rec.ID)
								}
								if strings.Join(gotJobs, ",") != strings.Join(wantJobs, ",") {
									t.Fatalf("%s step %d jobs differ:\n got  %v\n want %v", name, step, gotJobs, wantJobs)
								}
								if shared == nil {
									shared = &got.Snapshot
								}
								if !got.HasMore || len(got.Keys) == 0 {
									break
								}
								last := got.Keys[len(got.Keys)-1]
								curAt, curID = last.Activity, last.ID
							}
							// Cursors placed anywhere (also below the floor) agree too.
							for _, c := range []struct {
								at int64
								id string
							}{{since, ""}, {since - 50, "s:sess-20"}, {4000, "s:sess-20"}, {4000, "j:job-050"}, {100, "zzz"}} {
								if c.at <= 0 {
									continue
								}
								q := WorkbenchPageQuery{Since: since, CursorAt: c.at, CursorID: c.id, Limit: limit,
									Project: project, PinnedIDs: pinned, IncludeInternal: internal}
								got, err := s.LoadWorkbenchPage("alice", q)
								assert.NoErr(t, err)
								want, _ := refWorkbenchPage(t, s, q)
								if pageSig(got) != pageSig(want) {
									t.Fatalf("%s cursor %v keys differ:\n got  %s\n want %s", name, c, pageSig(got), pageSig(want))
								}
							}
						}
					}
				}
			}
		}
	}
}

// TestWorkbenchSharedKeysDifferentFloor: a key list built for one floor is not reused for a
// request with another floor, but a full list serves any.
func TestWorkbenchSharedKeysDifferentFloor(t *testing.T) {
	s := openTest(t)
	seedWorkbenchEquivalence(t, s, 7)
	windowed, err := s.LoadWorkbenchPage("alice", WorkbenchPageQuery{Since: 6000, Limit: 5})
	assert.NoErr(t, err)
	q := WorkbenchPageQuery{Since: 2500, Limit: 500, Shared: &windowed.Snapshot}
	got, err := s.LoadWorkbenchPage("alice", q)
	assert.NoErr(t, err)
	q.Shared = nil
	want, _ := refWorkbenchPage(t, s, q)
	assert.Eq(t, pageSig(want), pageSig(got))
	full, err := s.LoadWorkbenchPage("alice", WorkbenchPageQuery{Since: 1, Limit: 5})
	assert.NoErr(t, err)
	q = WorkbenchPageQuery{Since: 6000, Limit: 500, Shared: &full.Snapshot}
	got, err = s.LoadWorkbenchPage("alice", q)
	assert.NoErr(t, err)
	q.Shared = nil
	want, _ = refWorkbenchPage(t, s, q)
	assert.Eq(t, pageSig(want), pageSig(got))
}

// TestWorkbenchPageQueryPlansAvoidTableScan: the rows query and the windowed key queries
// reach jobs through indexes, never a plain table scan.
func TestWorkbenchPageQueryPlansAvoidTableScan(t *testing.T) {
	s := openTest(t)
	rowSQL := workbenchThreadRowSQL(false)
	for name, c := range map[string]struct {
		sql  string
		args []any
	}{
		"rows":     {listWorkbenchJobsByThreadSQL(workbenchVisibleSQL), []any{`["a"]`, `["b"]`}},
		"rows-int": {listWorkbenchJobsByThreadSQL(`1=1`), []any{`["a"]`, `["b"]`}},
		"special":  {workbenchSpecialSQL(rowSQL), []any{`["j:a"]`, ""}},
		"window":   {workbenchWindowKeysSQL(rowSQL), []any{`["j:a"]`, "", `["a"]`, `["b"]`, int64(5000), `["s:a"]`}},
		"probe":    {workbenchProbeSQL(rowSQL), []any{`["j:a"]`, "", int64(5000), `["s:a"]`}},
	} {
		rows, err := s.db.Query(`EXPLAIN QUERY PLAN `+c.sql, c.args...)
		assert.NoErr(t, err)
		var plan []string
		for rows.Next() {
			var id, parent, unused int
			var detail string
			assert.NoErr(t, rows.Scan(&id, &parent, &unused, &detail))
			plan = append(plan, detail)
		}
		assert.NoErr(t, rows.Err())
		_ = rows.Close()
		// The window rows and the probe must come from the covering thread-only partial
		// index: reading only updated_at still fetched wide jobs rows (gofer-3ppp).
		if name == "window" || name == "probe" {
			joined := strings.Join(plan, "\n")
			if !strings.Contains(joined, "COVERING INDEX idx_jobs_thread_updated_cover") {
				t.Errorf("%s: covering index idx_jobs_thread_updated_cover not used:\n%s", name, joined)
			}
		}
		for _, d := range plan {
			// A scan of the partial live index reads only the non-terminal rows.
			if strings.HasPrefix(d, "SCAN jobs") && !strings.Contains(d, "idx_jobs_live") {
				t.Errorf("%s: table scan in plan:\n%s", name, strings.Join(plan, "\n"))
				break
			}
		}
	}
}

// BenchmarkLoadWorkbenchPage compares the first 7-day page on a database of ~20k jobs in
// ~300 threads (most terminal and old) with the full-scan implementation kept above.
func BenchmarkLoadWorkbenchPage(b *testing.B) {
	t := &testing.T{}
	s, err := Open(b.TempDir() + "/gofer.db")
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = s.Close() })
	const now, week = int64(1_800_000_000), int64(7 * 86400)
	rng := rand.New(rand.NewSource(1))
	tx, err := s.db.Begin()
	if err != nil {
		b.Fatal(err)
	}
	threadLast := make([]int64, 300)
	for th := range threadLast {
		threadLast[th] = int64(rng.Intn(200 * 86400))
		if th < 25 {
			threadLast[th] = int64(rng.Intn(int(week)))
		}
	}
	wide := strings.Repeat("x", 4096) // request_json of a real job is wide
	for i := 0; i < 20000; i++ {
		th := rng.Intn(300)
		// A thread's jobs cluster within three days after its newest activity; ~25 threads
		// were active in the last week, the rest up to 200 days ago.
		last := threadLast[th]
		age := last + int64(rng.Intn(3*86400))
		status := "done"
		if th == 100 || th == 101 {
			status = "running"
		}
		sess := fmt.Sprintf("sess-%03d", th)
		if th%5 == 0 {
			sess = ""
		}
		id := fmt.Sprintf("job-%05d", i)
		if sess == "" {
			id = fmt.Sprintf("lone-%03d", th)
		}
		_, err := tx.Exec(`INSERT OR REPLACE INTO jobs (id, project_key, agent, runner, interactive, status, exit_code, result_dir, request_json, started_at, updated_at, session_id)
		  VALUES (?, 'alpha', 'claude', 'local', 1, ?, 0, '/tmp/r', ?, ?, ?, ?)`, id, status, wide, now-age, now-age, sess)
		if err != nil {
			b.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		b.Fatal(err)
	}
	q := WorkbenchPageQuery{Since: now - week, Limit: 25}
	oldKeys := func() []WorkbenchThreadKey {
		keys, err := s.queryWorkbenchKeys(workbenchThreadCTE(false)+`SELECT tid, act, exc FROM t ORDER BY act DESC, tid DESC`, "[]", "")
		if err != nil {
			b.Fatal(err)
		}
		return keys
	}
	page := sliceWorkbenchKeys(oldKeys(), q)
	var sessionIDs, jobIDs []string
	for _, k := range page.Keys {
		if strings.HasPrefix(k.ID, "s:") {
			sessionIDs = append(sessionIDs, k.ID[2:])
		} else if strings.HasPrefix(k.ID, "j:") {
			jobIDs = append(jobIDs, k.ID[2:])
		}
	}
	b.Run("keys-old", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			oldKeys()
		}
	})
	b.Run("keys-new", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			if _, _, err := s.workbenchThreadKeys(q); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("rows-old", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			refListWorkbenchJobsByThread(t, s, sessionIDs, jobIDs, false)
		}
	})
	b.Run("rows-new", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			if _, err := s.listWorkbenchJobsByThread(sessionIDs, jobIDs, false); err != nil {
				b.Fatal(err)
			}
		}
	})
}
