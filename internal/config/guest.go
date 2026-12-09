package config

import (
	"fmt"
	"net/url"
	"strings"
	"time"
)

// GuestConfig is the top-level `guest:` block of the guest chat (design
// 2026-12-09-guest-chat-design.md「运维」). Every key is optional.
type GuestConfig struct {
	// Enabled is a pointer so that "unset" (nil) defaults to true; an explicit `enabled: false`
	// turns the visitor routes into 404 and refuses to open a group.
	Enabled *bool `yaml:"enabled,omitempty"`
	// BaseURL is the base address invite links are built with (a reverse proxy / tunnel in front of
	// the server). Empty = derive it from the request. Must be an absolute http(s) URL.
	BaseURL string `yaml:"base_url,omitempty"`
	// Retention is how long an ended group is kept before it is deleted, as a Go duration
	// ("720h") or "<n>d". Empty = DefaultGuestRetention (30 days).
	Retention string `yaml:"retention,omitempty"`
}

// DefaultGuestRetention is how long an ended guest group stays before the sweep deletes it.
const DefaultGuestRetention = 30 * 24 * time.Hour

// GuestSettings is GuestConfig resolved.
type GuestSettings struct {
	Enabled   bool
	BaseURL   string
	Retention time.Duration
}

// EffectiveGuest resolves the `guest:` block with the defaults applied (a nil config = defaults).
func (c *Config) EffectiveGuest() GuestSettings {
	var g GuestConfig
	if c != nil {
		g = c.Guest
	}
	out := GuestSettings{Enabled: g.Enabled == nil || *g.Enabled, BaseURL: strings.TrimRight(strings.TrimSpace(g.BaseURL), "/"),
		Retention: DefaultGuestRetention}
	// A malformed retention was refused by validate; a programmatic config falls back.
	if d, err := ParseGuestRetention(g.Retention); err == nil && d > 0 {
		out.Retention = d
	}
	return out
}

// ParseGuestRetention parses guest.retention: a Go duration ("48h") or whole days ("30d"); empty
// returns 0 (the default applies).
func ParseGuestRetention(v string) (time.Duration, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0, nil
	}
	if days, ok := strings.CutSuffix(v, "d"); ok {
		var n int
		if _, err := fmt.Sscanf(days, "%d", &n); err != nil || n <= 0 || fmt.Sprint(n) != days {
			return 0, fmt.Errorf("guest.retention %q: want a positive duration such as 720h or 30d", v)
		}
		return time.Duration(n) * 24 * time.Hour, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("guest.retention %q: want a positive duration such as 720h or 30d", v)
	}
	return d, nil
}

func (g GuestConfig) validate() error {
	if _, err := ParseGuestRetention(g.Retention); err != nil {
		return err
	}
	if base := strings.TrimSpace(g.BaseURL); base != "" {
		u, err := url.Parse(base)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.Fragment != "" || u.RawQuery != "" {
			return fmt.Errorf("guest.base_url %q: want an absolute http(s) URL without query or fragment", base)
		}
	}
	return nil
}
