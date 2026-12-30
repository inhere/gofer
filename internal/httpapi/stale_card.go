package httpapi

import (
	"errors"
	"net/http"

	"github.com/gookit/rux/v2"

	"github.com/inhere/gofer/internal/jobstore"
)

// The card fingerprint (GET /v1/today, GET /v1/inbox) and the `expect` its actions send
// back: the 「等我」 控制台做的事都可能是基于一张已经过期的卡, so every write that a card
// owns takes an optional `expect` and refuses a write whose row moved on with 409
// stale_card instead of landing on a state the person never saw. See
// docs/reference/http-api.md「卡片状态指纹与过期动作」for the covered routes.

// writeStaleCard answers 409 stale_card: the card the caller acted on is out of date and
// nothing was written. fingerprint (when known) is what the row is now, so a client could
// re-check without a refetch; the console only refetches.
func (s *Server) writeStaleCard(c *rux.Context, what, fingerprint string) {
	s.writeErrorKey(c, http.StatusConflict, what+" failed", "stale_card", "fingerprint", fingerprint)
}

// writeStaleCardDetail answers 409 stale_card with the row's current status and,
// when non-empty, answered_by in errorBody.params so clients can show who settled
// the card first (for example "hook:<name>").
func (s *Server) writeStaleCardDetail(c *rux.Context, what, fingerprint, status, answeredBy string) {
	args := []any{"fingerprint", fingerprint, "status", status}
	if answeredBy != "" {
		args = append(args, "answered_by", answeredBy)
	}
	s.writeErrorKey(c, http.StatusConflict, what+" failed", "stale_card", args...)
}

// staleOr writes the 409 stale_card when err is jobstore.ErrStaleCard and reports whether it
// did, so a handler can keep its own error mapping for everything else.
func (s *Server) staleOr(c *rux.Context, err error, what, fingerprint string) bool {
	if !errors.Is(err, jobstore.ErrStaleCard) {
		return false
	}
	s.writeStaleCard(c, what, fingerprint)
	return true
}
