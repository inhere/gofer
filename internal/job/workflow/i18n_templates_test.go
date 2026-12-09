package workflow

import (
	"regexp"
	"strings"
	"testing"

	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/store"
)

var templateHan = regexp.MustCompile(`\p{Han}`)

// TestBuiltinTemplatePromptsZhCNVerbatim pins the zh-CN prompts of the built-in workflow
// templates verbatim: the text every zh-CN deployment's agents read, so a change to it
// has to be deliberate (the review-committee prompts were last reworded for
// gofer-m72y: the verifier keeps doubtful findings, reviewers read review rules).
func TestBuiltinTemplatePromptsZhCNVerbatim(t *testing.T) {
	t.Parallel()
	plan, err := ResolveBuiltinWorkflowTemplateIn(i18n.ZhCN, "plan-implement", map[string]string{"project": "p", "task": "T"})
	if err != nil {
		t.Fatal(err)
	}
	if want := "为下面的任务写一份实施方案（只读，不要修改文件）：\nT\n\n"; !strings.HasPrefix(plan.Steps[0].Prompt, want) {
		t.Errorf("plan prompt = %q", plan.Steps[0].Prompt)
	}
	if got, want := plan.Steps[1].Prompt, "按下面已审核的实施方案完成改动：\n\n${steps.plan.stdout}"; got != want {
		t.Errorf("implement prompt = %q, want %q", got, want)
	}
	rev, err := ResolveBuiltinWorkflowTemplateIn(i18n.ZhCN, "review-committee", map[string]string{"project": "p", "task": "T"})
	if err != nil {
		t.Fatal(err)
	}
	wantReview := "评审下面的对象：逐条列出发现的问题，每条附 文件:行 证据；不要修改任何文件。评审对象是某个提交或分支时按那个版本看（用 git 取出该版本里的文件），不要只看当前工作区。\n" +
		"如果当前工作目录下有 `.gofer/review-rules.yaml`，先读它：对评审的每个文件，再读路径模式与该文件匹配的规则文档（文件里的路径都相对 `.gofer/` 所在的目录），并按这些规则检查。" +
		"项目的编译器、lint、格式化工具已经能发现的问题不要再报。\n\n评审对象：T"
	if rev.Steps[0].Prompt != wantReview {
		t.Errorf("review prompt = %q, want %q", rev.Steps[0].Prompt, wantReview)
	}
	wantVerify := "你是评审委员会的核验人。评审对象：T\n各位评审的独立报告是下列结果目录（每行一个）中的 " + store.StdoutFile + " 文件：\n${steps.reviews.result_dir}\n" +
		"完整阅读每一份报告。对每条发现，对照评审对象的代码核对；评审对象是某个提交或分支时按那个版本看（用 git 取出该版本里的文件），不要只看当前工作区——它可能已经变了。" +
		"只有代码能证明发现不成立时才否决：它与评审对象毫无关系，或者被评审版本的代码直接与它矛盾——否决时引用反驳它的代码（文件:行）。" +
		"找不到它指向的代码时不要否决，写明在哪个版本、哪个位置找过，归入「未核实」。" +
		"无法确认也无法否定、看起来可疑的发现一律保留在「未核实」：误删一条真问题之后不会再有人发现，多留一条可疑的只多花读者一分钟。" +
		"价值不高的发现照常归入已确认或未核实，标注「次要」。多位评审报告的同一问题合并为一条。" +
		"输出一份汇总报告：已确认的发现（附 文件:行 证据）、未核实的发现（说明哪一点无法确定）、被否决的发现（附反驳它的代码引用），以及评审遗漏的问题。不要修改任何文件。"
	if rev.Steps[1].Prompt != wantVerify {
		t.Errorf("verify prompt = %q, want %q", rev.Steps[1].Prompt, wantVerify)
	}
}

// TestBuiltinTemplatePromptsEnglishHaveNoCJK: the English prompts stand on their own and
// keep the same steps and variable references as the Chinese ones.
func TestBuiltinTemplatePromptsEnglishHaveNoCJK(t *testing.T) {
	t.Parallel()
	zh, en := BuiltinWorkflowTemplatesIn(i18n.ZhCN), BuiltinWorkflowTemplatesIn(i18n.EN)
	if len(zh) != len(en) {
		t.Fatalf("template count differs: %d vs %d", len(zh), len(en))
	}
	ref := regexp.MustCompile(`\$\{[^}]*\}`)
	for i := range en {
		for j, st := range en[i].Spec.Steps {
			if templateHan.MatchString(st.Prompt) {
				t.Errorf("%s step %q: English prompt carries CJK: %q", en[i].Name, st.Name, st.Prompt)
			}
			if a, b := ref.FindAllString(zh[i].Spec.Steps[j].Prompt, -1), ref.FindAllString(st.Prompt, -1); strings.Join(a, " ") != strings.Join(b, " ") {
				t.Errorf("%s step %q: variable references differ: %v vs %v", en[i].Name, st.Name, a, b)
			}
		}
	}
	got, err := ResolveBuiltinWorkflowTemplateIn(i18n.EN, "plan-implement", map[string]string{"project": "p", "task": "T"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got.Steps[0].Prompt, "\nT\n\n") || !strings.HasPrefix(got.Steps[0].Prompt, "Write an implementation plan") {
		t.Errorf("English plan prompt = %q", got.Steps[0].Prompt)
	}
}

// TestReviewRangeTemplate pins the review-range template: the two built-in steps, the
// reviewer fan results the check reads, and the rule that a prompt never shows a
// gofer-review block of its own (an agent quoting it would be read as the result) and
// never carries a variable it can not see (prompts are rendered at template time).
func TestReviewRangeTemplate(t *testing.T) {
	t.Parallel()
	for _, lang := range i18n.Supported() {
		spec, err := ResolveBuiltinWorkflowTemplateIn(lang, "review-range", map[string]string{"project": "p", "range": "main..feat"})
		if err != nil {
			t.Fatalf("%s: %v", lang, err)
		}
		if len(spec.Steps) != 4 {
			t.Fatalf("%s: %d steps, want 4", lang, len(spec.Steps))
		}
		scope, reviews, check := spec.Steps[0], spec.Steps[1], spec.Steps[3]
		if scope.Uses != "gofer/review-scope" || check.Uses != "gofer/review-check" {
			t.Errorf("%s: uses = %q / %q", lang, scope.Uses, check.Uses)
		}
		if scope.With["range"] != "main..feat" {
			t.Errorf("%s: scope with.range = %v", lang, scope.With["range"])
		}
		wantEnv := map[string]string{
			"GOFER_REVIEW_SCOPE_DIR":   "${steps.scope.result_dir}",
			"GOFER_REVIEW_A_DIR":       "${steps.reviews.f1.result_dir}",
			"GOFER_REVIEW_B_DIR":       "${steps.reviews.f2.result_dir}",
			"GOFER_REVIEW_SUMMARY_DIR": "${steps.summary.result_dir}",
		}
		if len(check.Env) != len(wantEnv) {
			t.Errorf("%s: check env = %v", lang, check.Env)
		}
		for k, want := range wantEnv {
			if check.Env[k] != want {
				t.Errorf("%s: check env %s = %q, want %q", lang, k, check.Env[k], want)
			}
		}
		if len(reviews.Agents) != 2 {
			t.Errorf("%s: reviewers = %v", lang, reviews.Agents)
		}
		for _, st := range spec.Steps {
			if strings.Contains(st.Prompt, "```gofer-review") {
				t.Errorf("%s step %q: the prompt carries a gofer-review block", lang, st.Name)
			}
			if strings.Contains(st.Prompt, "${vars.task}") {
				t.Errorf("%s step %q: the prompt carries ${vars.task}, which it can not see", lang, st.Name)
			}
		}
	}
}
