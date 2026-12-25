package job

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// initGitRepo creates a git repo under dir, writes + commits tracked.txt, then
// modifies it (an uncommitted tracked change) so `git diff` is non-empty. It
// skips the test if git is not on PATH. Returns dir for convenience.
func initGitRepo(t *testing.T, dir string) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH; skipping git-diff test")
	}
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		// Deterministic identity so commit works in a clean CI env.
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init")
	tracked := filepath.Join(dir, "tracked.txt")
	if err := os.WriteFile(tracked, []byte("original\n"), 0o644); err != nil {
		t.Fatalf("write tracked: %v", err)
	}
	run("add", "tracked.txt")
	run("commit", "-m", "initial")
	// Uncommitted tracked change → git diff is non-empty.
	if err := os.WriteFile(tracked, []byte("modified content\n"), 0o644); err != nil {
		t.Fatalf("modify tracked: %v", err)
	}
	return dir
}

// TestCaptureDiffGitRepo proves a tracked uncommitted change yields a non-empty
// --stat summary AND a changes.diff dropped into resultDir containing the change.
func TestCaptureDiffGitRepo(t *testing.T) {
	t.Parallel()
	repo := initGitRepo(t, t.TempDir())
	resultDir := t.TempDir()

	summary := captureDiff(repo, resultDir, "")
	if summary == "" {
		t.Fatalf("captureDiff on a modified git repo returned empty --stat summary")
	}
	if !strings.Contains(summary, "tracked.txt") {
		t.Fatalf("--stat summary should mention the changed file, got %q", summary)
	}

	diffPath := filepath.Join(resultDir, "changes.diff")
	b, err := os.ReadFile(diffPath)
	if err != nil {
		t.Fatalf("changes.diff not written: %v", err)
	}
	full := string(b)
	if !strings.Contains(full, "tracked.txt") || !strings.Contains(full, "modified content") {
		t.Fatalf("changes.diff missing the tracked change, got:\n%s", full)
	}

	// changes.diff must be 0644 on platforms with POSIX mode bits.
	fi, err := os.Stat(diffPath)
	if err != nil {
		t.Fatalf("stat changes.diff: %v", err)
	}
	if perm := fi.Mode().Perm(); runtime.GOOS != "windows" && perm != 0o644 {
		t.Fatalf("changes.diff perm=%o, want 0644", perm)
	}
}

// TestCaptureDiffSinglePassMatchesStat verifies that the combined
// patch-with-stat call is split without changing either public artifact: the
// stored summary equals `git diff --stat`, and changes.diff equals `git diff`.
func TestCaptureDiffSinglePassMatchesStat(t *testing.T) {
	t.Parallel()
	repo := initGitRepo(t, t.TempDir())
	resultDir := t.TempDir()

	run := func(args ...string) []byte {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0")
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return out
	}
	wantStat := run("diff", "--stat")
	wantPatch := run("diff")
	gotStat := captureDiff(repo, resultDir, "")
	if gotStat != string(wantStat) {
		t.Fatalf("combined diff stat mismatch:\n got %q\nwant %q", gotStat, wantStat)
	}
	gotPatch, err := os.ReadFile(filepath.Join(resultDir, "changes.diff"))
	if err != nil {
		t.Fatalf("changes.diff not written: %v", err)
	}
	if string(gotPatch) != string(wantPatch) {
		t.Fatalf("combined diff patch mismatch:\n got %q\nwant %q", gotPatch, wantPatch)
	}
}

// TestCaptureDiffNonGit proves a plain (non-git) directory yields "" and writes
// no changes.diff.
func TestCaptureDiffNonGit(t *testing.T) {
	t.Parallel()
	plain := t.TempDir()
	resultDir := t.TempDir()

	if got := captureDiff(plain, resultDir, ""); got != "" {
		t.Fatalf("captureDiff on non-git dir should be \"\", got %q", got)
	}
	if _, err := os.Stat(filepath.Join(resultDir, "changes.diff")); !os.IsNotExist(err) {
		t.Fatalf("non-git dir must not write changes.diff (err=%v)", err)
	}
}

// TestCaptureDiffCleanGitRepo proves a git repo with no uncommitted changes
// yields an empty summary and no changes.diff (full diff is empty → not written).
func TestCaptureDiffCleanGitRepo(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	// init + commit, but DO NOT modify afterwards → clean tree.
	repo := initGitRepo(t, dir)
	// Revert the modification so the tree is clean again.
	cmd := exec.Command("git", "checkout", "--", "tracked.txt")
	cmd.Dir = repo
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git checkout: %v\n%s", err, out)
	}

	resultDir := t.TempDir()
	if got := captureDiff(repo, resultDir, ""); got != "" {
		t.Fatalf("clean git repo should yield empty summary, got %q", got)
	}
	if _, err := os.Stat(filepath.Join(resultDir, "changes.diff")); !os.IsNotExist(err) {
		t.Fatalf("clean git repo must not write changes.diff (err=%v)", err)
	}
}

// TestRunGitMissingBinary proves runGit degrades gracefully (nil, no panic) when
// "git" cannot be found, by running with a PATH that has no git. isGitWorkTree
// then reports false so the whole capture degrades to "".
func TestRunGitMissingBinary(t *testing.T) {
	// Empty PATH so exec.LookPath("git") inside CommandContext fails to start.
	t.Setenv("PATH", "")
	ctx := context.Background()

	if out := runGit(ctx, t.TempDir(), 256, "rev-parse", "--is-inside-work-tree"); out != nil {
		t.Fatalf("runGit with no git on PATH should return nil, got %q", out)
	}
	if isGitWorkTree(ctx, t.TempDir()) {
		t.Fatalf("isGitWorkTree must be false when git is unavailable")
	}
	if got := captureDiff(t.TempDir(), t.TempDir(), ""); got != "" {
		t.Fatalf("captureDiff must degrade to \"\" when git is unavailable, got %q", got)
	}
}

// TestRunGitTruncatesOutput proves runGit honours the cap by reading at most
// capBytes. We use `git rev-parse --is-inside-work-tree` (output "true\n", 5
// bytes) capped to 2 bytes → "tr".
func TestRunGitTruncatesOutput(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	repo := initGitRepo(t, t.TempDir())
	out := runGit(context.Background(), repo, 2, "rev-parse", "--is-inside-work-tree")
	if len(out) > 2 {
		t.Fatalf("runGit cap=2 returned %d bytes: %q", len(out), out)
	}
}

func gitOutT(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func commitFile(t *testing.T, repo, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(repo, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	gitOutT(t, repo, "add", name)
	gitOutT(t, repo, "commit", "-m", "add "+name)
}

func readChangesDiff(t *testing.T, dir string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "changes.diff"))
	if err != nil {
		t.Fatalf("read changes.diff: %v", err)
	}
	return string(b)
}

// gofer-3nxa.6: a plain job's own commits (base..HEAD) join the diff as a committed section.
func TestCaptureDiffCommittedOnly(t *testing.T) {
	t.Parallel()
	repo := initGitRepo(t, t.TempDir())
	gitOutT(t, repo, "checkout", "--", "tracked.txt") // clean tree
	base := gitOutT(t, repo, "rev-parse", "HEAD")
	commitFile(t, repo, "new.txt", "hello\n")
	resultDir := t.TempDir()

	summary := captureDiff(repo, resultDir, base)
	if !strings.Contains(summary, "committed") || !strings.Contains(summary, "new.txt") {
		t.Fatalf("summary = %q", summary)
	}
	body := readChangesDiff(t, resultDir)
	if !strings.Contains(body, "=== committed (") || strings.Contains(body, "=== uncommitted ===") {
		t.Fatalf("body sections wrong: %q", body)
	}
	if got := DiffFiles(body); len(got) != 1 || got[0] != "new.txt" {
		t.Fatalf("DiffFiles = %q", got)
	}
}

func TestCaptureDiffCommittedAndUncommitted(t *testing.T) {
	t.Parallel()
	repo := initGitRepo(t, t.TempDir()) // tracked.txt modified, uncommitted
	gitOutT(t, repo, "stash")
	base := gitOutT(t, repo, "rev-parse", "HEAD")
	commitFile(t, repo, "new.txt", "hello\n")
	gitOutT(t, repo, "stash", "pop")
	resultDir := t.TempDir()

	captureDiff(repo, resultDir, base)
	body := readChangesDiff(t, resultDir)
	if !strings.Contains(body, "=== committed (") || !strings.Contains(body, "=== uncommitted ===") {
		t.Fatalf("want both sections: %q", body)
	}
	got := DiffFiles(body)
	if len(got) != 2 || got[0] != "new.txt" || got[1] != "tracked.txt" {
		t.Fatalf("DiffFiles = %q", got)
	}
}

// No base, base == HEAD (no commits) and a non-ancestor base all keep the old output.
func TestCaptureDiffIgnoresBaseWithoutOwnCommits(t *testing.T) {
	t.Parallel()
	repo := initGitRepo(t, t.TempDir())
	head := gitOutT(t, repo, "rev-parse", "HEAD")
	want := captureDiff(repo, t.TempDir(), "")
	if want == "" {
		t.Fatal("expected uncommitted summary")
	}
	// a commit on a side branch is not an ancestor of HEAD
	gitOutT(t, repo, "stash")
	gitOutT(t, repo, "checkout", "-b", "side")
	commitFile(t, repo, "side.txt", "x\n")
	side := gitOutT(t, repo, "rev-parse", "HEAD")
	gitOutT(t, repo, "checkout", "-")
	gitOutT(t, repo, "stash", "pop")
	for name, base := range map[string]string{"head": head, "non-ancestor": side, "unknown": strings.Repeat("0", 40)} {
		dir := t.TempDir()
		if got := captureDiff(repo, dir, base); got != want {
			t.Errorf("%s: summary = %q, want %q", name, got, want)
		}
		if strings.Contains(readChangesDiff(t, dir), "=== committed") {
			t.Errorf("%s: unexpected committed section", name)
		}
	}
}

func TestCaptureDiffNonGitWithBase(t *testing.T) {
	t.Parallel()
	if got := captureDiff(t.TempDir(), t.TempDir(), "abc123"); got != "" {
		t.Fatalf("non-git = %q", got)
	}
}

// A truncated body gets a trailing name list so DiffFiles still sees every file.
func TestJoinChangedFilesTruncation(t *testing.T) {
	t.Parallel()
	repo := initGitRepo(t, t.TempDir())
	gitOutT(t, repo, "checkout", "--", "tracked.txt")
	base := gitOutT(t, repo, "rev-parse", "HEAD")
	commitFile(t, repo, "out-of-scope.txt", "x\n")
	big := append([]byte("diff --git a/a.txt b/a.txt\n"), []byte(strings.Repeat("+x\n", diffFullCap/3+10))...)
	got := joinChangedFiles(context.Background(), repo, base, big)
	if !strings.Contains(string(got), changedFilesHeader) {
		t.Fatal("missing changed files trailer")
	}
	files := DiffFiles(string(got))
	if len(files) != 2 || files[1] != "out-of-scope.txt" {
		t.Fatalf("DiffFiles = %q", files)
	}
	if small := joinChangedFiles(context.Background(), repo, base, []byte("diff --git a/a b/a\n")); strings.Contains(string(small), changedFilesHeader) {
		t.Fatal("small body must stay unchanged")
	}
}
