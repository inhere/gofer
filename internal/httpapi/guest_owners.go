package httpapi

import (
	"context"
	"errors"

	"github.com/inhere/gofer/internal/authz"
	"github.com/inhere/gofer/internal/sessionrelay"
)

// guestOwners is the guest chat's owner judgement (guest.OwnerChecker), implemented here because
// only the entry layer knows the caller set, the permission model and the session registry
// (G022: internal/guest never imports httpapi). It is asked when a group opens, when it is
// rebound, and on every visitor message — a failure closes the group.
type guestOwners struct{ s *Server }

// CheckOwner reports nil when owner is still a valid caller (known and not expired), still holds
// guest.manage, may still use the project (its ceiling) and still owns the bound session — owns
// it: the session's caller is the owner, not merely visible to them.
func (o guestOwners) CheckOwner(_ context.Context, owner, project, sessionID string) error {
	s := o.s
	var entry *callerEntry
	for _, ce := range s.callerEntries() {
		if ce.kind == callerKindUser && ce.id == owner {
			ce := ce
			entry = &ce
			break
		}
	}
	switch {
	case owner == "" || entry == nil:
		return errors.New("the owner is not a caller of this server")
	case s.callerTokenExpired(*entry):
		return errors.New("the owner's token has expired")
	case !s.effective(owner, "").Has(authz.PermGuestManage):
		return errors.New("the owner no longer holds " + authz.PermGuestManage)
	}
	if ceil, ok := s.serverCfg().CallerCeiling(owner); ok && !ceilingAllowsProject(ceil, project) {
		return errors.New("the project is outside the owner's ceiling")
	}
	if s.relay == nil {
		return errors.New("no session registry")
	}
	a, err := s.relay.Session(sessionID)
	if err != nil {
		return errors.New("the bound session is unknown")
	}
	if a.CallerID != owner {
		return errors.New("the bound session is not the owner's")
	}
	return nil
}

// SessionDeliverable reports whether the session can still take a letter.
func (o guestOwners) SessionDeliverable(_ context.Context, sessionID string) (bool, error) {
	if o.s.relay == nil {
		return false, nil
	}
	a, err := o.s.relay.Session(sessionID)
	if err != nil {
		if errors.Is(err, sessionrelay.ErrUnknownSession) {
			return false, nil
		}
		return false, err
	}
	return sessionrelay.IsDeliverableState(a.State), nil
}
