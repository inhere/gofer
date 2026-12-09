package guest

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"time"
)

// timeOf converts unix seconds.
func timeOf(sec int64) time.Time { return time.Unix(sec, 0) }

// SweepResult counts what one Sweep did (tests and logs).
type SweepResult struct {
	Expired, OwnerInvalid, Rewoken, OrphanFiles, Deleted int
}

// Sweep is the periodic housekeeping the serve loop runs (every 30 seconds), independent of anyone
// visiting: it closes the groups that expired, closes the groups whose owner lost the right to
// them (a revoked caller, a session that is no longer theirs), re-sends the wake letters that
// failed, deletes uploads no message picked up within an hour, and deletes the groups that ended
// longer ago than the retention period.
func (s *Service) Sweep(ctx context.Context) SweepResult {
	var res SweepResult
	now := s.now()
	due, err := s.store.ListGuestGroupsDue(now.Unix())
	if err != nil {
		slog.Warn("guest sweep: listing expired groups failed", "error", err)
	}
	for _, g := range due {
		if changed, err := s.closeGroup(g, "expired", ""); err != nil {
			slog.Warn("guest sweep: closing an expired group failed", "group", g.ID, "error", err)
		} else if changed {
			res.Expired++
		}
	}
	open, err := s.store.ListOpenGuestGroups()
	if err != nil {
		slog.Warn("guest sweep: listing open groups failed", "error", err)
	}
	for _, g := range open {
		if ctx.Err() != nil {
			return res
		}
		// Without an installed checker nobody can judge the owner (startup, before the entry
		// layer wired it): leave the group as it is rather than close every one.
		if _, wired := s.ownerChecker(); wired {
			if err := s.checkOwner(ctx, g.Owner, g.Project, g.SessionID); err != nil {
				if changed, cerr := s.closeGroup(g, "owner_invalid: "+err.Error(), ""); cerr == nil && changed {
					res.OwnerInvalid++
				}
				continue
			}
		}
		ids, err := s.store.GuestUnwokenMembers(g.ID)
		if err != nil {
			slog.Warn("guest sweep: listing unwoken members failed", "group", g.ID, "error", err)
			continue
		}
		for _, id := range ids {
			msgs, err := s.store.ListGuestMessages(g.ID, id, 0, true, 0)
			if err != nil || len(msgs) == 0 {
				continue
			}
			s.wake(ctx, g, id, msgs[len(msgs)-1].ID)
			res.Rewoken++
		}
	}
	orphans, err := s.store.ListGuestOrphanFiles(now.Add(-OrphanFileAge).Unix())
	if err != nil {
		slog.Warn("guest sweep: listing orphan files failed", "error", err)
	}
	for _, f := range orphans {
		if ok, err := s.store.DeleteGuestFile(f.GroupID, f.ID); err != nil || !ok {
			continue
		}
		_ = os.Remove(filepath.Join(s.filesDir(f.GroupID), f.ID))
		res.OrphanFiles++
	}
	ended, err := s.store.ListGuestGroupsEndedBefore(now.Add(-time.Duration(s.retention.Load())).Unix())
	if err != nil {
		slog.Warn("guest sweep: listing ended groups failed", "error", err)
	}
	for _, g := range ended {
		if err := s.Delete(ctx, g.ID, Actor{Caller: "retention"}); err != nil {
			slog.Warn("guest sweep: deleting an ended group failed", "group", g.ID, "error", err)
			continue
		}
		res.Deleted++
	}
	s.rate.gc(now)
	s.joinRL.gc(now)
	return res
}
