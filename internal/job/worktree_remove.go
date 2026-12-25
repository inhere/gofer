package job

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/inhere/gofer/internal/util"
)

// RemoveWorktree removes a job's managed worktree (WT-01 `job worktree rm`). It
// refuses when the worktree still has uncommitted changes unless force is set, and
// optionally deletes the branch (the deliverable — hence opt-in). The job row's
// worktree_path is cleared on success so `ls` stops advertising a checkout that is
// gone; branch/base/head stay for audit.
//
// A checkout a LIVE job still works in is refused regardless of force: a continuation
// job continues in its source's worktree, so removing it would delete the tree the
// running job is editing. When the directory itself cannot be deleted (Windows: a
// process still holds it) but the branch and the registration can, the removal
// completes and reports a warning naming the leftover path instead of failing.
func (s *Service) RemoveWorktree(jobID string, force, deleteBranch bool) (WorktreeStatus, error) {
	st, err := s.WorktreeStatus(jobID)
	if err != nil {
		return WorktreeStatus{}, err
	}
	if !st.Exists {
		return st, fmt.Errorf("%w: %s", ErrWorktreeGone, st.Path)
	}
	if users := s.worktreeUsers(st.Path); len(users) > 0 {
		return st, fmt.Errorf("%w: %s is used by %s; wait for those jobs to finish (--force does not override this)",
			ErrWorktreeInUse, st.Path, strings.Join(users, ", "))
	}
	if st.Dirty && !force {
		return st, fmt.Errorf("%w: %s", ErrWorktreeDirty, st.Path)
	}
	ctx, cancel := context.WithTimeout(context.Background(), worktreeTimeout)
	defer cancel()
	projCfg := s.config().Projects[st.Project]
	// Unlink what the checkout ACTUALLY carries (recorded at create time) plus whatever
	// the project config lists NOW — a config entry dropped after creation is still a
	// link on disk, and one added since is harmless to try. Removal deletes the link
	// itself, never what it points at.
	wt := &worktreeRef{Path: st.Path, Branch: st.Branch, BaseSHA: st.BaseSHA,
		Links: mergeWorktreeLinks(st.Links, projCfg.WorktreeLinks())}
	warnings, err := removeWorktreeWithWarnings(ctx, wt, force, deleteBranch)
	if err != nil {
		return st, err
	}
	st.Exists = false
	st.Warnings = warnings

	// The row is the index of record: drop the path so a later `ls` does not report a
	// checkout that no longer exists. Best-effort — the removal already happened, and
	// a write failure only leaves a stale path (which `ls` reports as Exists=false).
	if res, ok := s.Get(jobID); ok {
		res.WorktreePath = ""
		if perr := s.persist(res); perr != nil {
			slog.Warn("remove worktree: clear worktree_path", "job_id", jobID, "err", perr)
		}
		s.todoWorktreeDiscarded(res)
	}
	slog.Info("job.worktree_removed", "event", "job.worktree_removed", "component", "job",
		"job_id", jobID, "path", st.Path, "branch", st.Branch, "delete_branch", deleteBranch)
	return st, nil
}

// removeWorktree runs `git worktree remove` for wt and, optionally, deletes the
// branch. It runs from the repository's MAIN checkout (derived from the worktree's
// own git dir) so it works regardless of the process's cwd. The warnings of
// removeWorktreeWithWarnings are dropped: every caller of this shape either has no
// operator to report to (retention, a temp checkout) or reports its own outcome.
func removeWorktree(ctx context.Context, wt *worktreeRef, force, deleteBranch bool) error {
	_, err := removeWorktreeWithWarnings(ctx, wt, force, deleteBranch)
	return err
}

// removeWorktreeWithWarnings is removeWorktree plus the leftovers it could not delete:
// an empty warning list means the checkout and the branch are fully gone, a non-empty
// one means everything the caller asked for was done except the directory (see
// finishCheckoutRemoval).
func removeWorktreeWithWarnings(ctx context.Context, wt *worktreeRef, force, deleteBranch bool) ([]string, error) {
	main, err := mainCheckout(ctx, wt.Path)
	if err != nil {
		return nil, err
	}
	// Unlink the dependency links FIRST, one by one, and only the links: this is the
	// step that keeps a cleanup from reaching into the main checkout's tree through a
	// junction/symlink. Done before `worktree remove` so no recursive delete ever
	// meets a link at all.
	removeWorktreeLinks(wt.Path, wt.Links)
	// Belt and braces: whatever the list above missed (a link recorded by an older row,
	// one created by hand, a nested one on a known path), any link still sitting at the
	// worktree's top level or on the way to a known path is unlinked NOW — again only
	// the link itself — so `worktree remove --force` never walks into the main tree.
	sweepWorktreeLinks(wt.Path, wt.Links)
	args := []string{"worktree", "remove"}
	if force {
		args = append(args, "--force")
	}
	var warnings []string
	if _, err := gitOut(ctx, main, append(args, wt.Path)...); err != nil {
		warnings, err = finishCheckoutRemoval(ctx, main, wt, force, err)
		if err != nil {
			return nil, err
		}
	}
	if deleteBranch && wt.Branch != "" {
		// -D (not -d): the caller has decided to discard the branch, which is usually
		// unmerged (otherwise retention would have taken the merged path); `-d` would
		// refuse and leave the branch behind AFTER its worktree is gone — half-done and
		// confusing.
		if _, err := gitOut(ctx, main, "branch", "-D", wt.Branch); err != nil {
			return nil, err
		}
	}
	return warnings, nil
}

// finishCheckoutRemoval turns a failed `git worktree remove` into one of the two honest
// outcomes instead of a bare 500:
//
//   - the checkout is GONE as far as git is concerned (git drops the files first and the
//     registration last, so on Windows a process still holding the directory leaves an
//     empty one behind after the entry is already unregistered): carry on, delete the
//     branch as asked, and return a warning naming the directory that survived. Never
//     leave "directory present, branch still there";
//   - the checkout is still registered: nothing is deleted, and ErrWorktreeBusy says so
//     with the reason, so the caller knows the removal did not happen at all.
//
// A plain `git worktree remove` refusal for uncommitted changes is reported as
// ErrWorktreeDirty: a probe can race the job that writes into the tree, and the caller's
// answer to that is --force, not a retry.
func finishCheckoutRemoval(ctx context.Context, main string, wt *worktreeRef, force bool, cause error) ([]string, error) {
	if strings.Contains(cause.Error(), "contains modified or untracked files") {
		return nil, fmt.Errorf("%w: %s", ErrWorktreeDirty, wt.Path)
	}
	if force {
		// git could not finish the directory (a locked file); with --force the contents are
		// already meant to be discarded, so delete whatever is left of it ourselves.
		if err := os.RemoveAll(wt.Path); err != nil {
			slog.Warn("job.worktree_removal_incomplete", "event", "job.worktree_removal_incomplete",
				"component", "job", "path", wt.Path, "err", err)
		}
	} else if isDir(wt.Path) {
		// Without --force the tree may hold work the caller did not agree to discard;
		// leave the files alone and let the registration decide the outcome below.
		if worktreeRegistered(ctx, main, wt.Path) {
			return nil, fmt.Errorf("%w: %s: %v", ErrWorktreeBusy, wt.Path, cause)
		}
	}
	if worktreeRegistered(ctx, main, wt.Path) {
		// A registered entry whose directory is gone is what has to be dropped here; do it for
		// THIS entry only (pruneWorktreeRegistration), not with `git worktree prune`, which
		// would also unregister checkouts that are merely missing from this filesystem.
		if err := pruneWorktreeRegistration(ctx, main, wt.Path); err != nil {
			return nil, fmt.Errorf("%w: %s: %v", ErrWorktreeBusy, wt.Path, err)
		}
		if worktreeRegistered(ctx, main, wt.Path) {
			return nil, fmt.Errorf("%w: %s: %v", ErrWorktreeBusy, wt.Path, cause)
		}
	}
	if isDir(wt.Path) {
		return []string{fmt.Sprintf("worktree directory %s could not be deleted (a process may still be using it); "+
			"the branch and the git worktree entry are cleaned up — delete the directory later", wt.Path)}, nil
	}
	return nil, nil
}

// worktreeRegistered reports whether path is still a registered worktree of the
// repository at main. The comparison goes through util.RealPath because git reports the
// resolved path while the job row may carry a differently spelled one.
func worktreeRegistered(ctx context.Context, main, path string) bool {
	out, err := gitOut(ctx, main, "worktree", "list", "--porcelain")
	if err != nil {
		return false
	}
	want := util.RealPath(path)
	for _, line := range strings.Split(out, "\n") {
		entry, ok := strings.CutPrefix(strings.TrimRight(line, "\r"), "worktree ")
		if !ok {
			continue
		}
		if util.RealPath(strings.TrimSpace(entry)) == want {
			return true
		}
	}
	return false
}

// worktreeUsers names the jobs that still work in the managed worktree at path: a row
// whose process has not ended (status !IsFinished, which covers queued/running/waiting
// for a directory slot and a job paused for approval). A continuation job records its
// source's worktree, so this is also how an auto-resume continuation keeps its checkout
// from being deleted under it.
func (s *Service) worktreeUsers(path string) []string {
	return s.worktreeUsersExcept(path, "")
}

// worktreeUsersExcept is worktreeUsers without the job except (a delivery does not
// wait for the job that triggered it).
func (s *Service) worktreeUsersExcept(path, except string) []string {
	if s.meta == nil {
		return nil
	}
	recs, err := s.meta.ListWorktrees()
	if err != nil {
		slog.Warn("job.worktree_users", "event", "job.worktree_users", "component", "job", "path", path, "err", err)
		return nil
	}
	want := util.RealPath(path)
	var users []string
	for _, r := range recs {
		if IsFinished(r.Status) || r.JobID == except || util.RealPath(r.Path) != want {
			continue
		}
		users = append(users, r.JobID+" ("+r.Status+")")
	}
	return users
}

// removeWorktreeMerged removes a worktree whose branch has just been merged: the same
// unlink-then-remove dance as removeWorktree, but the branch goes away with `git branch
// -d`, which refuses a branch that is not fully merged into its upstream.
func removeWorktreeMerged(ctx context.Context, wt *worktreeRef) error {
	main, err := mainCheckout(ctx, wt.Path)
	if err != nil {
		return err
	}
	removeWorktreeLinks(wt.Path, wt.Links)
	sweepWorktreeLinks(wt.Path, wt.Links)
	if _, err := gitOut(ctx, main, "worktree", "remove", "--force", wt.Path); err != nil {
		return err
	}
	if wt.Branch != "" {
		if _, err := gitOut(ctx, main, "branch", "-d", wt.Branch); err != nil {
			return err
		}
	}
	return nil
}

// mainCheckout resolves the repository's MAIN worktree from a managed worktree
// path: `<common git dir>/..`. For a normal checkout `--git-common-dir` is the
// relative ".git", so the result is the checkout itself.
func mainCheckout(ctx context.Context, wtPath string) (string, error) {
	common, err := gitOut(ctx, wtPath, "rev-parse", "--git-common-dir")
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(common) {
		common = filepath.Join(wtPath, common)
	}
	return filepath.Dir(filepath.Clean(common)), nil
}

// worktreeMerged reports whether the worktree branch is already contained in the
// base branch, i.e. deleting it loses nothing. "Base branch" is the branch checked
// out in the repository's MAIN worktree: that is the lineage the worktree was
// forked from (base defaults to that checkout's HEAD), and it is the branch a
// reviewer merges the deliverable into. A branch with NOTHING ahead of its base is
// trivially merged. Any git failure reads as "not merged" — the safe side, since it
// only means the worktree is KEPT.
func worktreeMerged(ctx context.Context, wt *worktreeRef, commitsAhead int) bool {
	if commitsAhead == 0 {
		return true
	}
	if wt.Branch == "" {
		return false
	}
	main, err := mainCheckout(ctx, wt.Path)
	if err != nil {
		return false
	}
	if _, err := gitOut(ctx, main, "merge-base", "--is-ancestor", wt.Branch, "HEAD"); err == nil {
		return true
	}
	return worktreeSquashMerged(ctx, main, wt.Branch)
}

// worktreeSquashMerged recognises a branch whose changes already live in HEAD without
// its commits being ancestors (a --squash merge or a cherry-pick): merging it again
// would change nothing, i.e. `git merge-tree --write-tree HEAD <branch>` yields exactly
// HEAD's tree. Any failure (old git without --write-tree, a would-be conflict) reads as
// "not merged" — the safe side.
func worktreeSquashMerged(ctx context.Context, main, branch string) bool {
	merged, err := gitOut(ctx, main, "merge-tree", "--write-tree", "HEAD", branch)
	if err != nil {
		return false
	}
	head, err := gitOut(ctx, main, "rev-parse", "HEAD^{tree}")
	if err != nil {
		return false
	}
	return strings.TrimSpace(merged) == strings.TrimSpace(head)
}

// cleanupTempWorktree removes a `ref:` job's temporary checkout (design 一·3). finish()
// calls it for every terminal path, so a job that failed, was cancelled or timed out
// leaves no checkout behind either — and so does the shutdown path (a checkout must never
// outlive the job that owned it). The removal is the managed-worktree one — unlink the
// recorded dependency links, sweep any link the list missed, then `git worktree remove
// --force` — with no branch to delete (a temp checkout has none), retried a few times
// because a process may still hold the directory for a moment on Windows.
//
// Best-effort by design: it never changes the job's outcome. A removal that still fails is
// recorded as an event (and logged), and the next sweep — server/worker startup, or the
// periodic one in serve — finds the checkout by its project's worktree dir template under
// the repository it was created in and removes it (see SweepStaleTempCheckouts).
func (s *Service) cleanupTempWorktree(entry *jobEntry) {
	s.cleanupTempWorktreeWithin(entry, worktreeTimeout)
}

// cleanupTempWorktreeWithin is cleanupTempWorktree with a caller-chosen budget: the
// shutdown path uses a shorter one so a directory a process still holds cannot stall the
// process exit (the next startup's sweep finishes the job).
func (s *Service) cleanupTempWorktreeWithin(entry *jobEntry, budget time.Duration) {
	entry.mu.Lock()
	wt := entry.wt
	if wt == nil || !wt.Temp {
		entry.mu.Unlock()
		return
	}
	// The row must stop advertising a checkout that is about to be gone; the resolved
	// commit stays in worktree_base_sha for audit.
	entry.wt = nil
	entry.result.WorktreePath = ""
	jobID := entry.result.ID
	entry.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), budget)
	defer cancel()
	if err := removeTempCheckout(ctx, wt); err != nil {
		slog.Warn("job.worktree_removed_failed", "event", "job.worktree_removed_failed", "component", "job",
			"job_id", jobID, "path", wt.Path, "err", err)
		s.recordEvent(jobID, EventJobTempCheckoutLeft, map[string]any{
			"path": wt.Path, "ref": wt.BaseSHA, "error": err.Error(),
		})
		return
	}
	slog.Info("job.worktree_removed", "event", "job.worktree_removed", "component", "job",
		"job_id", jobID, "path", wt.Path, "ref", wt.BaseSHA, "reason", "temporary ref checkout")
}

// removeTempCheckout removes one temporary `ref:` checkout, retrying a locked directory
// (Windows releases file handles asynchronously after the job's process tree ended) and
// falling back to deleting what git left behind. Both the finish path and the stale sweep
// go through here so a checkout is only ever removed the safe way round: the dependency
// links first (the link itself, never its target), then the checkout, then the git
// registration.
func removeTempCheckout(ctx context.Context, wt *worktreeRef) error {
	// Links first and once: unlinking is idempotent and must never be part of a retry that
	// could race a still-live junction walk.
	removeWorktreeLinks(wt.Path, wt.Links)
	sweepWorktreeLinks(wt.Path, wt.Links)
	var lastErr error
	for attempt := 1; attempt <= tempCheckoutAttempts; attempt++ {
		if attempt > 1 {
			select {
			case <-ctx.Done():
				return fmt.Errorf("%w: %s (attempt %d/%d, last error: %v)", ErrWorktreeBusy, wt.Path, attempt, tempCheckoutAttempts, lastErr)
			case <-time.After(tempCheckoutRetryDelay * time.Duration(attempt-1)):
			}
		}
		warnings, err := removeWorktreeWithWarnings(ctx, wt, true, false)
		if err == nil && len(warnings) == 0 && !isDir(wt.Path) {
			return nil
		}
		if isDir(wt.Path) {
			// git could not finish the directory (a half-created checkout git never registered,
			// or a file a process still holds). The links are already unlinked above, so this
			// delete can never walk into the main checkout through one.
			sweepWorktreeLinks(wt.Path, wt.Links)
			if rerr := os.RemoveAll(wt.Path); rerr == nil && !isDir(wt.Path) {
				if wt.Top != "" {
					_ = pruneWorktreeRegistration(ctx, wt.Top, wt.Path)
				}
				return nil
			} else if rerr != nil {
				err = rerr
			} else {
				err = fmt.Errorf("%w: %s", ErrWorktreeBusy, wt.Path)
			}
		}
		if err == nil {
			err = fmt.Errorf("%w: %s", ErrWorktreeBusy, wt.Path)
		}
		lastErr = err
	}
	return lastErr
}

// isDir reports whether p exists and is a directory.
func isDir(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.IsDir()
}
