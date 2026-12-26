package workflowstep

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/job/workflow/review"
	"github.com/inhere/gofer/internal/store"
)

// Names of the two review steps (design 2026-12-09-review-coverage-findings §范围).
const (
	NameReviewScope = "review-scope"
	NameReviewCheck = "review-check"
)

// The environment the `review-check` step receives: the result directories of the steps
// whose reports it reads. They come through `env:` because the engine does not resolve
// ${steps…} references inside a `with:` block.
const (
	EnvReviewScopeDir   = "GOFER_REVIEW_SCOPE_DIR"
	EnvReviewADir       = "GOFER_REVIEW_A_DIR"
	EnvReviewBDir       = "GOFER_REVIEW_B_DIR"
	EnvReviewSummaryDir = "GOFER_REVIEW_SUMMARY_DIR"
)

// ReviewScopeArgs is `gofer/review-scope`'s `with:` block.
type ReviewScopeArgs struct {
	// Range is what to review: A..B, a branch name or one commit.
	Range string `json:"range"`
	// Repo is the repository below the project directory (a nested repository); empty
	// means the project directory itself.
	Repo string `json:"repo,omitempty"`
	// Task is the optional review focus, carried into the manifest.
	Task string `json:"task,omitempty"`
}

func decodeReviewScope(with map[string]any) (any, error) {
	var a ReviewScopeArgs
	if err := decodeStrict(with, &a); err != nil {
		return nil, err
	}
	return a, nil
}

// validateReviewScope refuses a range that would be read as a git option and a repo that
// could leave the project directory: the two places where a `with:` value steers a path
// or a git argument.
func validateReviewScope(raw any) error {
	a := raw.(ReviewScopeArgs)
	r := strings.TrimSpace(a.Range)
	if r == "" {
		return fmt.Errorf("range is required (the range to review: A..B, a branch or one commit)")
	}
	if strings.HasPrefix(r, "-") {
		return fmt.Errorf("range %q may not start with '-'", r)
	}
	repo := strings.TrimSpace(a.Repo)
	if repo == "" {
		return nil
	}
	if filepath.IsAbs(repo) || strings.HasPrefix(repo, "/") || strings.HasPrefix(repo, `\`) || hasVolumeName(repo) {
		return fmt.Errorf("repo must be a relative path below the project directory: %q", repo)
	}
	clean := filepath.Clean(filepath.FromSlash(repo))
	if clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return fmt.Errorf("repo may not point outside the project directory: %q", repo)
	}
	return nil
}

// hasVolumeName reports a Windows drive ("C:…"), which filepath.IsAbs also accepts on
// Windows but not when the test runs elsewhere.
func hasVolumeName(p string) bool {
	return len(p) >= 2 && p[1] == ':' && p[0] != '/'
}

func runReviewScope(ctx context.Context, raw any, dir string) (any, error) {
	a := raw.(ReviewScopeArgs)
	lang := i18n.FromContext(ctx)
	repoDir := dir
	if repo := strings.TrimSpace(a.Repo); repo != "" {
		repoDir = filepath.Join(dir, filepath.FromSlash(repo))
	}
	r, err := review.ResolveRange(ctx, repoDir, a.Range)
	if err != nil {
		return nil, stepMessage(lang, "review.step.resolve_range", "range", strings.TrimSpace(a.Range), "err", err)
	}
	manifest, err := review.BuildManifest(ctx, repoDir, r, filepath.Join(repoDir, ".gofer", "review-rules.yaml"), a.Task)
	if err != nil {
		return nil, stepMessage(lang, "review.step.build_manifest", "err", err)
	}
	return manifest, nil
}

// ReviewCheckArgs is `gofer/review-check`'s `with:` block, which is empty on purpose: the
// directories arrive through the environment (see EnvReview*).
type ReviewCheckArgs struct{}

func decodeReviewCheck(with map[string]any) (any, error) {
	var a ReviewCheckArgs
	if err := decodeStrict(with, &a); err != nil {
		return nil, err
	}
	return a, nil
}

func validateReviewCheck(any) error { return nil }

func runReviewCheck(ctx context.Context, _ any, _ string) (any, error) {
	lang := i18n.FromContext(ctx)
	own := strings.TrimSpace(os.Getenv("GOFER_RESULT_DIR"))
	if own == "" {
		return nil, stepMessage(lang, "review.step.result_dir_required")
	}
	// A result directory is <jobs root>/<date>/<job-id>: the root is two levels up, not one,
	// because a workflow that runs across midnight has its jobs under different date
	// directories. Every directory is checked against that root, so a `with:` / env value
	// can not make the step read a report from somewhere else on the machine.
	root := filepath.Dir(filepath.Dir(filepath.Clean(own)))
	dirOf := func(env string) (string, error) {
		value := strings.TrimSpace(os.Getenv(env))
		if value == "" {
			return "", stepMessage(lang, "review.step.env_required", "env", env)
		}
		value = filepath.Clean(value)
		if !sameDir(filepath.Dir(filepath.Dir(value)), root) {
			return "", stepMessage(lang, "review.step.env_outside_root", "env", env, "dir", value, "own", own)
		}
		return value, nil
	}
	scopeDir, err := dirOf(EnvReviewScopeDir)
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(filepath.Join(scopeDir, "result.json"))
	if err != nil {
		return nil, stepMessage(lang, "review.step.read_scope", "err", err)
	}
	var manifest review.Manifest
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return nil, stepMessage(lang, "review.step.read_scope", "err", err)
	}
	reportOf := func(env, who string) (string, error) {
		dir, err := dirOf(env)
		if err != nil {
			return "", err
		}
		body, err := os.ReadFile(filepath.Join(dir, store.StdoutFile))
		if err != nil {
			return "", stepMessage(lang, "review.step.read_report", "who", who, "err", err)
		}
		return string(body), nil
	}
	reports := review.Reports{}
	if reports.A, err = reportOf(EnvReviewADir, "reviewer a"); err != nil {
		return nil, err
	}
	if reports.B, err = reportOf(EnvReviewBDir, "reviewer b"); err != nil {
		return nil, err
	}
	if reports.Summary, err = reportOf(EnvReviewSummaryDir, "the verifier"); err != nil {
		return nil, err
	}
	result, err := review.Check(ctx, manifest, reports)
	if err != nil {
		return nil, stepMessage(lang, "review.step.check", "err", err)
	}
	return result, nil
}

// sameDir compares two directories, case-insensitively on Windows (the paths come from
// the same server, so only the case can differ).
func sameDir(a, b string) bool {
	a, b = filepath.Clean(a), filepath.Clean(b)
	if a == b {
		return true
	}
	return runtime.GOOS == "windows" && strings.EqualFold(a, b)
}

// stepMessage is one built-in step's error in the language of the job that runs it.
func stepMessage(lang i18n.Lang, key string, args ...any) error {
	return errors.New(i18n.T(lang, key, args...))
}
