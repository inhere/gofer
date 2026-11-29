package config

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	yaml "github.com/goccy/go-yaml"
)

// Helpers of the offline repair commands (配置入库 P2 T5): checking stored entries one by
// one, printing an entry value without its secrets, and renewing the store marker in a file
// without touching any other byte.

// EntryProblem names one stored entry that does not decode.
type EntryProblem struct {
	Path string
	Err  error
}

// CheckEntries decodes every entry strictly on its own, as ApplyEntries does, and returns
// the ones that fail, sorted by path. It does not merge: a clean result still needs the
// merged load (LoadMerged) to catch cross-entry problems.
func CheckEntries(entries []Entry) []EntryProblem {
	var out []EntryProblem
	for _, e := range entries {
		ref, err := parseEntryPath(e.Path)
		if err != nil {
			out = append(out, EntryProblem{Path: e.Path, Err: err})
			continue
		}
		if _, err := decodeEntry(ref, e); err != nil {
			out = append(out, EntryProblem{Path: e.Path, Err: err})
		}
	}
	slices.SortStableFunc(out, func(a, b EntryProblem) int { return strings.Compare(a.Path, b.Path) })
	return out
}

// maskedValue is what a secret value prints as.
const maskedValue = "***"

var (
	// secretKeyRe matches a YAML key whose value is a secret. Names ending in _env or _file
	// only say WHERE a secret comes from and stay readable.
	secretKeyRe = regexp.MustCompile(`(?i)(token|secret|password|passwd|api_?key|credential|authorization|private_?key|access_?key)`)
	// secretBlockKeys hold maps whose every value may be a secret.
	secretBlockKeys = map[string]bool{"env": true, "headers": true, "auth": true, "secrets": true}
	yamlKeyLineRe   = regexp.MustCompile(`^(\s*(?:-\s+)?)([A-Za-z0-9_.\-"']+)(\s*:\s*)(.*)$`)
)

// MaskEntryYAML returns valueYAML with the values of secret-looking keys replaced. It works
// on the text, line by line, because a broken entry (the case the offline commands exist
// for) may not parse at all.
func MaskEntryYAML(valueYAML string) string {
	lines := strings.Split(valueYAML, "\n")
	blockIndent := -1
	for i, ln := range lines {
		trimmed := strings.TrimSpace(ln)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		indent := len(ln) - len(strings.TrimLeft(ln, " \t"))
		if blockIndent >= 0 {
			if indent > blockIndent {
				if m := yamlKeyLineRe.FindStringSubmatch(strings.TrimRight(ln, "\r")); m != nil && strings.TrimSpace(m[4]) != "" {
					lines[i] = m[1] + m[2] + m[3] + maskedValue + lineEnding(ln)
				} else if m == nil {
					lines[i] = ln[:indent] + maskedValue + lineEnding(ln)
				}
				continue
			}
			blockIndent = -1
		}
		m := yamlKeyLineRe.FindStringSubmatch(strings.TrimRight(ln, "\r"))
		if m == nil {
			continue
		}
		key := strings.Trim(m[2], `"'`)
		val := strings.TrimSpace(m[4])
		switch {
		case val == "" && secretBlockKeys[strings.ToLower(key)]:
			blockIndent = indent
		case val != "" && !strings.HasSuffix(strings.ToLower(key), "_env") && !strings.HasSuffix(strings.ToLower(key), "_file") && secretKeyRe.MatchString(key):
			lines[i] = m[1] + m[2] + m[3] + maskedValue + lineEnding(ln)
		}
	}
	return strings.Join(lines, "\n")
}

func lineEnding(ln string) string {
	if strings.HasSuffix(ln, "\r") {
		return "\r"
	}
	return ""
}

var (
	markerKeyRe   = regexp.MustCompile(`^config_store\s*:(.*)$`)
	markerIDRe    = regexp.MustCompile(`^(\s+id\s*:\s*)("[^"]*"|'[^']*'|[^\s#]+)(.*)$`)
	markerFlowRe  = regexp.MustCompile(`^\s*\{[^}]*\}`)
	markerBlankRe = regexp.MustCompile(`^\s*(#.*)?$`)
)

// RewriteStoreMarker returns data with the id of its top-level `config_store` marker set to
// newID; every other byte (comments, line endings, other keys) stays as it was. It refuses a
// document without the marker, and verifies the result by decoding it again.
func RewriteStoreMarker(data []byte, newID string) ([]byte, error) {
	lines := strings.SplitAfter(string(data), "\n")
	for i, ln := range lines {
		body := strings.TrimRight(ln, "\r\n")
		m := markerKeyRe.FindStringSubmatch(body)
		if m == nil {
			continue
		}
		eol := ln[len(body):]
		rest := m[1]
		if strings.TrimSpace(rest) != "" && !strings.HasPrefix(strings.TrimSpace(rest), "#") {
			// Inline value: a flow map, or null / ~.
			var tail string
			if loc := markerFlowRe.FindString(rest); loc != "" {
				tail = rest[len(loc):]
			} else {
				tail = ""
			}
			lines[i] = "config_store: {id: " + newID + "}" + tail + eol
			return verifyMarker(lines, newID)
		}
		// Block form: the id line is among the indented lines that follow.
		for j := i + 1; j < len(lines); j++ {
			b := strings.TrimRight(lines[j], "\r\n")
			if markerBlankRe.MatchString(b) {
				continue
			}
			if !strings.HasPrefix(b, " ") && !strings.HasPrefix(b, "\t") {
				break
			}
			if im := markerIDRe.FindStringSubmatch(b); im != nil {
				quote := ""
				if q := im[2][0]; q == '"' || q == '\'' {
					quote = string(q)
				}
				lines[j] = im[1] + quote + newID + quote + im[3] + lines[j][len(b):]
				return verifyMarker(lines, newID)
			}
		}
		// A marker without an id: add one right under the key.
		if eol == "" {
			eol = "\n"
			lines[i] += eol
		}
		lines = append(lines[:i+1], append([]string{"  id: " + newID + eol}, lines[i+1:]...)...)
		return verifyMarker(lines, newID)
	}
	return nil, fmt.Errorf("config: no top-level config_store marker to rewrite")
}

func verifyMarker(lines []string, newID string) ([]byte, error) {
	out := []byte(strings.Join(lines, ""))
	var doc map[string]any
	if err := yaml.Unmarshal(out, &doc); err != nil {
		return nil, fmt.Errorf("config: rewriting the store marker produced an unreadable document: %w", err)
	}
	m, _ := doc["config_store"].(map[string]any)
	if got := fmt.Sprint(m["id"]); got != newID {
		return nil, fmt.Errorf("config: rewriting the store marker did not take effect (marker reads %q)", got)
	}
	return out, nil
}
