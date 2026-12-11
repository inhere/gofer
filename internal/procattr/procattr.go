// Package procattr holds the one platform-specific tweak every NON-interactive child
// process needs: a gofer process that owns no console of its own (a `serve` started by
// the Windows service manager, a job runner under it) that starts a console program
// (git, claude.cmd, npx ...) makes Windows open a fresh console window for EVERY such
// child. Background suppresses that. A `-d` daemon is covered twice over: it is started
// with CREATE_NO_WINDOW, so it owns a hidden console its children inherit
// (daemon_windows.go), and every exec site also calls Background.
//
// It is the only supported way to start a background helper process (G022: a leaf
// package, imported by everyone, importing nothing of ours). A guard test
// (TestExecCallsUseBackground) fails the build of any new exec.Command call site that
// neither calls Background nor is on its allow-list.
package procattr

import "os/exec"

// Background configures cmd to run without opening a console window on Windows. It
// MERGES into an existing SysProcAttr / CreationFlags instead of replacing them and is a
// no-op on every other platform. Call it before cmd.Start/Run/Output.
//
// Do NOT use it on a detached daemon start: daemon_windows.go owns that path and sets
// CREATE_NO_WINDOW itself (adding it there would be redundant, and DETACHED_PROCESS —
// which must not be combined with CREATE_NO_WINDOW — is exactly what made those
// children pop windows). Interactive children that should share the user's console (an
// editor) also must not use it.
func Background(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	background(cmd)
}
