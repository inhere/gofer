// Package guest is the guest chat's domain layer (design 2026-12-09-guest-chat-design.md): guest
// groups bound to one of the owner's sessions, their members, the conversation between each
// member and the owner side, text attachments, quotas, lifecycle and the wake reminders sent to
// the bound session through the mailbox.
//
// The package sits below the entry layers (G021/G022): it imports the metadata store and the
// mailbox sender seam, never httpapi / commands / serve / core. What only the entry layer can
// judge (is the owner still a valid caller, is the bound session still theirs and alive) comes in
// through the OwnerChecker interface; sending a wake letter goes through the Mailer interface.
package guest

import "errors"

// Error is a guest domain error. Key is the i18n key of its message (guest.err.*) so an entry
// layer can localize it; errors.Is matches the sentinel, whatever detail wraps it.
type Error struct {
	Key  string
	Text string
}

func (e *Error) Error() string { return e.Text }

func newErr(key, text string) *Error { return &Error{Key: key, Text: text} }

// The sentinels and the HTTP status an entry layer maps them to.
var (
	// ErrNotFound: no such group / member / file (404).
	ErrNotFound = newErr("guest.err.not_found", "guest: not found")
	// ErrUnauthorized: the token does not belong to this group (401). A missing group and a wrong
	// token are the same answer, so a stranger learns nothing about which groups exist.
	ErrUnauthorized = newErr("guest.err.unauthorized", "guest: unauthorized")
	// ErrGone: the group expired or was closed, or the member left / was kicked (410).
	ErrGone = newErr("guest.err.gone", "guest: group or member is no longer available")
	// ErrForbidden: the caller may not do this (403).
	ErrForbidden = newErr("guest.err.forbidden", "guest: forbidden")
	// ErrQuota: a size / count quota was exceeded (413).
	ErrQuota = newErr("guest.err.quota", "guest: quota exceeded")
	// ErrRateLimited: too many requests or connections (429).
	ErrRateLimited = newErr("guest.err.rate_limited", "guest: rate limited")
	// ErrSessionUnavailable: the bound session cannot take a letter any more (409).
	ErrSessionUnavailable = newErr("guest.err.session_unavailable", "guest: the bound session has ended")
	// ErrSecretOutbound: an outgoing message or file matched a secret rule (422); see SecretError.
	ErrSecretOutbound = newErr("guest.err.secret_outbound", "guest: the message contains a secret")
	// ErrInvalidInput: a malformed name, text, ttl or id (400).
	ErrInvalidInput = newErr("guest.err.invalid_input", "guest: invalid input")
	// ErrFileInvalid: a file id that is not the member's own unattached upload (400).
	ErrFileInvalid = newErr("guest.err.file_invalid", "guest: file cannot be attached")
	// ErrDisabled: the guest chat is switched off (guest.enabled: false) (404).
	ErrDisabled = newErr("guest.err.disabled", "guest: the guest chat is disabled")
)

// SecretError is ErrSecretOutbound with the names of the rules that matched. It never carries
// the matched text.
type SecretError struct{ Rules []string }

func (e *SecretError) Error() string { return ErrSecretOutbound.Text }

// Is makes errors.Is(err, ErrSecretOutbound) true.
func (e *SecretError) Is(target error) bool { return target == ErrSecretOutbound }

// IsKind reports whether err is (or wraps) the sentinel kind.
func IsKind(err, kind error) bool { return errors.Is(err, kind) }
