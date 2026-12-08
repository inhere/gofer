//go:build windows

package proctree

import (
	"testing"

	"golang.org/x/sys/windows"
)

func TestJobLimitFlagsKillOnCloseAndBreakawayOnlyWhenAsked(t *testing.T) {
	plain, detach := New().limitFlags(), NewAllowBreakaway().limitFlags()
	for _, f := range []uint32{plain, detach} {
		if f&windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE == 0 {
			t.Fatal("job object must kill descendants when its handle closes")
		}
	}
	// An ordinary job's tree must not let a child break away: the MSYS runtime behind
	// Git Bash asks for breakaway whenever it is allowed, so `bash -lc "<server>"` left
	// the server running after its job timed out.
	if plain&windows.JOB_OBJECT_LIMIT_BREAKAWAY_OK != 0 {
		t.Fatal("an ordinary job object must not allow breakaway")
	}
	if plain&windows.JOB_OBJECT_LIMIT_SILENT_BREAKAWAY_OK != 0 {
		t.Fatal("an ordinary job object must not let children leave silently")
	}
	if detach&windows.JOB_OBJECT_LIMIT_BREAKAWAY_OK == 0 {
		t.Fatal("a gofer daemon tree must allow explicit breakaway")
	}
}
