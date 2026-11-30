package commands

import (
	"net/http"
	"strings"

	"github.com/gookit/color"
	"github.com/gookit/gcli/v3"

	"github.com/inhere/gofer/internal/client"
)

// project_scope_hint.go answers the one confusion the caller ceiling is designed to create
// (design「用户与调用方」): a caller WITH a project ceiling that asks for a project outside it
// gets the same 404 a missing project gets — the server will not say "it exists but you may
// not see it" — and the operator then goes looking for a project registration that was never
// missing.
//
// The server's answer stays as it is (not leaking existence is the point). The CLI appends
// the hint at the ONE place every command's error passes through (the app-level error hook),
// never in the individual commands.

// projectScopeHintHook is the app-level error hook. A prefix hook, not an exact-event
// handler: gcli installs its own exact handler that prints the ERROR line, and registering an
// exact one here would suppress that print (gcli only adds its default when the event has no
// hook). Prefix hooks run after it, so the hint lands below the error.
func projectScopeHintHook(ctx *gcli.HookCtx) bool {
	if ctx == nil {
		return false
	}
	errVal := ctx.Get("err")
	err, ok := errVal.(error)
	if !ok || err == nil {
		return false
	}
	if hint := projectScopeHint(err); hint != "" {
		color.Println(hint)
	}
	return false // never stops the other handlers
}

// projectScopeHint returns the hint line for err, or "" when err is not a "no such project"
// failure.
//
// Recognized by what the CLI already knows: a 404 from the server whose text names a project
// (the ceiling's out-of-scope answer is `not found: project <key> not found`, a submit is
// `job rejected: unknown project: unknown project "<key>"`), or the locally built
// `unknown project "<key>" on the server` of a dual-mode command whose project list is
// filtered by the same ceiling. Any other 404 (an unknown job, a missing file, an unknown
// route) and every non-404 failure stay as they are.
func projectScopeHint(err error) string {
	if err == nil {
		return ""
	}
	msg := strings.ToLower(err.Error())
	if status := client.StatusOf(err); status != 0 {
		if status != http.StatusNotFound || !strings.Contains(msg, "project") {
			return ""
		}
		return cliText("cli.project.err.ceiling_scope_hint")
	}
	// No HTTP status: only the local "unknown project" text qualifies. Requiring both words
	// keeps a usage error such as `project show requires a <key> argument` out of it.
	if !strings.Contains(msg, "unknown project") {
		return ""
	}
	return cliText("cli.project.err.ceiling_scope_hint")
}
