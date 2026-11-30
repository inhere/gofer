package config

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"
)

// TriggerThreadConfig is the `thread:` block of a trigger (design 2026-11-30 closed-loop
// backbone §4.2): the trigger's events are queued on an external thread instead of starting
// one job each.
//
// Key is a template: text with {{ref}} placeholders, a ref being what the provider's
// input.vars accept (generic: body.* / header.* / message.*; github: github.<field>; IM:
// im.<field>). Empty means the provider default (IM: the conversation id; github: the
// repository and the PR / issue number); a generic trigger must give it. Owner is `job`
// (default), `seat:<name>` or `session:<id>`. A zero number means the default; a negative
// MergeWindowSec / MaxDispatchPerDay (-1) switches that rule off.
type TriggerThreadConfig struct {
	Key               string `yaml:"key,omitempty"`
	Owner             string `yaml:"owner,omitempty"`
	IdleCloseHours    int    `yaml:"idle_close_hours,omitempty"`
	MergeWindowSec    int    `yaml:"merge_window_sec,omitempty"`
	CooldownSec       int    `yaml:"cooldown_sec,omitempty"`
	MaxDispatchPerDay int    `yaml:"max_dispatch_per_day,omitempty"`
}

// Defaults and bounds of the thread block.
const (
	DefaultThreadIdleCloseHours = 72
	MaxThreadIdleCloseHours     = 24 * 365
	MaxThreadMergeWindowSec     = 3600
	MaxThreadCooldownSec        = 86400
	MaxThreadDispatchPerDay     = 10000
	MaxThreadKeyBytes           = 256
	maxThreadOwnerNameBytes     = 128
)

// Default thread key templates per provider ("" = the provider has no default).
const (
	DefaultIMThreadKey     = "{{im.conversation_id}}"
	DefaultGitHubThreadKey = "{{github.repository}}#{{github.number}}"
)

var threadKeyRefRE = regexp.MustCompile(`\{\{\s*([^{}\s]*)\s*\}\}`)

// ThreadKeyRefs returns the refs of a key template in order of appearance.
func ThreadKeyRefs(tmpl string) []string {
	var out []string
	for _, m := range threadKeyRefRE.FindAllStringSubmatch(tmpl, -1) {
		out = append(out, m[1])
	}
	return out
}

// ReplaceThreadKeyRefs rewrites every {{ref}} placeholder of a key template with fn(ref).
func ReplaceThreadKeyRefs(tmpl string, fn func(ref string) string) string {
	return threadKeyRefRE.ReplaceAllStringFunc(tmpl, func(m string) string {
		return fn(strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(m, "{{"), "}}")))
	})
}

// ThreadKeyTemplate is the key template in force: the configured one, else the provider's
// default ("" when neither exists).
func (t TriggerConfig) ThreadKeyTemplate() string {
	if t.Thread == nil {
		return ""
	}
	if k := strings.TrimSpace(t.Thread.Key); k != "" {
		return k
	}
	switch {
	case t.IsIM():
		return DefaultIMThreadKey
	case t.EffectiveProvider() == TriggerProviderGitHub:
		return DefaultGitHubThreadKey
	}
	return ""
}

// ThreadOwner is the owner address with the `job` default applied.
func (c TriggerThreadConfig) ThreadOwner() string {
	if o := strings.TrimSpace(c.Owner); o != "" {
		return o
	}
	return "job"
}

// ThreadIdleCloseHours is the idle window with the default applied.
func (c TriggerThreadConfig) ThreadIdleCloseHours() int {
	if c.IdleCloseHours == 0 {
		return DefaultThreadIdleCloseHours
	}
	return c.IdleCloseHours
}

// ValidThreadOwner reports whether owner is `job`, `seat:<name>` or `session:<id>` with a
// well-formed name / id.
func ValidThreadOwner(owner string) bool {
	if owner == "job" {
		return true
	}
	for _, pre := range []string{"seat:", "session:"} {
		if name, ok := strings.CutPrefix(owner, pre); ok {
			return validThreadOwnerName(name)
		}
	}
	return false
}

func validThreadOwnerName(n string) bool {
	if n == "" || len(n) > maxThreadOwnerNameBytes {
		return false
	}
	for _, r := range n {
		if unicode.IsSpace(r) || unicode.IsControl(r) || r == ':' {
			return false
		}
	}
	return true
}

func validateTriggerThread(t *TriggerConfig, where string) error {
	if t.Thread == nil {
		return nil
	}
	th := t.Thread
	tw := where + ".thread"
	key := strings.TrimSpace(th.Key)
	if key == "" && t.ThreadKeyTemplate() == "" {
		return fmt.Errorf("%s.key is required for provider %s (a template such as {{body.id}})", tw, t.EffectiveProvider())
	}
	if len(key) > MaxThreadKeyBytes {
		return fmt.Errorf("%s.key is longer than %d bytes", tw, MaxThreadKeyBytes)
	}
	if strings.Count(key, "{{") != len(threadKeyRefRE.FindAllString(key, -1)) || strings.Count(key, "}}") != len(threadKeyRefRE.FindAllString(key, -1)) {
		return fmt.Errorf("%s.key: unbalanced {{ }} in %q", tw, key)
	}
	for _, ref := range ThreadKeyRefs(key) {
		if err := validateThreadKeyRef(t, ref); err != nil {
			return fmt.Errorf("%s.key: %w", tw, err)
		}
	}
	if o := strings.TrimSpace(th.Owner); o != "" && !ValidThreadOwner(o) {
		return fmt.Errorf("%s.owner: invalid %q (want job, seat:<name> or session:<id>)", tw, th.Owner)
	}
	if th.IdleCloseHours < 0 || th.IdleCloseHours > MaxThreadIdleCloseHours {
		return fmt.Errorf("%s.idle_close_hours out of range (0..%d, 0 = default %d)", tw, MaxThreadIdleCloseHours, DefaultThreadIdleCloseHours)
	}
	if th.MergeWindowSec < -1 || th.MergeWindowSec > MaxThreadMergeWindowSec {
		return fmt.Errorf("%s.merge_window_sec out of range (-1..%d, -1 = no window)", tw, MaxThreadMergeWindowSec)
	}
	if th.CooldownSec < 0 || th.CooldownSec > MaxThreadCooldownSec {
		return fmt.Errorf("%s.cooldown_sec out of range (0..%d)", tw, MaxThreadCooldownSec)
	}
	if th.MaxDispatchPerDay < -1 || th.MaxDispatchPerDay > MaxThreadDispatchPerDay {
		return fmt.Errorf("%s.max_dispatch_per_day out of range (-1..%d, -1 = no cap)", tw, MaxThreadDispatchPerDay)
	}
	return nil
}

// validateThreadKeyRef checks one placeholder against the references the provider accepts
// in input.vars.
func validateThreadKeyRef(t *TriggerConfig, ref string) error {
	switch {
	case t.EffectiveProvider() == TriggerProviderGitHub:
		if f, ok := strings.CutPrefix(ref, "github."); !ok || !validGitHubVarField(f) {
			return fmt.Errorf("provider github accepts only github.<field> references (%s), got %q", strings.Join(GitHubVarFields, ", "), ref)
		}
	case t.IsIM():
		if f, ok := strings.CutPrefix(ref, "im."); !ok || !validIMVarField(f) {
			return fmt.Errorf("provider %s accepts only im.<field> references (%s), got %q", t.EffectiveProvider(), strings.Join(IMVarFields, ", "), ref)
		}
	default:
		if !triggerRefRE.MatchString(ref) {
			return fmt.Errorf("invalid reference %q", ref)
		}
	}
	return nil
}
