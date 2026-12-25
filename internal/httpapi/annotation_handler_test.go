package httpapi

import (
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inhere/gofer/internal/jobstore"
)

// annGit runs git in dir with a fixed identity and no user configuration.
func annGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com",
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func annCommit(t *testing.T, repo, rel, content string) string {
	t.Helper()
	p := filepath.Join(repo, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	annGit(t, repo, "add", ".")
	annGit(t, repo, "commit", "-q", "-m", "c")
	return annGit(t, repo, "rev-parse", "HEAD")
}

type annBody struct {
	ID          string `json:"id"`
	Project     string `json:"project"`
	Path        string `json:"path"`
	Kind        string `json:"kind"`
	State       string `json:"state"`
	WorkItemID  string `json:"work_item_id"`
	ReviewRound int    `json:"review_round"`
	DocCommit   string `json:"doc_commit"`
	Located     struct {
		Found bool `json:"found"`
		Line  int  `json:"line"`
	} `json:"located"`
}

const annDoc = "# Design gofer-1\n\n## Storage\nthe store keeps rows\n"

func annServer(t *testing.T) (*Server, string) {
	t.Helper()
	repo := t.TempDir()
	initGitRepo(t, repo)
	annCommit(t, repo, "docs/design/x.md", annDoc)
	return newBrowseServer(t, repo), repo
}

func TestAnnotationRoutesOverHTTP(t *testing.T) {
	t.Parallel()
	s, _ := annServer(t)
	st := s.jobs.Meta()
	item, err := st.CreateWorkItem(jobstore.WorkItemInput{Title: "t", ProjectKey: "self", By: "human:a"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.RecordReviewRound(item.ID, nil); err != nil {
		t.Fatal(err)
	}

	var a annBody
	stageCall(t, s, http.MethodPost, "/v1/projects/self/annotations", map[string]any{
		"path": "docs/design/x.md", "quote": "the store keeps rows", "kind": "comment", "body": "which rows?", "work_item_id": item.ID,
	}, http.StatusCreated, &a)
	if a.Project != "self" || a.Path != "docs/design/x.md" || a.State != "open" || a.ReviewRound != 1 || a.DocCommit == "" || !a.Located.Found || a.Located.Line != 4 {
		t.Fatalf("created = %+v", a)
	}

	// The refusals: an absent quote, a bad kind, a forbidden path, an unknown project, a change
	// without its replacement.
	stageCall(t, s, http.MethodPost, "/v1/projects/self/annotations", map[string]any{"path": "docs/design/x.md", "quote": "not there", "kind": "comment", "body": "x"}, http.StatusBadRequest, nil)
	stageCall(t, s, http.MethodPost, "/v1/projects/self/annotations", map[string]any{"path": "docs/design/x.md", "quote": "Storage", "kind": "nit", "body": "x"}, http.StatusBadRequest, nil)
	stageCall(t, s, http.MethodPost, "/v1/projects/self/annotations", map[string]any{"path": "docs/design/x.md", "quote": "Storage", "kind": "change"}, http.StatusBadRequest, nil)
	stageCall(t, s, http.MethodPost, "/v1/projects/self/annotations", map[string]any{"path": "../x.md", "quote": "x", "kind": "comment", "body": "x"}, http.StatusForbidden, nil)
	stageCall(t, s, http.MethodPost, "/v1/projects/nope/annotations", map[string]any{"path": "docs/design/x.md", "quote": "x", "kind": "comment", "body": "x"}, http.StatusNotFound, nil)
	stageCall(t, s, http.MethodPost, "/v1/projects/self/annotations", map[string]any{"path": "docs/design/x.md", "quote": "Storage", "kind": "comment", "body": "x", "work_item_id": "w-none"}, http.StatusNotFound, nil)

	var list struct {
		Annotations []annBody `json:"annotations"`
	}
	stageCall(t, s, http.MethodGet, "/v1/projects/self/annotations?path=docs/design/x.md&state=open", nil, http.StatusOK, &list)
	if len(list.Annotations) != 1 || list.Annotations[0].ID != a.ID {
		t.Fatalf("project list = %+v", list)
	}
	var byItem struct {
		Round       int       `json:"round"`
		Annotations []annBody `json:"annotations"`
	}
	stageCall(t, s, http.MethodGet, "/v1/work-items/"+item.ID+"/annotations", nil, http.StatusOK, &byItem)
	if byItem.Round != 1 || len(byItem.Annotations) != 1 {
		t.Fatalf("item list = %+v", byItem)
	}
	stageCall(t, s, http.MethodGet, "/v1/work-items/"+item.ID+"/annotations?round=x", nil, http.StatusBadRequest, nil)
	stageCall(t, s, http.MethodGet, "/v1/work-items/w-none/annotations", nil, http.StatusNotFound, nil)

	var done annBody
	stageCall(t, s, http.MethodPost, "/v1/projects/self/annotations/"+a.ID+"/state", map[string]any{"state": "resolved"}, http.StatusOK, &done)
	if done.State != "resolved" {
		t.Fatalf("resolved = %+v", done)
	}
	stageCall(t, s, http.MethodPost, "/v1/projects/self/annotations/"+a.ID+"/state", map[string]any{"state": "weird"}, http.StatusBadRequest, nil)
	stageCall(t, s, http.MethodDelete, "/v1/projects/self/annotations/"+a.ID, nil, http.StatusOK, nil)
	stageCall(t, s, http.MethodDelete, "/v1/projects/self/annotations/"+a.ID, nil, http.StatusNotFound, nil)
}

// The quote a person selects is the rendered text: inline code, bold and link labels arrive
// without their markdown markers, and the annotation must still be accepted.
func TestAnnotationAcceptsAQuoteFromTheRenderedDocument(t *testing.T) {
	t.Parallel()
	s, repo := annServer(t)
	doc := "# Design\n\n## Storage\nrun `gofer stage done` **once** and read [the guide](../guide.md) before moving on.\n"
	annCommit(t, repo, "docs/design/y.md", doc)
	for _, quote := range []string{
		"gofer stage done",
		"once",
		"read the guide before",
	} {
		var a annBody
		stageCall(t, s, http.MethodPost, "/v1/projects/self/annotations", map[string]any{
			"path": "docs/design/y.md", "quote": quote, "kind": "comment", "body": "why?", "prefix": "## Storage\nrun ",
		}, http.StatusCreated, &a)
		if !a.Located.Found || a.Located.Line != 4 {
			t.Fatalf("created %q = %+v", quote, a)
		}
	}
	// A quote in neither the source nor its rendered text is still refused.
	stageCall(t, s, http.MethodPost, "/v1/projects/self/annotations", map[string]any{
		"path": "docs/design/y.md", "quote": "nothing of the sort", "kind": "comment", "body": "x",
	}, http.StatusBadRequest, nil)
}

func TestReviewRoundsAndDocDiffOverHTTP(t *testing.T) {
	t.Parallel()
	s, repo := annServer(t)
	st := s.jobs.Meta()
	c1 := annGit(t, repo, "rev-parse", "HEAD")
	item, _ := st.CreateWorkItem(jobstore.WorkItemInput{Title: "t", ProjectKey: "self", By: "human:a"})
	if _, err := st.RecordReviewRound(item.ID, map[string]string{"docs/design/x.md": c1}); err != nil {
		t.Fatal(err)
	}
	c2 := annCommit(t, repo, "docs/design/x.md", strings.Replace(annDoc, "the store keeps rows", "the store keeps typed rows", 1))
	if _, err := st.RecordReviewRound(item.ID, map[string]string{"docs/design/x.md": c2}); err != nil {
		t.Fatal(err)
	}

	var rounds struct {
		Rounds []jobstore.ReviewRound `json:"rounds"`
	}
	stageCall(t, s, http.MethodGet, "/v1/work-items/"+item.ID+"/review-rounds", nil, http.StatusOK, &rounds)
	if len(rounds.Rounds) != 2 || rounds.Rounds[1].Docs["docs/design/x.md"] != c2 {
		t.Fatalf("rounds = %+v", rounds)
	}

	var d struct {
		Path, From, To, Diff string
	}
	stageCall(t, s, http.MethodGet, "/v1/work-items/"+item.ID+"/doc-diff?path=docs/design/x.md&from=1&to=2", nil, http.StatusOK, &d)
	if d.From != c1 || d.To != c2 || !strings.Contains(d.Diff, "+the store keeps typed rows") {
		t.Fatalf("round diff = %+v", d)
	}
	stageCall(t, s, http.MethodGet, "/v1/work-items/"+item.ID+"/doc-diff?path=docs/design/x.md&from=7", nil, http.StatusNotFound, nil)
	stageCall(t, s, http.MethodGet, "/v1/work-items/"+item.ID+"/doc-diff?path=docs/design/other.md&from=1", nil, http.StatusBadRequest, nil)

	stageCall(t, s, http.MethodGet, "/v1/projects/self/doc-diff?path=docs/design/x.md&from="+c1+"&to=HEAD", nil, http.StatusOK, &d)
	if !strings.Contains(d.Diff, "-the store keeps rows") {
		t.Fatalf("project diff = %+v", d)
	}
	stageCall(t, s, http.MethodGet, "/v1/projects/self/doc-diff?path=docs/design/x.md&from=--output%3D/tmp/x", nil, http.StatusBadRequest, nil)
	stageCall(t, s, http.MethodGet, "/v1/projects/self/doc-diff?path=../x.md&from="+c1, nil, http.StatusForbidden, nil)
}

// A review `back` over HTTP carries the round's open annotations into the journal and the
// stage view counts them.
func TestStageBackOverHTTPCarriesAnnotations(t *testing.T) {
	t.Parallel()
	s, _ := annServer(t)
	t.Cleanup(s.Drain) // the feedback goes out in its own goroutine (G051)
	st := s.jobs.Meta()
	item, _ := st.CreateWorkItem(jobstore.WorkItemInput{Title: "t", ProjectKey: "self", By: "human:a"})
	if _, err := st.StartWorkStage(jobstore.WorkStage{WorkItemID: item.ID, Template: "feature", Steps: []string{"design", "review", "plan"}, ReviewMax: 2}, "human:a"); err != nil {
		t.Fatal(err)
	}
	if ok, err := st.TransitionWorkStage(jobstore.StageTransition{WorkItemID: item.ID, FromStep: 0, ToStep: 1, ToStatus: jobstore.StageActive, Journal: "to review"}); err != nil || !ok {
		t.Fatalf("to review: %v %v", ok, err)
	}
	if _, err := st.RecordReviewRound(item.ID, nil); err != nil {
		t.Fatal(err)
	}
	stageCall(t, s, http.MethodPost, "/v1/projects/self/annotations", map[string]any{
		"path": "docs/design/x.md", "quote": "Storage", "kind": "question", "body": "why a table?", "work_item_id": item.ID,
	}, http.StatusCreated, nil)

	var v struct {
		Step        string `json:"step"`
		Annotations *struct {
			Round, Total, Open int
		} `json:"annotations"`
	}
	stageCall(t, s, http.MethodGet, "/v1/work-items/"+item.ID+"/stage", nil, http.StatusOK, &v)
	if v.Annotations == nil || v.Annotations.Round != 1 || v.Annotations.Total != 1 || v.Annotations.Open != 1 {
		t.Fatalf("stage view annotations = %+v", v.Annotations)
	}
	// No typed reason is needed when annotations speak.
	stageCall(t, s, http.MethodPost, "/v1/work-items/"+item.ID+"/stage/back", map[string]any{}, http.StatusOK, &v)
	if v.Step != "design" {
		t.Fatalf("back = %+v", v)
	}
	journal, err := st.ListWorkJournal(item.ID, 100, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range journal {
		if e.Kind == jobstore.WorkJournalStage && strings.Contains(e.Text, "why a table?") {
			found = true
		}
	}
	if !found {
		t.Fatal("the stage back journal lacks the annotation summary")
	}
}

func TestAnnotationRoutesRespectTheCallerCeilingAndJobCredentials(t *testing.T) {
	t.Parallel()
	s := newCeilingServer(t)
	grantAll(s)
	root := s.projects.Config().Storage.Root
	if err := os.MkdirAll(filepath.Join(root, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "docs", "a.md"), []byte("# a\nsome text\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	body := map[string]any{"path": "docs/a.md", "quote": "some text", "kind": "comment", "body": "x"}

	status, out := ceilReq(t, s, ceilTokLim, http.MethodPost, "/v1/projects/p2/annotations", body)
	if status != http.StatusNotFound {
		t.Fatalf("out-of-ceiling create = %d (%s), want 404", status, out)
	}
	status, out = ceilReq(t, s, ceilTokLim, http.MethodGet, "/v1/projects/p2/annotations", nil)
	if status != http.StatusNotFound {
		t.Fatalf("out-of-ceiling list = %d (%s), want 404", status, out)
	}
	status, out = ceilReq(t, s, ceilTokLim, http.MethodPost, "/v1/projects/p1/annotations", body)
	if status != http.StatusCreated {
		t.Fatalf("in-ceiling create = %d (%s), want 201", status, out)
	}

	// A job credential may read annotations but never write them.
	if err := s.jobs.Meta().UpsertJob(jobstore.JobRecord{ID: "j-ann", ProjectKey: "p1", Agent: "exec", Runner: "local", Status: "running"}); err != nil {
		t.Fatal(err)
	}
	tok := seedJobToken(t, s, "j-ann", "member", "")
	if status, out := ceilReq(t, s, tok, http.MethodPost, "/v1/projects/p1/annotations", body); status != http.StatusForbidden {
		t.Fatalf("job credential create = %d (%s), want 403", status, out)
	}
	if status, out := ceilReq(t, s, tok, http.MethodGet, "/v1/projects/p1/annotations", nil); status != http.StatusOK {
		t.Fatalf("job credential list = %d (%s), want 200", status, out)
	}
}
