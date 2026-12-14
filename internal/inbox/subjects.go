package inbox

import (
	"strings"

	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/today"
	"github.com/inhere/gofer/internal/util"
)

// Subject types: the part of a subject key before the first colon.
const (
	SubjectSession = "session" // a terminal session (Ref = session id)
	SubjectJob     = "job"     // a job, including a managed ACP / suga session job (Ref = job id)
)

// Subject is one entry of the 「等我」 list seen by what it is about: the stable key the
// subject files under, its category, the kind of thing it is and that thing's id. The seat
// status and the notice record read this form; the cards behind the HTTP lists are Card.
type Subject struct {
	// Key is the subject key (the one Waiting collapses cards by), e.g. "job:<id>".
	Key      string
	Category Category
	// Type is SubjectSession / SubjectJob, or the other key prefix (decision, todo, plan ...).
	Type string
	// Ref is the id after the prefix: the terminal session id or the job id.
	Ref  string
	Card today.Card
}

// WaitingStore is the part of the job store the 「等我」 sources read.
type WaitingStore interface {
	TerminalSource
	ChildWakeSource
	ScheduleSource
	SeatScheduleSource
}

// WaitingInput carries what the caller decides: language and project scope. Store may be
// nil (no store sources then); Extra holds the cards of sources that need the caller's own
// permissions (an expiring token, the server health list), appended after the store ones.
type WaitingInput struct {
	Store WaitingStore
	Lang  i18n.Lang
	// Allow is the caller's project scope (nil = unrestricted).
	Allow func(string) bool
	Extra []today.Card
	// Stage, when non-nil, adds the flows that wait for a person (nil = no flow cards).
	Stage StageSource
	// Team, when non-nil, adds the teams whose leader stopped evaluating its turns.
	Team TeamSource
	// Mirror, when non-nil, adds the merged card of finished work items that cannot close because
	// an issue they link is absent from the tracker mirror.
	Mirror WorkMirrorSource
}

// WaitingSubjects is the one 「等我」 judgement: the structured-fact cards of the today queue
// plus the caller-visible failures of jobs a person submitted, child receipts that could not
// be delivered and schedules gofer paused, folded by Waiting. fyi is the person's own
// finished jobs (the inbox's second column). Every input is a store fact, so the answer
// does not change when the server restarts.
func WaitingSubjects(in WaitingInput, queue []today.Card) (waiting []Subject, fyi []today.Card, err error) {
	var failed, stranded, paused, noReceipt, seatSched, limited, watchDue, flows, teams, mirror []today.Card
	// inbox.sources_slow names the source that took the time (one WARN, only when slow).
	timer := util.NewPhaseTimer()
	defer timer.Report("inbox.sources_slow")
	if in.Store != nil {
		failed, fyi, err = TerminalCards(in.Store, in.Lang, in.Allow)
		timer.Mark("terminal")
		if err != nil {
			return nil, nil, err
		}
		// A child receipt that can no longer reach its resident parent is a call to action
		// too: only a person can pick the child's result up now.
		stranded, err = ChildWakeCards(in.Store, in.Lang, in.Allow)
		timer.Mark("child_wake")
		if err != nil {
			return nil, nil, err
		}
		// A schedule gofer stopped after repeated failures waits for a person too.
		paused, err = SchedulePausedCards(in.Store, in.Lang, in.Allow)
		timer.Mark("schedule_paused")
		if err != nil {
			return nil, nil, err
		}
		// A patrol that reported nothing for several runs in a row waits for a person too.
		noReceipt, err = ScheduleReceiptCards(in.Store, in.Lang, in.Allow)
		timer.Mark("schedule_receipt")
		if err != nil {
			return nil, nil, err
		}
		// A seat schedule whose text had nobody to go to waits for a person to open the seat.
		seatSched, err = SeatScheduleCards(in.Store, in.Lang, in.Allow)
		timer.Mark("seat_schedule")
		if err != nil {
			return nil, nil, err
		}
		// An external thread stopped by its daily dispatch cap waits for a person too.
		limited, err = ThreadLimitedCards(in.Store, in.Lang, in.Allow)
		timer.Mark("thread_limited")
		if err != nil {
			return nil, nil, err
		}
		// ...and so does one whose batch the scheduler gave up after repeated failures.
		dropped, err := ThreadDroppedCards(in.Store, in.Lang, in.Allow)
		timer.Mark("thread_dropped")
		if err != nil {
			return nil, nil, err
		}
		limited = append(limited, dropped...)
		// A plan whose watch period ended waits for a person too.
		watchDue, err = PlanWatchDueCards(in.Store, in.Lang, in.Allow)
		timer.Mark("plan_watch")
		if err != nil {
			return nil, nil, err
		}
	}
	if in.Stage != nil {
		// A stage flow waiting for a person's approval or look.
		flows, err = StageCards(in.Stage, in.Lang, in.Allow)
		timer.Mark("stage")
		if err != nil {
			return nil, nil, err
		}
	}
	if in.Team != nil {
		teams, err = TeamCards(in.Team, in.Lang, in.Allow)
		timer.Mark("team")
		if err != nil {
			return nil, nil, err
		}
	}
	if in.Mirror != nil {
		// Finished flows held open by an issue the tracker mirror never got: one merged card.
		mirror, err = WorkMirrorCards(in.Mirror, in.Lang, in.Allow)
		timer.Mark("work_mirror")
		if err != nil {
			return nil, nil, err
		}
	}
	cards := make([]today.Card, 0, util.CapSum(len(queue), len(failed), len(stranded), len(paused), len(noReceipt), len(seatSched), len(limited), len(watchDue), len(flows), len(teams), len(mirror), len(in.Extra)))
	cards = append(append(append(append(append(cards, queue...), failed...), stranded...), paused...), seatSched...)
	cards = append(cards, noReceipt...)
	cards = append(cards, limited...)
	cards = append(cards, watchDue...)
	cards = append(cards, flows...)
	cards = append(cards, teams...)
	cards = append(cards, mirror...)
	cards = append(cards, in.Extra...)
	return SubjectsOf(in.Lang, cards), fyi, nil
}

// SubjectsOf is Waiting with the subject spelled out: the same folding and order, one
// Subject per waiting entry. The result is never nil.
func SubjectsOf(lang i18n.Lang, cards []today.Card) []Subject {
	waiting := Waiting(lang, cards)
	out := make([]Subject, 0, len(waiting))
	for _, c := range waiting {
		key, _, _ := signalsOf(c)
		typ, ref, _ := strings.Cut(key, ":")
		out = append(out, Subject{Key: key, Category: Category(c.Waiting), Type: typ, Ref: ref, Card: c})
	}
	return out
}

// Cards drops the subject view: the cards of the list, in order.
func Cards(subjects []Subject) []today.Card {
	out := make([]today.Card, 0, len(subjects))
	for _, s := range subjects {
		out = append(out, s.Card)
	}
	return out
}
