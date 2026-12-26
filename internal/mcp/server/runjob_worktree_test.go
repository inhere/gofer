package mcpserver

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/inhere/gofer/internal/job"
	"github.com/inhere/gofer/internal/testutil/testcmd"
)

// TestRunJobWorktreeParams: gofer_run_job carries the --worktree family (WT-01) under the
// HTTP body's field names, the schema advertises them, and the values reach the submitted
// job — an MCP caller gets the same managed worktree as the CLI / HTTP, and a job without
// them is unchanged.
func TestRunJobWorktreeParams(t *testing.T) {
	jobs, projects, agents := testCore(t)
	proj, err := projects.Get("self")
	if err != nil {
		t.Fatalf("project self: %v", err)
	}
	base := gitRepoAt(t, proj.HostPath)
	session := connectTo(t, NewLocal(jobs, projects, agents))

	schema := runJobSchema(t, session)
	for _, key := range []string{"worktree", "worktree_base", "worktree_name", "worktree_branch_name"} {
		if _, ok := schema.Properties[key]; !ok {
			t.Fatalf("gofer_run_job schema is missing %q; properties=%v", key, schema.Properties)
		}
	}

	run := func(t *testing.T, args map[string]any) job.JobRequest {
		t.Helper()
		args["project_key"] = "self"
		args["agent"] = "exec"
		args["runner"] = "local"
		args["cmd"] = testcmd.Cmd(t, "exit", "0")
		args["cwd"] = "."
		args["timeout_sec"] = 60
		res, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "gofer_run_job", Arguments: args})
		if err != nil {
			t.Fatalf("CallTool run_job: %v", err)
		}
		var created jobView
		structured(t, res, &created)
		final, ok := jobs.Wait(created.ID)
		if !ok {
			t.Fatalf("Wait: job %s not found", created.ID)
		}
		if final.Status != job.StatusDone {
			t.Fatalf("status = %s (err=%s), want done", final.Status, final.Error)
		}
		var req job.JobRequest
		if err := json.Unmarshal([]byte(final.RequestJSON), &req); err != nil {
			t.Fatalf("request_json not valid JSON: %v", err)
		}
		return req
	}

	wt := run(t, map[string]any{
		"worktree":             true,
		"worktree_base":        base,
		"worktree_name":        "mcp-worktree",
		"worktree_branch_name": "gofer/mcp-worktree",
	})
	if !wt.Worktree {
		t.Fatalf("worktree did not round-trip through MCP: %+v", wt)
	}
	if wt.WorktreeBase != base || wt.WorktreeName != "mcp-worktree" || wt.WorktreeBranch != "gofer/mcp-worktree" {
		t.Fatalf("worktree fields did not round-trip through MCP: base=%q name=%q branch=%q",
			wt.WorktreeBase, wt.WorktreeName, wt.WorktreeBranch)
	}

	// Without the fields the request is what it always was: no worktree, nothing implied.
	plain := run(t, map[string]any{})
	if plain.Worktree || plain.WorktreeBase != "" || plain.WorktreeName != "" || plain.WorktreeBranch != "" {
		t.Fatalf("a job without worktree fields carries them: %+v", plain)
	}
}

// gitRepoAt turns dir into a git checkout with one commit and returns that commit's sha,
// so a --worktree job has a checkout (and a base ref) to be created from.
func gitRepoAt(t *testing.T, dir string) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Fatalf("worktree tests require git on PATH: %v", err)
	}
	gitIn(t, dir, "init", "-q", "-b", "main")
	gitIn(t, dir, "config", "user.email", "gofer-test@example.com")
	gitIn(t, dir, "config", "user.name", "gofer-test")
	gitIn(t, dir, "config", "commit.gpgsign", "false")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("worktree fixture\n"), 0o644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	gitIn(t, dir, "add", "--", "README.md")
	gitIn(t, dir, "commit", "-q", "-m", "init")
	return gitIn(t, dir, "rev-parse", "HEAD")
}

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v (in %s): %v\n%s", args, dir, err, out)
	}
	return strings.TrimSpace(string(out))
}
