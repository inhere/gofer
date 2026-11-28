package team

import (
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/inhere/gofer/internal/jobstore"
)

// The team timeline (plan 2026-11-26-team-plan.md §2.6): one newest-first list that merges the
// letters of a team, the leader's evaluations and the routing rows that stand for no letter.
// Everything is read from stored rows on every request; nothing is kept.

// Timeline item kinds.
const (
	ItemLetter = "letter"
	ItemEval   = "eval"
	ItemLedger = "ledger"
)

// Source ranks: the order of items that share a second (letters first, then evaluations,
// then ledger rows). The cursor of a page is the position of its last item in this order.
const (
	rankLetter = iota
	rankEval
	rankLedger
)

// TimelineDefaultLimit / TimelineMaxLimit bound one page.
const (
	TimelineDefaultLimit = 50
	TimelineMaxLimit     = 200
)

// PreviewRunes bounds the body preview of a letter.
const PreviewRunes = 240

// TimelineParty is one end of a letter as the timeline shows it.
type TimelineParty struct {
	// Kind is session / job / caller / gofer ("" = nobody: a letter that resolved to no one).
	Kind string
	// Ref is the session or job id (or the caller id) of the end; "" when unknown.
	Ref string
	// SeatID / SeatName / Role are set when the end sits in a seat of this team now.
	SeatID, SeatName, Role string
	// ThreadID is the workbench thread of the seat's current session when Ref is that session.
	ThreadID string
	// Address is the address as written (the recipient side only).
	Address string
}

// TimelineItem is one entry. Only the fields of its Kind are set.
type TimelineItem struct {
	Kind string
	// Key is "<kind>:<id>", unique per item.
	Key string
	At  int64
	ID  int64

	// Letter.
	From, To   TimelineParty
	Hop        int
	Rule       string
	Outcome    string
	SystemKind string
	State      string
	Preview    string
	MailID     int64

	// Eval.
	EvalOutcome, Reason, LeaderRef string

	// Ledger.
	FromRef   string
	ToSeatIDs []string
}

// TimelinePage is one page of the timeline.
type TimelinePage struct {
	Items []TimelineItem
	// Next is the cursor of the next page ("" = this was the last).
	Next string
}

// TimelineQuery selects a page. Before is the Next of the previous page ("" = from the newest).
type TimelineQuery struct {
	Limit  int
	Before string
}

// ErrBadCursor is returned for a Before that is not a cursor this service produced.
var ErrBadCursor = jobstore.ErrTeamInvalid

type cursor struct{ at, rank, id int64 }

func (c cursor) String() string {
	return strconv.FormatInt(c.at, 10) + "." + strconv.FormatInt(c.rank, 10) + "." + strconv.FormatInt(c.id, 10)
}

func parseCursor(s string) (cursor, bool) {
	if s == "" {
		return cursor{}, true
	}
	parts := strings.Split(s, ".")
	if len(parts) != 3 {
		return cursor{}, false
	}
	var v [3]int64
	for i, p := range parts {
		n, err := strconv.ParseInt(p, 10, 64)
		if err != nil || n < 0 {
			return cursor{}, false
		}
		v[i] = n
	}
	if v[0] == 0 || v[1] > rankLedger {
		return cursor{}, false
	}
	return cursor{at: v[0], rank: v[1], id: v[2]}, true
}

// idBound is the beforeID to hand to a source of rank r for a cursor c: rows of the same second
// come after the cursor when their rank is higher, or equal with a smaller id.
func (c cursor) idBound(r int) int64 {
	switch {
	case c.at == 0 || int64(r) == c.rank:
		return c.id
	case int64(r) > c.rank:
		return jobstore.MaxTimelineID
	}
	return 0
}

// Timeline reads one page of the timeline of a team. viewer is the caller whose seat status is
// used to resolve workbench threads.
func (s *Service) Timeline(viewer, teamID string, q TimelineQuery) (TimelinePage, error) {
	t, err := s.Get(teamID)
	if err != nil {
		return TimelinePage{}, err
	}
	cur, ok := parseCursor(q.Before)
	if !ok {
		return TimelinePage{}, ErrBadCursor
	}
	limit := q.Limit
	if limit <= 0 {
		limit = TimelineDefaultLimit
	}
	limit = min(limit, TimelineMaxLimit)
	fetch := limit + 1

	mails, err := s.store.ListTeamMail(t.ID, cur.at, cur.idBound(rankLetter), fetch)
	if err != nil {
		return TimelinePage{}, err
	}
	evals, err := s.store.ListTeamEvalsBefore(t.ID, cur.at, cur.idBound(rankEval), fetch)
	if err != nil {
		return TimelinePage{}, err
	}
	ledger, err := s.store.ListTeamLedgerEvents(t.ID, cur.at, cur.idBound(rankLedger), fetch)
	if err != nil {
		return TimelinePage{}, err
	}

	type ranked struct {
		item TimelineItem
		rank int
	}
	all := make([]ranked, 0, len(mails)+len(evals)+len(ledger))
	for _, e := range evals {
		all = append(all, ranked{TimelineItem{Kind: ItemEval, Key: ItemEval + ":" + strconv.FormatInt(e.ID, 10), At: e.At, ID: e.ID,
			EvalOutcome: e.Outcome, Reason: e.Reason, LeaderRef: e.LeaderRef}, rankEval})
	}
	for _, r := range ledger {
		all = append(all, ranked{TimelineItem{Kind: ItemLedger, Key: ItemLedger + ":" + strconv.FormatInt(r.ID, 10), At: r.DecidedAt, ID: r.ID,
			MailID: r.MailID, FromRef: r.FromRef, ToSeatIDs: r.ToSeatIDs, Rule: r.Rule, Hop: r.Hop, Outcome: r.Outcome}, rankLedger})
	}
	if len(mails) > 0 {
		ids := make([]int64, 0, len(mails))
		for _, m := range mails {
			ids = append(ids, m.ID)
		}
		routes, err := s.store.TeamRoutesOfMails(t.ID, ids)
		if err != nil {
			return TimelinePage{}, err
		}
		roster, err := s.timelineRoster(viewer, t.ID)
		if err != nil {
			return TimelinePage{}, err
		}
		for _, m := range mails {
			it := TimelineItem{Kind: ItemLetter, Key: ItemLetter + ":" + strconv.FormatInt(m.ID, 10), At: m.CreatedAt, ID: m.ID,
				MailID: m.ID, Hop: m.Hop, SystemKind: m.SystemKind, State: m.State, Preview: preview(m.Body)}
			r, hasRoute := routes[m.ID]
			if hasRoute {
				it.Rule, it.Outcome = r.Rule, r.Outcome
			}
			it.From = roster.party(m.FromKind, m.FromID, m.FromCaller, "", nil)
			var toSeats []string
			if hasRoute {
				toSeats = r.ToSeatIDs
			}
			it.To = roster.party(m.ToKind, m.ToID, m.ToCaller, m.ToAddress, toSeats)
			all = append(all, ranked{it, rankLetter})
		}
	}
	sort.SliceStable(all, func(i, j int) bool {
		a, b := all[i], all[j]
		if a.item.At != b.item.At {
			return a.item.At > b.item.At
		}
		if a.rank != b.rank {
			return a.rank < b.rank
		}
		return a.item.ID > b.item.ID
	})
	page := TimelinePage{}
	if len(all) > limit {
		all = all[:limit]
		last := all[limit-1]
		page.Next = cursor{at: last.item.At, rank: int64(last.rank), id: last.item.ID}.String()
	}
	page.Items = make([]TimelineItem, 0, len(all))
	for _, r := range all {
		page.Items = append(page.Items, r.item)
	}
	return page, nil
}

// preview cuts a letter body to PreviewRunes runes, on a rune boundary.
func preview(body string) string {
	body = strings.TrimSpace(body)
	if utf8.RuneCountInString(body) <= PreviewRunes {
		return body
	}
	r := []rune(body)
	return string(r[:PreviewRunes]) + "…"
}

// rosterIndex looks the seats of a team up by id and by the ref of their sitting session.
type rosterIndex struct {
	byID  map[string]RosterEntry
	byRef map[string]RosterEntry
}

func (s *Service) timelineRoster(viewer, teamID string) (rosterIndex, error) {
	idx := rosterIndex{byID: map[string]RosterEntry{}, byRef: map[string]RosterEntry{}}
	if s.d.Seats == nil {
		return idx, nil
	}
	r, err := s.Roster(viewer, teamID)
	if err != nil {
		return idx, err
	}
	for _, e := range r.Entries {
		idx.byID[e.Status.Seat.ID] = e
		if e.Status.Seat.CurrentRef != "" {
			idx.byRef[e.Status.Seat.CurrentRef] = e
		}
	}
	return idx, nil
}

// party describes one end of a letter; seatIDs are the seats the ledger says the letter went to
// (they name the seat of a recipient that was vacant when the letter was written).
func (ix rosterIndex) party(kind, id, caller, address string, seatIDs []string) TimelineParty {
	p := TimelineParty{Kind: kind, Ref: id, Address: address}
	if p.Ref == "" && kind == jobstore.MailKindCaller {
		p.Ref = caller
	}
	e, ok := ix.byRef[id]
	if !ok && id == "" && len(seatIDs) > 0 {
		e, ok = ix.byID[seatIDs[0]]
	}
	if ok {
		p.SeatID, p.SeatName, p.Role = e.Status.Seat.ID, e.Status.Seat.Name, e.Role
		if e.Status.Seat.CurrentRef == id {
			p.ThreadID = e.Status.ThreadID
		}
	}
	return p
}
