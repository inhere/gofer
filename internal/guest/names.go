package guest

import (
	"fmt"
	"strings"
)

// MaxNameLen is the longest member name.
const MaxNameLen = 32

// reservedNames cannot be taken by a visitor (any case).
var reservedNames = map[string]bool{"gofer": true, "system": true, "user": true, "owner": true, "admin": true}

func nameRuneOK(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '_' || r == '-'
}

// ValidName checks a member name: 1..32 characters of [A-Za-z0-9._-], not a reserved name.
func ValidName(name string) error {
	if name == "" || len(name) > MaxNameLen {
		return fmt.Errorf("%w: a name is 1-%d characters of A-Za-z0-9._-", ErrInvalidInput, MaxNameLen)
	}
	for _, r := range name {
		if !nameRuneOK(r) {
			return fmt.Errorf("%w: a name is 1-%d characters of A-Za-z0-9._-", ErrInvalidInput, MaxNameLen)
		}
	}
	if reservedNames[strings.ToLower(name)] {
		return fmt.Errorf("%w: the name %q is reserved", ErrInvalidInput, name)
	}
	return nil
}

// SanitizeName turns an arbitrary string (a hostname) into a valid default name: unsafe
// characters become '-', the result is cut to MaxNameLen, and an empty or reserved result
// becomes "guest".
func SanitizeName(raw string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(raw) {
		if nameRuneOK(r) {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	out := b.String()
	if len(out) > MaxNameLen {
		out = out[:MaxNameLen]
	}
	if strings.Trim(out, "-._") == "" || reservedNames[strings.ToLower(out)] {
		return "guest"
	}
	return out
}

// suffixedName is base with "-<n>" appended, cut so the whole stays within MaxNameLen.
func suffixedName(base string, n int) string {
	suffix := fmt.Sprintf("-%d", n)
	if len(base)+len(suffix) > MaxNameLen {
		base = base[:MaxNameLen-len(suffix)]
	}
	return base + suffix
}
