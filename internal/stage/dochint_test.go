package stage

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/msgprefix"
	"github.com/inhere/gofer/internal/stagenote"
)

// docFor writes and commits a document under the fixture repository.
func (f *fix) docFor(rel, header string) {
	f.t.Helper()
	f.commit(rel, header+"\n\nthe body\n")
}

// uncommittedDoc leaves a document in the working tree only.
func (f *fix) uncommittedDoc(rel, header string) {
	f.t.Helper()
	p := filepath.Join(f.repo, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(header+"\n"), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fix) session(sid string) {
	f.t.Helper()
	if _, err := f.store.UpsertAgentSession(jobstore.AgentSession{SessionID: sid, Agent: "claude", ProjectKey: "p", Cwd: f.repo}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fix) nowFunc() func() time.Time {
	return func() time.Time { return time.Unix(f.clock.Load(), 0) }
}

// A session in a repository whose newest commit adds a design doc that names an issue with no
// flow in progress is told once — on the first brief, not on the next one — to start the flow.
func TestDocHintTellsOncePerSessionAndIssue(t *testing.T) {
	f := newFix(t)
	f.session("s-1")
	f.docFor("docs/design/2026-01-01-x-design.md", "# x design")
	f.docFor("docs/design/2026-01-01-x-design.md", "# x design\n> issue: gofer-778")

	b := f.svc.BriefForSession("s-1", "p", f.repo)
	if b == nil || b.InFlow() || b.DocHint == nil || b.DocHint.Issue != "gofer-778" ||
		b.DocHint.Doc != "docs/design/2026-01-01-x-design.md" {
		t.Fatalf("brief = %+v", b)
	}
	if again := f.svc.BriefForSession("s-1", "p", f.repo); again == nil || again.DocHint != nil {
		t.Fatalf("the hint must be given once: %+v", again)
	}
	// Another session of the same repository has not been told yet.
	f.session("s-2")
	if b := f.svc.BriefForSession("s-2", "p", f.repo); b == nil || b.DocHint == nil {
		t.Fatalf("another session must be told too: %+v", b)
	}
}

// The record survives a restart: a fresh service over the same store does not repeat the hint.
func TestDocHintRecordSurvivesRestart(t *testing.T) {
	f := newFix(t)
	f.session("s-1")
	f.docFor("docs/design/x.md", "# x\n> issue: gofer-881")
	if b := f.svc.BriefForSession("s-1", "p", f.repo); b == nil || b.DocHint == nil {
		t.Fatalf("first brief = %+v", b)
	}
	raw, err := f.store.GetWorkKV(docHintKey("s-1"))
	if err != nil {
		t.Fatal(err)
	}
	fresh := New(Deps{Store: f.store, Config: func() *config.Config { return f.cfg }, Now: f.nowFunc()})
	t.Cleanup(func() { fresh.Drain() })
	if b := fresh.BriefForSession("s-1", "p", f.repo); b == nil || b.DocHint != nil {
		t.Fatalf("after a restart the hint repeats: %+v (record %q)", b, raw)
	}
}

// A document whose issue already has a flow in progress is not a hint; a project with the flow
// off hints nothing, and neither does an uncommitted draft.
func TestDocHintAbsentWhenTheFlowExistsOrIsOff(t *testing.T) {
	f := newFix(t)
	f.session("s-1")
	f.docFor("docs/plans/p.md", "# p\n> issue: gofer-901")
	if _, err := f.svc.Start(StartInput{Issue: "gofer-901", Template: TemplateSmall, ProjectKey: "p", By: "human:a"}); err != nil {
		t.Fatal(err)
	}
	if b := f.svc.BriefForSession("s-1", "p", f.repo); b == nil || b.DocHint != nil || b.InFlow() {
		t.Fatalf("the issue has a flow: %+v", b)
	}

	f2 := newFix(t)
	f2.session("s-9")
	f2.uncommittedDoc("docs/design/draft.md", "# draft\n> issue: gofer-913")
	if b := f2.svc.BriefForSession("s-9", "p", f2.repo); b == nil || b.DocHint != nil {
		t.Fatalf("an uncommitted draft: %+v", b)
	}

	off := false
	f2.cfg.Projects["p"] = config.ProjectConfig{HostPath: f2.repo, Stage: &config.ProjectStage{Enabled: &off}}
	f2.docFor("docs/design/x.md", "# x\n> issue: gofer-921")
	if b := f2.svc.BriefForSession("s-9", "p", f2.repo); b != nil {
		t.Fatalf("the flow switch is off: %+v", b)
	}
}

// The hook renders the hint as the stage system line (SessionStart and the per-turn line alike).
func TestDocHintLineRendering(t *testing.T) {
	b := stagenote.Brief{Enabled: true, DocHint: &stagenote.DocHint{Doc: "docs/design/x.md", Issue: "gofer-931"}}
	line := stagenote.Line(i18n.ZhCN, b)
	for _, want := range []string{"docs/design/x.md", "gofer-931", "gofer stage start gofer-931"} {
		if !strings.Contains(line, want) {
			t.Errorf("hint line lacks %q: %s", want, line)
		}
	}
	if kind, _ := msgprefix.Classify(line); kind != msgprefix.Stage {
		t.Errorf("the hint must read as a stage line: %q", line)
	}
	if got := stagenote.SessionStartLine(i18n.ZhCN, &b); got != line {
		t.Errorf("SessionStart hint = %q, want %q", got, line)
	}
}
