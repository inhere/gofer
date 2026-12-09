package review

import (
	"context"
	"testing"
)

// locateRepo builds a repository where "x := 1" occurs twice and the second place is the
// one the reviewed commit added.
func locateRepo(t *testing.T) (dir, base, head string) {
	t.Helper()
	dir = newRepo(t)
	base = commit(t, dir, "one", map[string]string{"a.go": "package a\n\nfunc A() {\n\tx := 1\n\t_ = x\n}\n"})
	head = commit(t, dir, "two", map[string]string{"a.go": "package a\n\nfunc A() {\n\tx := 1\n\t_ = x\n}\n\nfunc B() {\n\tx := 1\n\t_ = x\n}\n"})
	return dir, base, head
}

// TestLocate covers an unambiguous hit, preferring the changed hunk, an ambiguous hit and
// a snippet the reviewed version does not contain.
func TestLocate(t *testing.T) {
	ctx := context.Background()
	dir, base, head := locateRepo(t)
	hunks, err := Hunks(ctx, dir, base, head, "a.go")
	if err != nil {
		t.Fatalf("Hunks: %v", err)
	}
	if len(hunks) != 1 || hunks[0].Start != 7 || hunks[0].End != 11 {
		t.Fatalf("hunks = %+v, want one hunk 7..11", hunks)
	}

	loc := Locate(ctx, dir, head, Finding{Path: "a.go", ExistingCode: "x := 1"}, hunks)
	if loc.Unlocated || loc.Ambiguous || loc.LineStart != 9 || loc.LineEnd != 9 {
		t.Errorf("a snippet inside the hunk = %+v, want line 9", loc)
	}

	// A multi-line snippet matches whatever the indentation is.
	loc = Locate(ctx, dir, head, Finding{Path: "a.go", ExistingCode: "        x := 1\n  _ = x"}, hunks)
	if loc.Unlocated || loc.LineStart != 9 || loc.LineEnd != 10 {
		t.Errorf("multi-line snippet = %+v, want lines 9..10", loc)
	}

	// Without the hunk hint both occurrences are equal candidates.
	loc = Locate(ctx, dir, head, Finding{Path: "a.go", ExistingCode: "x := 1"}, nil)
	if loc.Unlocated || !loc.Ambiguous || loc.LineStart != 4 {
		t.Errorf("ambiguous snippet = %+v, want the first occurrence, flagged", loc)
	}

	loc = Locate(ctx, dir, head, Finding{Path: "a.go", ExistingCode: "x := 42", Line: 12}, hunks)
	if !loc.Unlocated {
		t.Errorf("an absent snippet = %+v, want unlocated", loc)
	}

	loc = Locate(ctx, dir, head, Finding{Path: "nope.go", ExistingCode: "x := 1"}, hunks)
	if !loc.Unlocated {
		t.Errorf("a path the reviewed version lacks = %+v, want unlocated", loc)
	}

	loc = Locate(ctx, dir, head, Finding{Path: "a.go"}, hunks)
	if !loc.Unlocated {
		t.Errorf("a finding without existing_code = %+v, want unlocated", loc)
	}
}

// TestHunksSkipsDeletionOnlyHunk: a hunk that only removes lines has no head-side range.
func TestHunksSkipsDeletionOnlyHunk(t *testing.T) {
	ctx := context.Background()
	dir := newRepo(t)
	base := commit(t, dir, "one", map[string]string{"a.go": "package a\n\nvar A = 1\nvar B = 2\n"})
	head := commit(t, dir, "two", map[string]string{"a.go": "package a\n\nvar A = 1\n"})
	hunks, err := Hunks(ctx, dir, base, head, "a.go")
	if err != nil {
		t.Fatalf("Hunks: %v", err)
	}
	for _, h := range hunks {
		if h.End < h.Start {
			t.Errorf("hunk %+v has no head-side lines and must be dropped", h)
		}
	}
}
