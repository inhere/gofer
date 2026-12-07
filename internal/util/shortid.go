// Short object ids: "<prefix><yymmddHHMM>-<6 hex>".
//
// Schedules have used this shape since the CLI list column could not show the
// old nanosecond form whole; plans, todos, workflows and decisions now mint the
// same shape so every object id in a list is readable as a creation time and
// short enough to show in full. Ids are ordinary opaque strings: the older
// "<prefix>20060102-150405-<8 hex>" form stays valid and is never migrated, so
// nothing may parse either shape back into a time — read created_at / asked_at
// for that. The minute precision is deliberately coarse: the 6 hex suffix
// carries uniqueness, not ordering.

package util

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"time"
)

// ShortIDLayout is the time prefix of a short object id: year, month, day,
// hour, minute, no separators.
const ShortIDLayout = "0601021504"

// ShortIDSuffixLen is the number of lowercase hex random characters appended
// after the time prefix (16^6 ≈ 16.7M values per prefix per minute).
const ShortIDSuffixLen = 6

// ShortID returns prefix + now rounded to the minute + "-" + 6 random hex
// characters, e.g. "dec-2612072300-5693cc" for prefix "dec-". The prefix
// carries its own separator, so pass "dec-", not "dec".
//
// crypto/rand failures fall back to the low bits of now's nanosecond value
// (same policy as job.RandomSuffix): an id must never be empty, and the value
// is only a uniqueness hint.
func ShortID(prefix string, now time.Time) string {
	return prefix + now.Format(ShortIDLayout) + "-" + shortIDSuffix(now)
}

func shortIDSuffix(now time.Time) string {
	var b [3]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%06x", uint32(now.UnixNano())&0xffffff)
	}
	return hex.EncodeToString(b[:])
}
