package stage

import (
	"strings"
	"sync/atomic"
	"testing"

	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/project"
)

// countingGit runs the real git and counts the document reads (git show) and HEAD resolutions.
func countingGit(shows, revParses *atomic.Int32) GitRunner {
	return func(dir string, capBytes int, args ...string) (string, error) {
		if len(args) > 0 {
			switch args[0] {
			case "show":
				shows.Add(1)
			case "rev-parse":
				revParses.Add(1)
			}
		}
		return project.GitRO(dir, capBytes, args...)
	}
}

// feedbackOf is the review feedback of the item's newest round ("" when there is none).
func (f *fix) feedbackOf(id string) string {
	f.t.Helper()
	ws, ok, err := f.store.GetWorkStage(id)
	if err != nil || !ok {
		f.t.Fatalf("stage of %s: %v %v", id, ok, err)
	}
	item, ok, err := f.store.GetWorkItem(id)
	if err != nil || !ok {
		f.t.Fatalf("item of %s: %v %v", id, ok, err)
	}
	summary, _ := f.svc.reviewFeedback(ws, item)
	return summary
}

// A review round reads each document at the round's commit; reading the same document at the same
// commit again (the next round of a flow, another flow of the project) must not run git show over
// it a second time, while a new commit is read again.
func TestReviewFeedbackReadsADocumentOncePerCommit(t *testing.T) {
	f := newFix(t)
	var shows, revParses atomic.Int32
	f.svc = New(Deps{
		Store: f.store, Config: func() *config.Config { return f.cfg }, Sync: true,
		Git: countingGit(&shows, &revParses),
	})
	id, _ := f.inReview()
	f.annotate(id, 1, jobstore.AnnKindComment, "the store keeps rows", "tighten this")
	shows.Store(0) // only the rounds below are counted (starting the flow reads documents too)

	first := f.feedbackOf(id)
	if !strings.Contains(first, "tighten this") || !strings.Contains(first, "§") {
		t.Fatalf("feedback = %q, want the annotation with the section its quote sits in", first)
	}
	if got := shows.Load(); got != 1 {
		t.Fatalf("document reads = %d, want 1", got)
	}

	// The same commit, read again: the text comes from the cache.
	if again := f.feedbackOf(id); again != first {
		t.Fatalf("second feedback = %q, want %q", again, first)
	}
	if got := shows.Load(); got != 1 {
		t.Fatalf("document reads after the second round = %d, want still 1", got)
	}
	if got := revParses.Load(); got == 0 {
		t.Fatal("HEAD must be resolved to a commit, not read as HEAD")
	}

	// A new commit is a new key: the document is read again.
	f.commit(designDoc, "# gofer-1 design\n\n## 2.1 Storage\nthe store keeps rows\ntighten this\n")
	if next := f.feedbackOf(id); !strings.Contains(next, "tighten this") {
		t.Fatalf("feedback after the new commit = %q", next)
	}
	if got := shows.Load(); got != 2 {
		t.Fatalf("document reads after the new commit = %d, want 2", got)
	}
}

func TestDocContentCacheEvictsTheLeastRecentlyUsed(t *testing.T) {
	f := newFix(t)
	var shows, revParses atomic.Int32
	f.svc = New(Deps{
		Store: f.store, Config: func() *config.Config { return f.cfg }, Sync: true,
		Git: countingGit(&shows, &revParses),
	})
	dir, sha := f.repo, strings.Repeat("a", 40)
	for i := 0; i < docContentMax; i++ {
		f.svc.docContent.put(docContentKey{repo: dir, sha: sha, path: "docs/design/" + strings.Repeat("x", i+1) + ".md"}, "body")
	}
	if len(f.svc.docContent.m) != docContentMax {
		t.Fatalf("cached entries = %d, want %d", len(f.svc.docContent.m), docContentMax)
	}
	seen := docContentKey{repo: dir, sha: sha, path: "docs/design/seen.md"}
	f.svc.docContent.put(seen, "seen body") // the cache is full: the oldest entry goes
	if len(f.svc.docContent.m) != docContentMax {
		t.Fatalf("cached entries = %d, want %d", len(f.svc.docContent.m), docContentMax)
	}
	oldest := docContentKey{repo: dir, sha: sha, path: "docs/design/" + strings.Repeat("x", 1) + ".md"}
	if _, ok := f.svc.docContent.get(oldest); ok {
		t.Fatal("the least recently used entry must be evicted")
	}
	if text, ok := f.svc.docContent.get(seen); !ok || text != "seen body" {
		t.Fatalf("the newest entry = %q %v, want its body", text, ok)
	}
}
