package commands

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/inhere/gofer/internal/client"
)

// completeDocPath turns a document path given inside a nested git repository of the project
// into the project-root-relative path the work item's doc link wants. cwd is where the command
// runs and root the project root it is under. The path is left alone when it is absolute, when
// it already exists below the project root, when cwd is not inside a nested repository, or
// when it does not exist inside that repository either.
func completeDocPath(root, cwd, doc string) string {
	d := strings.TrimSpace(doc)
	if d == "" || root == "" || cwd == "" || filepath.IsAbs(d) || strings.HasPrefix(d, "/") || strings.HasPrefix(d, `\`) {
		return doc
	}
	repo := nestedRepoDir(root, cwd)
	if repo == "" {
		return doc
	}
	if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(strings.ReplaceAll(d, `\`, "/")))); err == nil {
		return doc
	}
	if _, err := os.Stat(filepath.Join(repo, filepath.FromSlash(strings.ReplaceAll(d, `\`, "/")))); err != nil {
		return doc
	}
	rel, err := filepath.Rel(root, repo)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		return doc
	}
	return filepath.ToSlash(rel) + "/" + strings.TrimPrefix(strings.ReplaceAll(d, `\`, "/"), "./")
}

// nestedRepoDir is the directory of the innermost git repository containing cwd that is
// strictly below root ("" when cwd is not inside one).
func nestedRepoDir(root, cwd string) string {
	root, cwd = filepath.Clean(root), filepath.Clean(cwd)
	for dir := cwd; dir != root; dir = filepath.Dir(dir) {
		if rel, err := filepath.Rel(root, dir); err != nil || strings.HasPrefix(rel, "..") {
			return ""
		}
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			return dir
		}
		if filepath.Dir(dir) == dir {
			return ""
		}
	}
	return ""
}

// workDocRef is the doc ref `work link --doc` sends: the path completed against the project
// root of the current directory, or as given when the root cannot be found.
func workDocRef(cli *client.Client, doc string) string {
	if strings.TrimSpace(doc) == "" {
		return doc
	}
	cwd, err := os.Getwd()
	if err != nil {
		return doc
	}
	projects, err := cli.ListProjects()
	if err != nil {
		return doc
	}
	_, root, ok := client.MatchProjectPath(projects, cwd)
	if !ok {
		return doc
	}
	return completeDocPath(root, cwd, doc)
}
