package jobstore

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"
)

// ErrStaleCard is the refusal of a write whose expected card fingerprint is no longer the
// row's: the 「等我」 card the person acted on is out of date. It is the sibling of
// ErrTodoStale for every card that is not a todo (a plan, a held or reviewed job, a
// schedule, a decision, an interaction).
var ErrStaleCard = errors.New("jobstore: the card's state changed since it was read")

// The fingerprints below are what a 「等我」 card carries and its action sends back as
// `expect`, one per kind of row a card is about. They are opaque strings to every caller
// (the console sends them back untouched): each is made of the fields whose change makes
// the card's action mean something else, plus the row's update stamp, which every write
// advances. Empty is never a valid value, so "" as `expect` means "no condition".

// DecisionFingerprint is the fingerprint of a person's open question or a session turn
// (plan_decisions): whether it is still open, whether it was read, and when it was asked.
func DecisionFingerprint(d PlanDecision) string {
	return fmt.Sprintf("%s|%d|%d", d.State, d.AckedAt, d.AskedAt)
}

// JobFingerprint is the fingerprint of a job a person decides on (a job held for approval,
// a delivery in review): its status and its update stamp.
func JobFingerprint(r JobRecord) string {
	return fmt.Sprintf("%s|%d", r.Status, r.UpdatedAt)
}

// JobReviewFingerprint is the fingerprint of a delivery in review: JobFingerprint plus the
// result the person is looking at, so a card read before the result changed is stale. The
// result is the worktree branch and the captured commits (newest first, so the head is in
// it) and the agent's own report (decision + reason), both folded into short hashes. Fields
// the row does not have are empty and hash to the same value every time.
func JobReviewFingerprint(r JobRecord) string {
	return fmt.Sprintf("%s|%s|%s", JobFingerprint(r),
		shortHash(r.WorktreeBranch+"\x00"+r.CommitsJSON), shortHash(r.ResultDecision+"\x00"+r.ResultReason))
}

// shortHash is the first 8 hex digits of the SHA-256 of s.
func shortHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:4])
}

// PlanFingerprint is the fingerprint of a plan a person acts on (a blocked plan, one whose
// watch period ended): its status, its watch period and its update stamp.
func PlanFingerprint(p Plan) string {
	paused := 0
	if p.Paused {
		paused = 1
	}
	return fmt.Sprintf("%s|%d|%d|%d", p.Status, paused, p.PausedUntil, p.UpdatedAt)
}

// ScheduleFingerprint is the fingerprint of a schedule a person acts on (one gofer paused
// by its failure streak): whether it is enabled, why it was paused and its update stamp.
func ScheduleFingerprint(r ScheduleRecord) string {
	return fmt.Sprintf("%d|%s|%d", r.Enabled, r.PausedReason, r.UpdatedAt)
}

// InteractionFingerprint is the fingerprint of a job's pending interaction (a tool
// approval or a question the agent waits on): its status and creation stamp.
func InteractionFingerprint(r InteractionRecord) string {
	return fmt.Sprintf("%s|%d", r.Status, r.CreatedAt)
}

// RelayFingerprint is the fingerprint a session's relay card carries: which turns are still
// unread (open) and when each was asked, sorted so the order of the read does not matter. It
// deliberately leaves out acked_at: 「已读」 acks the card's turns one call at a time and must
// not make its own second call stale. Answering or releasing a turn (it leaves the open set)
// and a newer turn arriving both change it.
func RelayFingerprint(turns []*PlanDecision) string {
	parts := make([]string, 0, len(turns))
	for _, d := range turns {
		parts = append(parts, fmt.Sprintf("%s@%d", d.ID, d.AskedAt))
	}
	sort.Strings(parts)
	return strings.Join(parts, ",")
}

// GuardPlanFingerprint returns ErrStaleCard unless plan id still has the fingerprint
// expect ("" = no condition, always nil). Plan writes are multi-statement (a resume
// releases a pause, clears a block and advances the chain), so this is a PRE-CHECK: the
// condition is read just before the write instead of being folded into it.
func (s *Store) GuardPlanFingerprint(id, expect string) error {
	if expect == "" {
		return nil
	}
	p, ok, err := s.GetPlan(id)
	if err != nil {
		return err
	}
	if !ok {
		return nil // the write itself reports the unknown plan
	}
	if PlanFingerprint(p) != expect {
		return ErrStaleCard
	}
	return nil
}

// SetScheduleEnabledIf is SetScheduleEnabled that only writes while the schedule still has
// the fingerprint expect ("" = no condition); otherwise nothing is written and the error is
// ErrStaleCard. The check and the write happen under the same write lock.
func (s *Store) SetScheduleEnabledIf(id string, enabled int, expect string) error {
	if expect == "" {
		return s.SetScheduleEnabled(id, enabled)
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	rec, err := scanSchedule(s.db.QueryRow(selectScheduleCols+" WHERE id = ?", id))
	if err != nil {
		return fmt.Errorf("jobstore: read schedule %q: %w", id, err)
	}
	if ScheduleFingerprint(rec) != expect {
		return ErrStaleCard
	}
	return s.setScheduleEnabledLocked(id, enabled)
}
