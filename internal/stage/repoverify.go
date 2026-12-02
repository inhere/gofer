package stage

import (
	"path/filepath"
	"strings"

	"github.com/goccy/go-yaml"

	"github.com/inhere/gofer/internal/jobstore"
)

// A code repository declares its own check command in `.gofer/stage.yaml`:
//
//	verify_cmd: go test ./...   # a bash script, the same meaning as the verify template's `run:`
//
// The agent under check can edit that file, so it is never read from the work tree nor from
// the commit being verified: it is read from the commit the flow started on (the flow's
// start_sha), which the agent cannot move. The server configuration still wins.

const (
	// repoStageFile is the repository-relative path of the declaration file.
	repoStageFile = ".gofer/stage.yaml"
	// verifyCmdFromConfig is the source label of a command set in the server configuration.
	verifyCmdFromConfig = "config"
	repoStageFileCap    = 64 * 1024
)

// repoStageDecl is the content of the declaration file; fields it does not know are ignored.
type repoStageDecl struct {
	VerifyCmd string `yaml:"verify_cmd"`
}

// parseRepoStage returns the verify_cmd of a declaration file's content ("" when the file is
// not valid YAML or declares none).
func parseRepoStage(body string) string {
	var d repoStageDecl
	if err := yaml.Unmarshal([]byte(body), &d); err != nil {
		return ""
	}
	return strings.TrimSpace(d.VerifyCmd)
}

// repoVerifyCmdAt reads the declaration file of the repository at dir (rel is its
// sub-directory under the project root, "" for the root) as it is on commit rev ("HEAD" or a
// commit id). It returns the command and its source label, or "" when there is none.
func (s *Service) repoVerifyCmdAt(dir, rel, rev string) (cmd, source string) {
	if dir == "" {
		return "", ""
	}
	if rev != "HEAD" {
		// A file at a pinned commit does not change: a flow at its verify step asks again on
		// every view, each ask being up to two git runs.
		key, now := repoCmdKey{dir: dir, rel: rel, rev: rev}, s.now()
		if v, ok := s.repoCmds.get(key, now, factTTL); ok {
			return v.cmd, v.source
		}
		defer func() { s.repoCmds.put(key, repoCmdVal{cmd: cmd, source: source}, now) }()
	}
	body, err := s.git(dir, repoStageFileCap, "show", rev+":"+repoStageFile)
	if err != nil {
		return "", ""
	}
	cmd = parseRepoStage(body)
	if cmd == "" {
		return "", ""
	}
	sha := rev
	if rev == "HEAD" {
		sha = ""
		if out, err := s.git(dir, 1024, "rev-parse", "HEAD"); err == nil {
			sha = strings.TrimSpace(out)
		}
	}
	if len(sha) > 8 {
		sha = sha[:8]
	}
	source = repoStageFile + "@" + sha
	if rel != "" {
		source = rel + "/" + source
	}
	return cmd, source
}

// repoVerifyCmd is the repository-declared command for a code repository (dir, rel) on rev;
// when that repository has none and it is a nested one, the project root repository's file
// on its HEAD (root is another repository, which the agent's work in the code repository
// does not move).
func (s *Service) repoVerifyCmd(root, dir, rel, rev string) (cmd, source string) {
	if cmd, source = s.repoVerifyCmdAt(dir, rel, rev); cmd != "" {
		return cmd, source
	}
	if rel != "" {
		return s.repoVerifyCmdAt(root, "", "HEAD")
	}
	return "", ""
}

// flowVerifyCmd is the single entry that decides the check command of a project, for the
// verify gate and the verify template's default alike: the server configuration first, then
// the repository's own declaration. ws is the project's flow (nil = none: the code
// repository's HEAD is read); a flow without a start commit (started by an older binary)
// reads nothing. root is the project's execution root, dir / rel the code repository.
func (s *Service) flowVerifyCmd(projectKey string, ws *jobstore.WorkStage, root, dir, rel string) (cmd, source string) {
	if c := s.config(); c != nil {
		if v := c.StageVerifyCmdFor(projectKey); v != "" {
			return v, verifyCmdFromConfig
		}
	}
	if root == "" || dir == "" {
		return "", ""
	}
	rev := "HEAD"
	if ws != nil {
		if !shaRe.MatchString(ws.StartSHA) {
			return "", ""
		}
		rev = ws.StartSHA
	}
	return s.repoVerifyCmd(root, dir, rel, rev)
}

// VerifyCmdFor is the check command the built-in verify template runs by default for the
// project, with where it came from ("config" or "<repo>/.gofer/stage.yaml@<commit>"); "" when
// none is declared. repo is the sub-directory the run checks out ("" = the project root); a
// project with a flow in progress follows that flow's rules instead.
func (s *Service) VerifyCmdFor(projectKey, repo string) (cmd, source string) {
	root := s.rootOf(projectKey)
	if ws, item, ok := s.currentFlow(projectKey); ok {
		if in, err := s.evalInputOf(ws, item); err == nil {
			return in.verifyCmd, in.verifyCmdSource
		}
		return "", ""
	}
	rel, ok := cleanRepoDir(repo)
	if !ok {
		rel = ""
	}
	dir := root
	if rel != "" && root != "" {
		dir = filepath.Join(root, filepath.FromSlash(rel))
	}
	return s.flowVerifyCmd(projectKey, nil, root, dir, rel)
}

// noVerifyCmdMessage is the needs_human text of a verify gate that knows no check command.
func noVerifyCmdMessage(ws jobstore.WorkStage) string {
	msg := "this project has no check command (declare verify_cmd in the code repository's " + repoStageFile + " and commit it before the flow starts, or set projects.<key>.stage.verify_cmd on the server), so this step needs a person to confirm: gofer stage approve"
	if ws.StartSHA == "" {
		msg += "; the flow recorded no start commit (started by an older version, or git was not readable then), so the repository's file was not read: restart the flow to use it"
	}
	return msg
}
