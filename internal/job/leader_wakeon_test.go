package job

import (
	"strings"
	"testing"

	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/jobstore"
)

// gofer-wxz1 — `leader.wake_on: all|exceptions`.
//
// `all` is the default and the behaviour the leader round has always had: every member
// ending (done / failed / needs_review) arms a round. `exceptions` hands the middle of a
// chain back to the chain itself: a member that ended NORMALLY while the plan still has
// unfinished items arms nothing (and leaves a plan.leader_skipped line), while an anomaly
// and the plan's last item wake the leader exactly as before.

// newWakeOnService is the leader fixture with wake_on: exceptions set.
func newWakeOnService(t *testing.T) *Service {
	t.Helper()
	return newLeaderService(t, t.TempDir(), func(c *config.Config) {
		c.Leader.WakeOn = config.LeaderWakeOnExceptions
	})
}

// TestLeaderWakeOnExceptionsMiddleItemDoneStaysQuiet: a member that ends `done` while the
// plan still has items left does not arm a round — the plan advance dispatches the next
// item itself — and the plan's stream says why (a plan that opted in must be able to
// answer "why did no leader show up").
func TestLeaderWakeOnExceptionsMiddleItemDoneStaysQuiet(t *testing.T) {
	t.Parallel()
	s := newWakeOnService(t)
	seedLeaderPlan(t, s, "plan-1", "先做这一步", "再做下一步")
	optInPlanLeader(t, s, "plan-1")
	member := leaderMemberJob(t, s, "plan-1", "77", StatusDone)

	if wakes := leaderWakes(t, s, "plan-1"); len(wakes) != 0 {
		t.Fatalf("a middle item's done armed %+v, want no round", wakes)
	}
	detail := commentEventDetail(t, s, PlanEventScope("plan-1"), EventPlanLeaderSkipped)
	if got := leaderSkipReason(t, detail); got != leaderSkipWakeOn {
		t.Fatalf("plan.leader_skipped reason = %q (detail %q), want %q", got, detail, leaderSkipWakeOn)
	}
	if !strings.Contains(detail, member.ID) {
		t.Fatalf("plan.leader_skipped detail = %q, want the member job %s", detail, member.ID)
	}
	if events := commentEvents(t, s, PlanEventScope("plan-1")); hasEvent(events, EventPlanLeaderWoken) {
		t.Fatalf("plan events = %v, want no %s", events, EventPlanLeaderWoken)
	}
	// Nothing was armed, so no sweep can start a round later either.
	if n, _ := s.SweepDueLeaderWakes(s.nowFn().Unix() + 86400); n != 0 {
		t.Fatalf("the sweep started %d leader jobs for a skipped middle item", n)
	}

	// The same ending under the default mode still wakes the leader (the setting is the
	// only difference).
	all := newLeaderService(t, t.TempDir(), func(c *config.Config) {
		c.Leader.WakeOn = config.LeaderWakeOnAll
	})
	seedLeaderPlan(t, all, "plan-all", "先做这一步", "再做下一步")
	optInPlanLeader(t, all, "plan-all")
	leaderMemberJob(t, all, "plan-all", "78", StatusDone)
	if wakes := leaderWakes(t, all, "plan-all"); len(wakes) != 1 || wakes[0].State != jobstore.LeaderWakePending {
		t.Fatalf("wake_on=all middle item wakes = %+v, want one pending round", wakes)
	}
}

// TestLeaderWakeOnExceptionsWakesOnAnomaly: failed / needs_review are the "something went
// wrong, someone must decide" endings, so they wake the leader whatever the item order is.
func TestLeaderWakeOnExceptionsWakesOnAnomaly(t *testing.T) {
	t.Parallel()
	for _, status := range []string{StatusFailed, StatusNeedsReview} {
		t.Run(status, func(t *testing.T) {
			s := newWakeOnService(t)
			seedLeaderPlan(t, s, "plan-1", "先做这一步", "再做下一步")
			optInPlanLeader(t, s, "plan-1")
			member := leaderMemberJob(t, s, "plan-1", "77", status)

			wakes := leaderWakes(t, s, "plan-1")
			if len(wakes) != 1 || wakes[0].State != jobstore.LeaderWakePending {
				t.Fatalf("%s middle item wakes = %+v, want one pending round", status, wakes)
			}
			if wakes[0].MemberJobID != member.ID || wakes[0].MemberStatus != status {
				t.Fatalf("wake = %+v, want member %s/%s", wakes[0], member.ID, status)
			}
			if n, err := s.SweepDueLeaderWakes(wakes[0].DueAt + 1); err != nil || n != 1 {
				t.Fatalf("sweep = %d/%v, want one leader job", n, err)
			}
		})
	}
}

// TestLeaderWakeOnExceptionsWakesOnLastItemDone: with nothing left to advance there is no
// middle item any more — the round is armed as usual. Two shapes of "last item": every
// item closed (the plan's own completion write has not landed yet, otherwise the
// plan_done gate above covers it) and a plan with no checklist at all.
func TestLeaderWakeOnExceptionsWakesOnLastItemDone(t *testing.T) {
	t.Parallel()
	t.Run("all items closed", func(t *testing.T) {
		s := newWakeOnService(t)
		seedLeaderPlan(t, s, "plan-1", "唯一一步")
		optInPlanLeader(t, s, "plan-1")
		// The store write alone: advancePlan (which would complete the plan) is what the
		// plan's own write paths call, not the store.
		if _, err := s.Meta().UpdateTodoStatus("plan-1-t唯一一步", jobstore.TodoDone, nil); err != nil {
			t.Fatalf("UpdateTodoStatus: %v", err)
		}
		member := leaderMemberJob(t, s, "plan-1", "88", StatusDone)

		wakes := leaderWakes(t, s, "plan-1")
		if len(wakes) != 1 || wakes[0].State != jobstore.LeaderWakePending {
			t.Fatalf("the last item's done wakes = %+v, want one pending round", wakes)
		}
		if wakes[0].MemberJobID != member.ID {
			t.Fatalf("wake = %+v, want member %s", wakes[0], member.ID)
		}
		if n, err := s.SweepDueLeaderWakes(wakes[0].DueAt + 1); err != nil || n != 1 {
			t.Fatalf("sweep = %d/%v, want one leader job", n, err)
		}
	})

	t.Run("no checklist", func(t *testing.T) {
		s := newWakeOnService(t)
		seedLeaderPlan(t, s, "plan-1")
		optInPlanLeader(t, s, "plan-1")
		leaderMemberJob(t, s, "plan-1", "89", StatusDone)
		if wakes := leaderWakes(t, s, "plan-1"); len(wakes) != 1 {
			t.Fatalf("a plan without items wakes = %+v, want one pending round", wakes)
		}
	})

	// on_member_done: false is the master off switch and wins over wake_on: nothing is
	// armed and nothing is recorded (the trigger is off, not gated).
	t.Run("on_member_done false wins", func(t *testing.T) {
		s := newLeaderService(t, t.TempDir(), func(c *config.Config) {
			c.Leader.WakeOn = config.LeaderWakeOnExceptions
			c.Leader.OnMemberDone = boolPtr(false)
		})
		seedLeaderPlan(t, s, "plan-1")
		optInPlanLeader(t, s, "plan-1")
		leaderMemberJob(t, s, "plan-1", "90", StatusDone)
		if wakes := leaderWakes(t, s, "plan-1"); len(wakes) != 0 {
			t.Fatalf("on_member_done: false still armed %+v", wakes)
		}
		if events := commentEvents(t, s, PlanEventScope("plan-1")); hasEvent(events, EventPlanLeaderSkipped) {
			t.Fatalf("plan events = %v, want no skip line for a trigger that is simply off", events)
		}
	})
}

// TestLeaderHasOpenItemsLeavesOutTheMembersOwnItem: when an item waits for acceptance, its
// job ends while the item is still `doing`. That item is the member's own and must not
// count as work left, or the plan's last item reads as a middle one under
// `wake_on: exceptions` and the leader is never woken at the end of the chain.
func TestLeaderHasOpenItemsLeavesOutTheMembersOwnItem(t *testing.T) {
	t.Parallel()
	s := newWakeOnService(t)
	seedLeaderPlan(t, s, "plan-1", "前一步", "最后一步")
	if _, err := s.Meta().UpdateTodoStatus("plan-1-t前一步", jobstore.TodoDone, nil); err != nil {
		t.Fatalf("UpdateTodoStatus: %v", err)
	}
	if _, err := s.Meta().UpdateTodoStatus("plan-1-t最后一步", jobstore.TodoDoing, nil); err != nil {
		t.Fatalf("UpdateTodoStatus: %v", err)
	}
	if !s.leaderHasOpenItems("plan-1", "") {
		t.Fatal("a doing item with no member named must count as open")
	}
	if s.leaderHasOpenItems("plan-1", "plan-1-t最后一步") {
		t.Fatal("the member's own (still doing) last item counted as work left")
	}
	if !s.leaderHasOpenItems("plan-1", "plan-1-t前一步") {
		t.Fatal("another doing item must still count as open")
	}
}
