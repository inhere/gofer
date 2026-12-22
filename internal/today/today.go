// Package today is the N3 「今天」 decision home (design
// docs/design/2026-10-09-n3-today-decision-home-design.md §1/§2): it folds the structured
// "a person must decide" signals — pending interactions, OPEN decisions, relay turns,
// needs_review jobs, jobs held for approval, held mail and blocked plans — into one ordered
// card queue (the candidates of the 「等我」 list, see internal/inbox), plus the digest counts
// and the status bar. It only READS existing sources: every card
// action maps to an existing write API, which the console calls directly.
//
// The httpapi layer binds / validates and forwards here (G021).
package today

import (
	"time"

	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/sessionrelay"
	"github.com/inhere/gofer/internal/steward"
	"github.com/inhere/gofer/internal/util"
	"github.com/inhere/gofer/internal/work"
)

// Card kinds (DecisionCard.kind).
const (
	KindInteraction = "interaction"
	KindDecision    = "decision"
	KindRelay       = "relay"
	// KindPermission is a terminal agent's tool permission prompt waiting on the web
	// (Claude Code PermissionRequest; only the session's owner may answer it).
	KindPermission = "permission"
	KindReview     = "review"
	// KindApproval is a job held for a person's approval (gofer-9b1b, status
	// awaiting_approval): approve it (it then runs) or reject it (cancelled, never run).
	KindApproval    = "approval"
	KindPlanBlocked = "plan_blocked"
	// KindTodoAwaitingMerge is a todo of a complete_on=merge plan whose job ended done
	// but whose deliverable has not landed: a person merges (or closes) it. The card's
	// Subtype says why (see AwaitingMerge*).
	KindTodoAwaitingMerge = "todo_awaiting_merge"
	// KindTodoSelfReport is a plan todo whose job ended done but whose agent reported
	// human or rework (gofer_submit_result): the todo is held open until a person decides.
	// The card's Subtype is the reported decision.
	KindTodoSelfReport = "todo_self_report"
	// SubtypeStalledUnconfirmed is the todo_self_report subtype of a todo whose stalled job had
	// committed and whose confirmation round gave no answer: "committed, no output, done?".
	SubtypeStalledUnconfirmed = "stalled_unconfirmed"
	// KindMailHeld is the single summary card for letters nobody could receive (the gofer
	// mailbox, plan M7): they wait as held until somebody readdresses or cancels them.
	KindMailHeld = "mail_held"
	// KindMailNotice is the single summary card for the notices gofer wrote to a person's
	// caller box (team chain_end / member_failed system letters): delivered letters nobody read
	// or acknowledged yet. They have nothing to assign; reading or acking a letter clears it.
	KindMailNotice = "mail_notice"
	// KindJobFailed is the card of a failed job a person submitted (inbox.TerminalCards builds
	// it outside this package). It enters the 「等我」 list but is not a queue card: advice
	// cannot be written for it.
	KindJobFailed = "job.failed"
	// KindChildWakeFailed is the card of a child job whose result can no longer reach the
	// resident parent job that submitted it (inbox.ChildWakeCards builds it outside this
	// package from the job.child_wake_failed events). Like KindJobFailed it enters the 「等我」
	// list but is not a queue card: advice cannot be written for it.
	KindChildWakeFailed = "job.child_wake_failed"
	// KindSchedulePaused is the card of a schedule gofer paused after max_failures
	// consecutive failed runs (inbox.SchedulePausedCards builds it outside this package
	// from the schedule rows). Like KindJobFailed it enters the 「等我」 list but is not a
	// queue card: advice cannot be written for it. The card goes away when the schedule is
	// enabled again.
	KindSchedulePaused = "schedule.paused"
	// KindScheduleReceipt is the card of a schedule whose last N runs (missing_receipt_alert)
	// reported no submit_result at all (inbox.ScheduleReceiptCards builds it from the schedule
	// rows). Like KindSchedulePaused it enters the 「等我」 list but is not a queue card: advice
	// cannot be written for it. It goes away when a run reports any decision again, the
	// schedule is disabled or edited off.
	KindScheduleReceipt = "schedule.receipt_missing"
	// KindSeatSchedule is the card of a schedule that delivers to a seat and fell due while
	// nobody could take the text: the seat is vacant, or its terminal session is offline or
	// ended (inbox.SeatScheduleCards builds it outside this package from the schedule row and
	// the seat's session). gofer never starts a terminal for a person, so the card asks them
	// to open the seat. Like KindSchedulePaused it enters the 「等我」 list but is not a queue
	// card: advice cannot be written for it. It goes away once the session is online again,
	// the next delivery lands, or the schedule is disabled.
	KindSeatSchedule = "seat_schedule"
	// KindThreadLimited is the card of an external thread that reached its daily dispatch
	// limit with events still pending (inbox.ThreadLimitedCards builds it outside this package
	// from the threads rows). Like KindSchedulePaused it enters the 「等我」 list under the
	// attention class but is not a queue card: advice cannot be written for it. It goes away
	// by itself when the thread dispatches again (the next day) or its pending events are gone.
	KindThreadLimited = "thread.limited"
	// KindThreadDropped is the card of an external thread whose batch the scheduler gave up
	// after repeated failures to build its job (inbox.ThreadDroppedCards builds it from the
	// threads rows). Like KindThreadLimited it files under the attention class and takes no
	// advice; it goes away when the thread dispatches again.
	KindThreadDropped = "thread.dropped"
	// KindPlanWatchDue is the card of a plan whose watch period ended: still paused, its
	// deadline passed, not done or archived (inbox.PlanWatchDueCards builds it outside this
	// package from the plans rows). Actions: resume (POST /v1/plans/{refs.plan_id}/resume),
	// extend_watch (POST /v1/plans/{refs.plan_id}/pause {"days": N}, N = the action's value,
	// default 3; the reason is kept) and finish (PATCH /v1/plans/{refs.plan_id}
	// {"status":"done"}). Never resumes by itself. Not a queue card: advice cannot be written
	// for it. It goes away once the plan is resumed, its deadline moves out or it ends.
	KindPlanWatchDue = "plan.watch_due"
	// KindStage is the card of a stage flow that waits for a person (inbox.StageCards builds it
	// outside this package from work_stages): Subtype review (the review step needs an approval,
	// the 「待你批准」 class), needs_human (the step's gate cannot be judged here) or
	// verify_failed (the newest verify run failed) — the last two 「需要你处理」. Its actions
	// stage_approve / stage_back call POST /v1/work-items/{refs.work_item_id}/stage/approve and
	// .../stage/back {reason}. Not a queue card: advice cannot be written for it. It goes away
	// by itself when the fact does (approved, sent back, verify passed).
	KindStage = "stage"
	// KindWorkMirrorMissing is the single merged card of the work items whose flow finished but
	// which cannot close by themselves because a linked issue is absent from the tracker mirror
	// (inbox.WorkMirrorCards builds it outside this package from the work_items and work_stages
	// rows). Several items share the one card; its action opens the work page, and the way out is
	// a `gofer repo sync` in the repository those issue ids belong to, after which the items
	// close by themselves. It enters the 「等我」 list under the attention class and is not a
	// queue card: advice cannot be written for it.
	KindWorkMirrorMissing = "work.mirror_missing"
	// KindTeam is the card of a team that needs a person (inbox.TeamCards builds it outside this
	// package from team rows): Subtype missing_eval — the leader ended its last three turns
	// without recording a gofer team eval; relay_handed — the loop guard handed a relay to the
	// leader (clears after 24h or when the leader evaluates later); members_offline — letters
	// wait for the team's seats while no member seat is live. It enters the 「等我」 list under the attention class
	// and is not a queue card: advice cannot be written for it. It goes away by itself when the
	// leader records an evaluation. (A chain that ended with a result for the person is a letter
	// in their box instead, see mail.NoteChainEnd.)
	KindTeam = "team"
	// KindCallerTokenExpiring is the card of a stored caller whose token expires within 7
	// days, or already has (inbox.CallerTokenCards builds it outside this package from the
	// auth_callers rows). It enters the 「等我」 list under the attention class, only for a
	// person who can rotate the token; it is not a queue card. Rotating the token (or
	// disabling the caller) removes it.
	KindCallerTokenExpiring = "caller.token_expiring"
	// KindServerHealth is the card of a server self-check item that reached its
	// consecutive-failure threshold (inbox.HealthCards builds it outside this package from
	// the self-check runner's latest results). It enters the 「等我」 list under the
	// attention class and goes away by itself on the first successful run of the item; it
	// is not a queue card, so advice cannot be written for it.
	KindServerHealth = "server.health"
)

// MailHeldCardKey is the stable key of the held-mail summary card; MailHeldLink is the web
// target its 「去指派」 action opens (the mailbox page's 待指派 tab).
const (
	MailHeldCardKey = KindMailHeld + ":box"
	MailHeldLink    = "/mail?state=held"
	// MailNoticeCardKey / MailNoticeLink: the unread-notice summary card and the mailbox page
	// its 「去查看」 action opens.
	MailNoticeCardKey = KindMailNotice + ":box"
	MailNoticeLink    = "/mail"
)

// Urgency values. now = will time out soon, blocking = something waits on it.
const (
	UrgencyNow      = "now"
	UrgencyBlocking = "blocking"
	UrgencyNormal   = "normal"
)

// nowWindowSec is how close a deadline must be for a card to count as 「会超时」.
const nowWindowSec = 3600

// Query is the GET /v1/today input.
type Query struct {
	// Since is the 「自上次打开」 watermark (unix seconds); 0 = local midnight today.
	Since int64
	// IncludeExec also lists needs_review jobs of the exec agent (off by default).
	IncludeExec bool
	// ProjectAllowed, when non-nil, keeps only the cards and snoozed rows whose
	// project_key it accepts (a caller ceiling that bounds projects, 7798 第二期). A
	// card without a project_key is a global summary (capture box, held mail) and is
	// dropped for such a caller. nil = no filter, the unchanged behaviour.
	ProjectAllowed func(string) bool
	// Projects, when non-nil, narrows the digest's 「自上次打开」 job / commit counts to
	// these literal project keys — the same restriction ProjectAllowed expresses as a
	// predicate, in the form the store's count query needs. nil = the whole server.
	Projects []string
	// Lang is the language of the generated text (a request's Accept-Language);
	// "" = the server's language.
	Lang i18n.Lang
	// DeferSnooze leaves snooze filtering to the caller (httpapi applies snoozes once over
	// the full waiting list, including inbox-only cards such as job.failed).
	DeferSnooze bool
}

// Response is the GET /v1/today payload (design §2.1).
type Response struct {
	Digest Digest `json:"digest"`
	// Cards is the ordered card queue (snooze, advice and scope applied) behind Waiting. It is
	// not part of the wire payload: the HTTP layer folds it, with the failed-job source, into
	// Waiting (inbox.Waiting) and the MCP tools read Waiting.
	Cards []Card `json:"-"`
	// Waiting is the one 「等我」 list (inbox.Waiting): the inbox's action column, the
	// top-bar badge, the home page's decision area and the MCP gofer_today_* tools are all
	// taken from it. It is filled by the HTTP layer, which owns the caller's scope and the
	// failed-job source.
	Waiting []Card `json:"waiting"`
	// Snoozed counts the cards held back by an active 「稍后」 (T3, snooze.go).
	Snoozed int `json:"snoozed"`
	// RecheckAt is the unix second a relay turn that is only waiting out its grace period
	// starts to qualify for Waiting; a client refetches then. 0 = nothing pending.
	RecheckAt int64 `json:"recheck_at,omitempty"`
	// Running is the 「正在跑」 line of the home page: terminal sessions in the running state
	// and jobs in the running status (the two numbers link to the workbench).
	Running     Running `json:"running"`
	Status      Status  `json:"status"`
	GeneratedAt int64   `json:"generated_at"`
}

// Running counts what is executing right now.
type Running struct {
	Sessions int `json:"sessions"`
	Jobs     int `json:"jobs"`
}

// SinceLast is the 「自上次打开：完成 N · 失败 M · 新提交 K」 line.
type SinceLast struct {
	Since      int64 `json:"since"`
	JobsDone   int   `json:"jobs_done"`
	JobsFailed int   `json:"jobs_failed"`
	Commits    int   `json:"commits"`
}

// Digest is the folded one-line digest plus today's work digest (work.BuildDigest).
type Digest struct {
	SinceLast SinceLast `json:"since_last"`
	Title     string    `json:"title"`
	Text      string    `json:"text"`
}

// Blocks says what a card holds up (design §2.2). Score drives the ordering, Items is
// the count behind the short 「卡住 N」 label and Text lists the sources.
type Blocks struct {
	Score int    `json:"score"`
	Items int    `json:"items"`
	Text  string `json:"text,omitempty"`
}

// Review is the hard data of a review card's 「详情」.
type Review struct {
	Commits int    `json:"commits"`
	Adds    int    `json:"adds"`
	Dels    int    `json:"dels"`
	Verify  string `json:"verify,omitempty"`
	Digest  string `json:"digest,omitempty"`
}

// Approval is the hard data of an approval card's 「详情」 (gofer-9b1b): why the job is
// held, who submitted it, and what it would run (an exec job's argv, or the head of an
// agent job's prompt) — the full thing is on the job page.
type Approval struct {
	Reason        string   `json:"reason,omitempty"`
	Origin        string   `json:"origin,omitempty"`
	Command       []string `json:"command,omitempty"`
	PromptPreview string   `json:"prompt_preview,omitempty"`
	TimeoutSec    int      `json:"timeout_sec,omitempty"`
}

// DocLink is a document a card is about (a flow's design / plan document): the console opens
// it in the reader with the card's work item, so an annotation lands on that flow's review
// round instead of a flow of its own.
type DocLink struct {
	Role string `json:"role"`
	Path string `json:"path"`
}

// Refs are the ids a card's actions and links need.
type Refs struct {
	JobID         string `json:"job_id,omitempty"`
	InteractionID string `json:"interaction_id,omitempty"`
	DecisionID    string `json:"decision_id,omitempty"`
	// DecisionIDs (relay cards) are every unread open turn of the session, oldest
	// first: 「已读」 acks them all, since the card stands for all of them.
	DecisionIDs []string `json:"decision_ids,omitempty"`
	SessionID   string   `json:"session_id,omitempty"`
	ThreadID    string   `json:"thread_id,omitempty"`
	PlanID      string   `json:"plan_id,omitempty"`
	TodoID      string   `json:"todo_id,omitempty"`
	ScheduleID  string   `json:"schedule_id,omitempty"`
	// SeatID (seat_schedule cards) is the seat that has to be opened.
	SeatID string `json:"seat_id,omitempty"`
	// WorkItemID (stage cards) is the work item whose flow waits.
	WorkItemID string `json:"work_item_id,omitempty"`
	// TeamID (team cards) is the team that needs a person.
	TeamID string `json:"team_id,omitempty"`
	// CallerID (caller.token_expiring cards) is the caller whose token expires.
	CallerID string `json:"caller_id,omitempty"`
}

// Action is one card button. ID names the existing write API the console calls
// (answer / reply / ack / accept / rerun / diff / report / park / adopt /
// dismiss / resume / approve / reject / open); Value is the answer token for answer
// actions. NeedsText asks for a text the action cannot go without; OptionalText offers
// a text box the person may leave empty (an approval card's 「拒绝」 reason).
type Action struct {
	ID           string `json:"id"`
	Label        string `json:"label"`
	Style        string `json:"style,omitempty"`
	Value        string `json:"value,omitempty"`
	NeedsText    bool   `json:"needs_text,omitempty"`
	OptionalText bool   `json:"optional_text,omitempty"`
	// Fingerprint overrides the card's fingerprint for THIS action. A card that stands for
	// several rows at once (a relay card folds every unread turn of one session, and each
	// 「已读」 ack names one turn) cannot carry one fingerprint for all of them; such a card
	// puts the row's own mark on each action instead. Empty = the card's fingerprint.
	Fingerprint string `json:"fingerprint,omitempty"`
}

// Advice is the steward's one-line suggestion (T4, advice.go): ActionID (an ActionKey of
// the card) becomes the 「按建议：X」 button, Digest (≤5 lines) sits in 「详情」.
type Advice struct {
	Text     string `json:"text"`
	ActionID string `json:"action_id,omitempty"`
	Digest   string `json:"digest,omitempty"`
	By       string `json:"by,omitempty"`
	At       int64  `json:"at,omitempty"`
}

// Card is one DecisionCard.
type Card struct {
	Key          string    `json:"key"`
	Kind         string    `json:"kind"`
	Tag          string    `json:"tag"`
	Urgency      string    `json:"urgency"`
	Blocks       Blocks    `json:"blocks"`
	Title        string    `json:"title"`
	ProjectKey   string    `json:"project_key,omitempty"`
	Agent        string    `json:"agent,omitempty"`
	WaitingSince int64     `json:"waiting_since"`
	ExpiresAt    int64     `json:"expires_at,omitempty"`
	ActivityAt   int64     `json:"activity_at"`
	Summary      string    `json:"summary"`
	Review       *Review   `json:"review,omitempty"`
	Approval     *Approval `json:"approval,omitempty"`
	Refs         Refs      `json:"refs"`
	Actions      []Action  `json:"actions"`
	Advice       *Advice   `json:"advice"`
	// DocLinks are the documents the card is about (a flow's design / plan): the console renders
	// them as reader links carrying the card's work item. Additive; empty changes nothing.
	DocLinks []DocLink `json:"doc_links,omitempty"`
	// Fingerprint is the opaque state mark of what the card is about (a flow's step and
	// revision, a todo's status / job / update time). The console sends it back as `expect`
	// with the card's action; a write whose fingerprint is no longer current is refused with
	// 409 stale_card. Additive; empty means the action has no such condition.
	Fingerprint string `json:"fingerprint,omitempty"`
	// Subtype is a structured fact of the card's source that the 「等我」 judgement needs and
	// the kind alone does not carry: an interaction card's type (permission / confirmation /
	// question / choice), "question" on a terminal permission card that is really an
	// AskUserQuestion. Never model output.
	Subtype string `json:"subtype,omitempty"`
	// Waiting / WaitingLabel are the 「等我」 category (inbox.Category) and its label in the
	// request language; only the cards of Response.Waiting carry them.
	Waiting      string `json:"waiting,omitempty"`
	WaitingLabel string `json:"waiting_label,omitempty"`
	// Column is the additive inbox projection column; empty keeps old clients unchanged.
	Column     string `json:"column,omitempty"`
	Woke       bool   `json:"woke,omitempty"`
	WokeReason string `json:"woke_reason,omitempty"`
	// DeliveryState is the shared delivery vocabulary (internal/delivery) of a card whose source
	// is a text that has not reached its recipient (design 2026-12-04 §R2); the 「等我」 list
	// fills it. Empty on every other card.
	DeliveryState string `json:"delivery_state,omitempty"`
}

// RunnerStatus is the runner part of the status bar, supplied by the server (it knows
// which workers are connected).
type RunnerStatus struct {
	Online  int      `json:"online"`
	Total   int      `json:"total"`
	Offline []string `json:"offline,omitempty"`
}

// StewardStatus reads the steward's live status (nil-safe through Deps).
type StewardStatus interface {
	Status() steward.Status
}

// Deps are the sources the service reads.
type Deps struct {
	Store   *jobstore.Store
	Work    *work.Service
	Steward StewardStatus
	Runners func() RunnerStatus
	Version func() string
	Now     func() time.Time
	// Language is the server's text language (server.language, auto resolved); nil
	// reads as the default language. It is the language of text that gets stored and of
	// reads that carry no request language.
	Language func() i18n.Lang
	// Supervisor answers whether anything supervises a session (jobs, sub-agents, job
	// watches); a supervised session's relay turn is not 「等我」. nil = never supervised.
	Supervisor Supervisor
}

// Supervisor is the supervision fact source (sessionrelay.Service implements it).
type Supervisor interface {
	Supervision(jobstore.AgentSession) sessionrelay.Supervision
}

// Service builds the home page payloads.
type Service struct {
	d Deps
}

// New returns a service over deps; a nil Now uses time.Now.
func New(d Deps) *Service {
	if d.Now == nil {
		d.Now = time.Now
	}
	return &Service{d: d}
}

// lang resolves the language of a text: the request's, else the server's.
func (s *Service) lang(l i18n.Lang) i18n.Lang {
	if l == "" && s.d.Language != nil {
		l = s.d.Language()
	}
	return i18n.Resolve(l)
}

// Store exposes the underlying store (sibling aggregations reuse it).
func (s *Service) Store() *jobstore.Store { return s.d.Store }

// Now is the service clock.
func (s *Service) Now() time.Time { return s.d.Now() }

// Today builds the GET /v1/today payload.
func (s *Service) Today(q Query) (Response, error) {
	now := s.d.Now()
	lang := s.lang(q.Lang)
	// today.slow: one WARN with the time of each part when the whole build is slow.
	timer := util.NewPhaseTimer()
	defer timer.Report("today.slow")
	cards, recheckAt, err := s.decisionsIn(lang, q.IncludeExec)
	timer.Mark("cards")
	if err != nil {
		return Response{}, err
	}
	err = s.applyAdvice(cards) // T4: fill advice, prune the gone cards'
	timer.Mark("advice")
	if err != nil {
		return Response{}, err
	}
	var snoozed []SnoozedCard
	if !q.DeferSnooze {
		cards, snoozed, err = s.applySnoozes(cards, q.IncludeExec)
		timer.Mark("snoozes")
		if err != nil {
			return Response{}, err
		}
	}
	cards, snoozed = filterScope(cards, snoozed, q.ProjectAllowed)
	digest, err := s.digest(lang, now, q)
	timer.Mark("digest")
	if err != nil {
		return Response{}, err
	}
	status, err := s.status(lang, now)
	timer.Mark("status")
	if err != nil {
		return Response{}, err
	}
	running, err := s.running(q)
	timer.Mark("running")
	if err != nil {
		return Response{}, err
	}
	return Response{Digest: digest, Cards: cards, Snoozed: len(snoozed), RecheckAt: recheckAt, Running: running, Status: status, GeneratedAt: now.Unix()}, nil
}

func startOfDay(now time.Time) time.Time {
	return time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
}

// filterScope applies a caller's项目范围 to the card queue and the 「已稍后」 list.
// nil keeps everything (an unrestricted caller is byte-for-byte unchanged). A card
// without a project_key is a global summary: a scoped caller must not see it, because
// its counts cover every project.
func filterScope(cards []Card, snoozed []SnoozedCard, allow func(string) bool) ([]Card, []SnoozedCard) {
	if allow == nil {
		return cards, snoozed
	}
	kept := make([]Card, 0, len(cards))
	for _, c := range cards {
		if allow(c.ProjectKey) {
			kept = append(kept, c)
		}
	}
	keptSnoozed := make([]SnoozedCard, 0, len(snoozed))
	for _, sc := range snoozed {
		if allow(sc.ProjectKey) {
			keptSnoozed = append(keptSnoozed, sc)
		}
	}
	return kept, keptSnoozed
}
