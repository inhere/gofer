package util

import (
	"regexp"
	"strings"
	"testing"
	"time"
)

// TestShortIDShape pins the contract every generated object id relies on:
// "<prefix><yymmddHHMM>-<6 lowercase hex>", with the prefix keeping its own
// separator. A list column shows it whole and a person reads the minute.
func TestShortIDShape(t *testing.T) {
	now := time.Date(2026, 12, 7, 23, 0, 31, 123456789, time.Local)
	id := ShortID("dec-", now)
	if !regexp.MustCompile(`^dec-[0-9]{10}-[0-9a-f]{6}$`).MatchString(id) {
		t.Fatalf("id = %q, want dec-<10 digits>-<6 hex>", id)
	}
	if want := "dec-2612072300-"; !strings.HasPrefix(id, want) {
		t.Fatalf("id = %q, want prefix %q (minute precision, seconds dropped)", id, want)
	}
	if got := len(id); got != len("dec-2612072300-5693cc") {
		t.Fatalf("len(id) = %d, want %d (id %q)", got, len("dec-2612072300-5693cc"), id)
	}
}

// TestShortIDPrefixKeptVerbatim: the caller owns the separator, so a prefix
// without a trailing hyphen is not silently completed.
func TestShortIDPrefixKeptVerbatim(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	if id := ShortID("plan-", now); !strings.HasPrefix(id, "plan-2601020304-") {
		t.Fatalf("id = %q, want plan-2601020304-<6 hex>", id)
	}
	if id := ShortID("x", now); !strings.HasPrefix(id, "x2601020304-") {
		t.Fatalf("id = %q, want x2601020304-<6 hex>", id)
	}
}

// TestShortIDMinuteBoundaries: the layout is a wall clock in the time's own
// location, and a new minute changes the prefix rather than only the suffix.
func TestShortIDMinuteBoundaries(t *testing.T) {
	loc := time.FixedZone("t", 8*60*60)
	cases := []struct {
		at   time.Time
		want string
	}{
		{time.Date(2026, 12, 31, 23, 59, 59, 0, loc), "p-2612312359-"},
		{time.Date(2027, 1, 1, 0, 0, 0, 0, loc), "p-2701010000-"},
	}
	for _, tc := range cases {
		if id := ShortID("p-", tc.at); !strings.HasPrefix(id, tc.want) {
			t.Fatalf("ShortID(%s) = %q, want prefix %q", tc.at, id, tc.want)
		}
	}
}

// TestShortIDUniqueWithinTheMinute: two ids minted in the same minute must not
// collide (the suffix, not the timestamp, carries uniqueness).
func TestShortIDUniqueWithinTheMinute(t *testing.T) {
	now := time.Date(2026, 12, 7, 23, 0, 31, 0, time.Local)
	seen := make(map[string]struct{}, 64)
	for i := 0; i < 64; i++ {
		id := ShortID("todo-", now)
		if _, dup := seen[id]; dup {
			t.Fatalf("id %q minted twice for the same minute", id)
		}
		seen[id] = struct{}{}
	}
}
