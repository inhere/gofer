package docreview

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/project"
)

func TestMain(m *testing.M) {
	for _, k := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY", "GIT_COMMON_DIR"} {
		_ = os.Unsetenv(k)
	}
	os.Exit(m.Run())
}

const docText = "# Design\n\n## 1. Intro\nthe store keeps rows\n\n## 2.1 Storage\nthe store keeps rows\nand more\n"

func TestLocateUsesContextToPickTheRightOccurrence(t *testing.T) {
	a := jobstore.DocAnnotation{Quote: "the store keeps rows", Prefix: "## 2.1 Storage\n", Suffix: "\nand more"}
	l := Locate(docText, a)
	if !l.Found || l.Line != 7 {
		t.Fatalf("with context: %+v, want line 7", l)
	}
	// Without context the first occurrence wins.
	if l := Locate(docText, jobstore.DocAnnotation{Quote: "the store keeps rows"}); !l.Found || l.Line != 4 {
		t.Fatalf("without context: %+v, want line 4", l)
	}
}

func TestLocateReportsAStaleAnnotationAndToleratesCRLF(t *testing.T) {
	if l := Locate(docText, jobstore.DocAnnotation{Quote: "text that was rewritten"}); l.Found {
		t.Fatalf("a quote that is gone must not be found: %+v", l)
	}
	crlf := strings.ReplaceAll(docText, "\n", "\r\n")
	if l := Locate(crlf, jobstore.DocAnnotation{Quote: "the store keeps rows\nand more"}); !l.Found || l.Line != 7 {
		t.Fatalf("crlf: %+v", l)
	}
}

func TestLocateMatchesTheRenderedTextOfInlineMarkup(t *testing.T) {
	content := "# D\n\nUse the `gofer stage done` command, **always** after a review, see [the guide](../x.md) for _details_.\n"
	cases := []struct {
		name  string
		quote string
		line  int
	}{
		// The reader selects the rendered text: inline code and emphasis arrive without markers.
		{"inline code", "gofer stage done", 3},
		{"bold", "always", 3},
		{"italic", "details.", 3},
		// A link's rendered text is its label only, and the quote may span a paragraph break.
		{"link text", "a review, see the guide for", 3},
		{"across markup", "command, always after", 3},
		// Whitespace is collapsed on both sides.
		{"collapsed spaces", "review, see\n\nthe guide", 3},
		{"verbatim still wins", "**always**", 3},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			l := Locate(content, jobstore.DocAnnotation{Quote: tc.quote})
			if !l.Found || l.Line != tc.line {
				t.Fatalf("locate %q = %+v, want line %d", tc.quote, l, tc.line)
			}
		})
	}
	// Text that is in neither the source nor the rendered body stays not found.
	if l := Locate(content, jobstore.DocAnnotation{Quote: "never written here"}); l.Found {
		t.Fatalf("absent quote located: %+v", l)
	}
}

func TestLocateUsesTheContextOfARenderedQuote(t *testing.T) {
	// The same words appear twice; the context picked in the rendered text still tells the
	// occurrences apart once the markup is removed.
	content := "# D\n\n## One\nthe `store` keeps rows\n\n## Two\nthe **store** keeps rows\n"
	a := jobstore.DocAnnotation{Quote: "the store keeps rows", Prefix: "## Two\n"}
	if l := Locate(content, a); !l.Found || l.Line != 7 {
		t.Fatalf("with rendered context: %+v, want line 7", l)
	}
	if title := Section(content, a); title != "Two" {
		t.Fatalf("section = %q", title)
	}
}

func TestSectionIsTheNearestHeadingAndIgnoresFences(t *testing.T) {
	a := jobstore.DocAnnotation{Quote: "and more"}
	if got := Section(docText, a); got != "2.1 Storage" {
		t.Fatalf("section = %q", got)
	}
	fenced := "## Real\n```\n# not a heading\n```\ntarget\n"
	if got := Section(fenced, jobstore.DocAnnotation{Quote: "target"}); got != "Real" {
		t.Fatalf("fenced section = %q", got)
	}
	if got := Section(docText, jobstore.DocAnnotation{Quote: "gone"}); got != "" {
		t.Fatalf("missing quote section = %q", got)
	}
}

func TestSummaryRendersEachKindWithPositionAndQuote(t *testing.T) {
	anns := []jobstore.DocAnnotation{
		{Project: "p", Path: "docs/x.md", Kind: jobstore.AnnKindChange, Quote: "and more", Replacement: "a table"},
		{Project: "p", Path: "docs/x.md", Kind: jobstore.AnnKindQuestion, Quote: "the store", Body: "which store?"},
		{Project: "p", Path: "docs/x.md", Kind: jobstore.AnnKindComment, Quote: "Intro", Body: "too short"},
	}
	got := Summary(i18n.ZhCN, 2, anns, func(string, string) string { return docText })
	for _, want := range []string{
		"## 评审意见（第 2 轮，3 条）",
		"1. [change] docs/x.md §「2.1 Storage」",
		"原文： > and more", "建议改成： a table",
		"2. [question] docs/x.md §「1. Intro」", "问题： which store?",
		"3. [comment] docs/x.md", "意见： too short",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("summary lacks %q:\n%s", want, got)
		}
	}
	if Summary(i18n.ZhCN, 1, nil, nil) != "" {
		t.Error("no annotations must give an empty summary")
	}
}

// world is a store, a git repository registered as project "p" and the service over them.
type world struct {
	t    *testing.T
	repo string
	st   *jobstore.Store
	svc  *Service
}

func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{t: t, repo: t.TempDir()}
	st, err := jobstore.Open(filepath.Join(t.TempDir(), "gofer.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	w.st = st
	cfg := &config.Config{Projects: map[string]config.ProjectConfig{"p": {HostPath: w.repo}}}
	w.svc = New(Deps{Store: st, Config: func() *config.Config { return cfg },
		Project: func(key string) (config.ProjectConfig, error) {
			if p, ok := cfg.Projects[key]; ok {
				return p, nil
			}
			return config.ProjectConfig{}, errors.New("unknown project")
		}})
	w.git("init", "-q", "-b", "main")
	return w
}

func (w *world) git(args ...string) string {
	w.t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = w.repo
	out, err := cmd.CombinedOutput()
	if err != nil {
		w.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (w *world) commit(rel, content string) string {
	w.t.Helper()
	p := filepath.Join(w.repo, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		w.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		w.t.Fatal(err)
	}
	w.git("add", "-A")
	w.git("commit", "-q", "-m", "c")
	return w.git("rev-parse", "HEAD")
}

func TestServiceCreateListAndStateOfAnnotations(t *testing.T) {
	w := newWorld(t)
	head := w.commit("docs/design/x.md", docText)
	item, err := w.st.CreateWorkItem(jobstore.WorkItemInput{Title: "t", ProjectKey: "p", By: "human:a"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.st.RecordReviewRound(item.ID, nil); err != nil {
		t.Fatal(err)
	}
	a, err := w.svc.Create(CreateInput{
		Project: "p", Base: "docs", Path: "design/x.md", Quote: "and more", Prefix: "keeps rows\n",
		Kind: jobstore.AnnKindComment, Body: "expand", Author: "human:a", WorkItemID: item.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if a.Path != "docs/design/x.md" || a.DocCommit != head || a.ReviewRound != 1 || a.Located == nil || !a.Located.Found || a.Located.Line != 8 {
		t.Fatalf("created = %+v located %+v", a.DocAnnotation, a.Located)
	}

	// A quote the document does not contain is refused, and so is another project's item.
	_, err = w.svc.Create(CreateInput{Project: "p", Path: "docs/design/x.md", Quote: "never written", Kind: jobstore.AnnKindComment, Body: "x"})
	if !errors.Is(err, jobstore.ErrAnnotationInvalid) {
		t.Fatalf("absent quote err = %v", err)
	}
	foreign, _ := w.st.CreateWorkItem(jobstore.WorkItemInput{Title: "t", ProjectKey: "other", By: "human:a"})
	_, err = w.svc.Create(CreateInput{Project: "p", Path: "docs/design/x.md", Quote: "and more", Kind: jobstore.AnnKindComment, Body: "x", WorkItemID: foreign.ID})
	if !errors.Is(err, jobstore.ErrAnnotationInvalid) {
		t.Fatalf("foreign item err = %v", err)
	}
	if _, err := w.svc.Create(CreateInput{Project: "p", Path: "../secret.md", Quote: "x", Kind: jobstore.AnnKindComment, Body: "x"}); !errors.Is(err, project.ErrForbiddenDoc) {
		t.Fatalf("traversal err = %v", err)
	}

	list, err := w.svc.ListDoc("p", "", "docs/design/x.md", "", "", -1)
	if err != nil || len(list) != 1 {
		t.Fatalf("list = %v %v", list, err)
	}
	round, byItem, err := w.svc.ListItem(item.ID, -1, jobstore.AnnOpen)
	if err != nil || round != 1 || len(byItem) != 1 {
		t.Fatalf("by item = %d %v %v", round, byItem, err)
	}

	// Another project's key cannot reach the annotation.
	if _, err := w.svc.SetState("other", a.ID, jobstore.AnnResolved, "human:a"); !errors.Is(err, jobstore.ErrAnnotationNotFound) {
		t.Fatalf("cross-project state err = %v", err)
	}
	done, err := w.svc.SetState("p", a.ID, jobstore.AnnResolved, "human:a")
	if err != nil || done.State != jobstore.AnnResolved {
		t.Fatalf("resolve = %+v %v", done, err)
	}

	// The document changes: the quote is gone, the annotation stays, marked as not found.
	w.commit("docs/design/x.md", "# Design\nrewritten\n")
	list, err = w.svc.ListDoc("p", "", "docs/design/x.md", "", "", -1)
	if err != nil || len(list) != 1 || list[0].Located == nil || list[0].Located.Found || list[0].Quote != "and more" {
		t.Fatalf("stale list = %+v %v", list, err)
	}
	if err := w.svc.Delete("other", a.ID); !errors.Is(err, jobstore.ErrAnnotationNotFound) {
		t.Fatalf("cross-project delete err = %v", err)
	}
	if err := w.svc.Delete("p", a.ID); err != nil {
		t.Fatal(err)
	}
}

func TestItemDiffBetweenReviewRounds(t *testing.T) {
	w := newWorld(t)
	c1 := w.commit("docs/design/x.md", "# D\nfirst line\n")
	item, _ := w.st.CreateWorkItem(jobstore.WorkItemInput{Title: "t", ProjectKey: "p", By: "human:a"})
	if _, err := w.st.RecordReviewRound(item.ID, map[string]string{"docs/design/x.md": c1}); err != nil {
		t.Fatal(err)
	}
	c2 := w.commit("docs/design/x.md", "# D\nsecond line\n")
	if _, err := w.st.RecordReviewRound(item.ID, map[string]string{"docs/design/x.md": c2}); err != nil {
		t.Fatal(err)
	}
	res, err := w.svc.ItemDiff(item.ID, "docs/design/x.md", 1, 2)
	if err != nil {
		t.Fatal(err)
	}
	if res.From != c1 || res.To != c2 || !strings.Contains(res.Diff, "-first line") || !strings.Contains(res.Diff, "+second line") {
		t.Fatalf("diff = %+v", res)
	}
	// to omitted = the document's HEAD now.
	w.commit("docs/design/x.md", "# D\nthird line\n")
	res, err = w.svc.ItemDiff(item.ID, "docs/design/x.md", 2, 0)
	if err != nil || !strings.Contains(res.Diff, "+third line") {
		t.Fatalf("diff to HEAD = %+v %v", res, err)
	}
	if _, err := w.svc.ItemDiff(item.ID, "docs/design/x.md", 9, 0); !errors.Is(err, ErrNoRound) {
		t.Fatalf("missing round err = %v", err)
	}
	if _, err := w.svc.ItemDiff(item.ID, "docs/other.md", 1, 0); !errors.Is(err, ErrNoDocInRound) {
		t.Fatalf("unrecorded doc err = %v", err)
	}
	if _, err := w.svc.Diff("p", "", "docs/design/x.md", "--output=/tmp/x", ""); !errors.Is(err, project.ErrBadRevision) {
		t.Fatalf("option-shaped revision err = %v", err)
	}
}
