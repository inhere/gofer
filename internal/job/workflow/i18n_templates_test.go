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
// templates to the literals they were before they moved into the prompts templates
// (S3e): the text every zh-CN deployment's agents already read.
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
	wantReview := "评审下面的对象：逐条列出发现的问题，每条附 文件:行 证据；不要修改任何文件。\n" +
		"如果项目里有 `.gofer/review-rules.yaml`，先读它：对评审的每个文件，再读路径模式与该文件匹配的规则文档，并按这些规则检查。" +
		"精度优先于召回：项目的编译器、lint、格式化工具已经能发现的问题不要再报。\n\n评审对象：T"
	if rev.Steps[0].Prompt != wantReview {
		t.Errorf("review prompt = %q, want %q", rev.Steps[0].Prompt, wantReview)
	}
	wantVerify := "你是评审委员会的核验人。各位评审的独立报告是下列结果目录（每行一个）中的 " + store.StdoutFile + " 文件：\n${steps.reviews.result_dir}\n" +
		"完整阅读每一份报告。对每条发现，打开当前项目里真实的源代码核对。" +
		"只有代码本身能证明它不成立时才否决：它指向的代码不存在或不在评审范围内，或者代码直接与它矛盾——否决时引用那段代码作为理由。" +
		"无法确认也无法否定、看起来可疑或价值不高的发现一律保留，标注「未核实」或「次要」：误删一条真问题之后不会再有人发现，多留一条可疑的只多花读者一分钟。" +
		"多位评审报告的同一问题合并为一条。" +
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
