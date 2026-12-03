package stage

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/project"
	"github.com/inhere/gofer/internal/testutil/wait"
)

// nestedRepoAt makes a git repository with one commit at dir below the fixture's project root.
func nestedRepoAt(t *testing.T, root, rel string) string {
	t.Helper()
	dir := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	gitIn(t, dir, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, dir, "add", "-A")
	gitIn(t, dir, "commit", "-q", "-m", "init")
	return dir
}

// countGrep counts the auto-link scan's `git grep` runs (one per repository per scan).
func countGrep(svc *Service) *atomic.Int64 {
	var n atomic.Int64
	svc.git = func(dir string, capBytes int, args ...string) (string, error) {
		if len(args) > 0 && args[0] == "grep" {
			n.Add(1)
		}
		return project.GitRO(dir, capBytes, args...)
	}
	return &n
}

// A design-step flow whose doc is not there yet is viewed again and again; the answer of a
// repository depends on its HEAD only, so no later view runs git while HEAD stays, and a commit
// in the repository is seen at once (no waiting for a time limit).
func TestAutoLinkScanRepeatsNoGitWhileHeadStays(t *testing.T) {
	f := newFix(t)
	f.commit("README.md", "readme\n")
	for i := 0; i < 4; i++ {
		nestedRepoAt(t, f.repo, fmt.Sprintf("nested%d", i))
	}
	greps := countGrep(f.svc)
	id := f.item(TemplateFeature)

	if g := f.gate(id); g.OK {
		t.Fatalf("no design doc yet: %+v", g)
	}
	first := greps.Load()
	if first != 5 {
		t.Fatalf("the first view should grep the root and its 4 nested repositories once each, got %d", first)
	}
	for i := 0; i < 5; i++ {
		f.gate(id)
	}
	if got := greps.Load(); got != first {
		t.Fatalf("views with an unchanged HEAD ran git again: %d after the first, %d after five more", first, got)
	}

	f.commit("docs/design/2026-01-01-x-design.md", "# x\n> issue: gofer-1\n")
	if g := f.gate(id); !g.OK {
		t.Fatalf("a new commit must be picked up at once: %+v", g)
	}
	if got := f.docLinks(id, jobstore.WorkDocRoleDesign); len(got) != 1 {
		t.Fatalf("design links = %v", got)
	}
	if after := greps.Load(); after-first != 1 {
		t.Fatalf("only the repository whose HEAD moved is read again: %d new greps", after-first)
	}
}

// Views that arrive together share one scan: every repository is read once, not once per view.
func TestAutoLinkScanSharesConcurrentViews(t *testing.T) {
	f := newFix(t)
	f.commit("README.md", "readme\n")
	for i := 0; i < 6; i++ {
		nestedRepoAt(t, f.repo, fmt.Sprintf("nested%d", i))
	}
	id := f.item(TemplateFeature)
	f.svc.docScan.mu.Lock()
	f.svc.docScan.m = nil // a cold scan
	f.svc.docScan.mu.Unlock()
	greps := countGrep(f.svc)
	// Hold every grep until all the views are in, so none can finish before the others join.
	release := make(chan struct{})
	var started atomic.Int64
	inner := f.svc.git
	f.svc.git = func(dir string, capBytes int, args ...string) (string, error) {
		if len(args) > 0 && args[0] == "grep" {
			started.Add(1)
			<-release
		}
		return inner(dir, capBytes, args...)
	}
	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := f.svc.Status(id); err != nil {
				t.Errorf("status: %v", err)
			}
		}()
	}
	wait.Until(t, 10*time.Second, "the other views join the scan in flight", func() bool {
		f.svc.scanFlight.mu.Lock()
		defer f.svc.scanFlight.mu.Unlock()
		for _, c := range f.svc.scanFlight.calls {
			if c.shared >= 4 {
				return true
			}
		}
		return false
	})
	close(release)
	wg.Wait()
	if got := greps.Load(); got != 7 {
		t.Fatalf("concurrent views ran %d greps for 7 repositories, want one scan", got)
	}
}

// What was cached for the 「等我」 list never decides a write: done sees a design doc committed a
// moment ago even though the gate of the same flow was derived (and kept) just before.
func TestDoneIgnoresTheCachedGate(t *testing.T) {
	f := newFix(t)
	f.commit("README.md", "readme\n")
	id := f.item(TemplateFeature)
	if _, err := f.svc.Waiting(nil); err != nil {
		t.Fatal(err)
	}
	f.commit("docs/design/2026-01-01-x-design.md", "# x\n> issue: gofer-1\n")
	res, err := f.svc.Done(id, "human:a")
	if err != nil || !res.Advanced {
		t.Fatalf("done = %+v %v: the write must judge the gate afresh", res, err)
	}
}

func TestRepoHead(t *testing.T) {
	f := newFix(t)
	sha := f.commit("a.txt", "a\n")
	if got := repoHead(f.repo); got != sha {
		t.Fatalf("branch: %q want %q", got, sha)
	}
	f.git("pack-refs", "--all")
	if err := os.Remove(filepath.Join(f.repo, ".git", "refs", "heads", "main")); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if got := repoHead(f.repo); got != sha {
		t.Fatalf("packed ref: %q want %q", got, sha)
	}
	wt := filepath.Join(t.TempDir(), "wt")
	f.git("worktree", "add", "-q", "-b", "side", wt)
	if got := repoHead(wt); got != sha {
		t.Fatalf("linked work tree: %q want %q", got, sha)
	}
	f.git("checkout", "-q", "--detach")
	if got := repoHead(f.repo); got != sha {
		t.Fatalf("detached: %q want %q", got, sha)
	}
	if got := repoHead(t.TempDir()); got != "" {
		t.Fatalf("not a repository: %q", got)
	}
}

func TestSkipTempReposLeavesOutScratchCopies(t *testing.T) {
	got := skipTempRepos([]string{"app", "tmp/wt/a", "lib/tmp/b", "group/sub", ".worktrees/x", "tmpl/c"})
	want := []string{"app", "group/sub", "tmpl/c"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("skipTempRepos = %v, want %v", got, want)
	}
}
