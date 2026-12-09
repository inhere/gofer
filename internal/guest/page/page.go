// Package page holds what the guest routes serve to visitors: the plain-text usage note written for
// agents (GET /g/<group>) and the three files of the visitor web page. The page is plain text only
// and loads its script and style from the same origin — no inline script or style — so the
// response's CSP can be default-src 'self'.
package page

import (
	_ "embed"
	"strings"
)

// HTML is the visitor page (GET /g/<group> for a browser).
//
//go:embed guest.html
var HTML []byte

// JS is the page's script, served from the same origin.
//
//go:embed guest.js
var JS []byte

// CSS is the page's style sheet, served from the same origin.
//
//go:embed guest.css
var CSS []byte

//go:embed usage.txt
var usageTemplate string

// Usage renders the plain-text usage note for the invite link base (for example
// "https://host:8080"). It does not depend on the group at all, so the same text comes back for a
// group that exists and one that does not, and tells a stranger nothing about which groups there
// are; the curl examples take the group id from the visitor's own link.
func Usage(base string) string {
	return strings.ReplaceAll(usageTemplate, "{{BASE}}", base)
}
