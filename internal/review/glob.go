package review

import (
	"regexp"
	"strings"
	"sync"
)

// MatchGlob reports whether path matches the glob pattern. Supported wildcards, which is
// what a review rule needs:
//
//   - any run of characters inside one path segment
//     **  any run of characters across segments; `**/` also matches no directory at all
//     ?   exactly one character inside one path segment
//
// Everything else is literal. Both the pattern and the path are slash-separated; a
// backslash is read as a separator, so a pattern written for Windows behaves the same.
// The module has no glob dependency that understands `**` (design 决策 6, SR1403).
func MatchGlob(pattern, path string) bool {
	re, ok := compiledGlob(pattern)
	if !ok {
		return false
	}
	return re.MatchString(normalizeSlashes(path))
}

// globCache holds the compiled matcher of each pattern: a manifest matches every rule
// against every file, so the same few patterns compile once.
var globCache sync.Map // map[string]*regexp.Regexp (or globError for an unusable pattern)

// globError marks a pattern that can not be compiled, so it is not retried.
type globError struct{}

func compiledGlob(pattern string) (*regexp.Regexp, bool) {
	if v, ok := globCache.Load(pattern); ok {
		if re, ok := v.(*regexp.Regexp); ok {
			return re, true
		}
		return nil, false
	}
	re, err := regexp.Compile(globToRegexp(pattern))
	if err != nil {
		globCache.Store(pattern, globError{})
		return nil, false
	}
	globCache.Store(pattern, re)
	return re, true
}

// globToRegexp translates one glob into an anchored regular expression.
func globToRegexp(pattern string) string {
	pattern = normalizeSlashes(pattern)
	var b strings.Builder
	b.WriteString("^")
	for i := 0; i < len(pattern); i++ {
		switch c := pattern[i]; c {
		case '*':
			if i+1 < len(pattern) && pattern[i+1] == '*' {
				i++
				if i+1 < len(pattern) && pattern[i+1] == '/' {
					i++
					b.WriteString("(?:.*/)?")
				} else {
					b.WriteString(".*")
				}
				continue
			}
			b.WriteString("[^/]*")
		case '?':
			b.WriteString("[^/]")
		default:
			if strings.IndexByte(`.+()|[]{}^$\`, c) >= 0 {
				b.WriteByte('\\')
			}
			b.WriteByte(c)
		}
	}
	b.WriteString("$")
	return b.String()
}

// normalizeSlashes reads a Windows path the same way as a git path.
func normalizeSlashes(s string) string { return strings.ReplaceAll(s, `\`, "/") }
