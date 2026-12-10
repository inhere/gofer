package configtmpl

import (
	"reflect"
	"regexp"
	"strings"
	"testing"

	yaml "github.com/goccy/go-yaml"

	"github.com/inhere/gofer/internal/i18n"
)

// han matches a Han character: the English templates must carry none.
var han = regexp.MustCompile(`\p{Han}`)

// TestEnglishTemplatesMirrorChinese: each English template differs from its
// Chinese twin in COMMENTS ONLY. Two checks, so a dropped key, a changed value,
// a different order or a lost line cannot slip in:
//
//	1. the decoded documents are equal (keys, values, nesting, order of mappings);
//	2. the lines with the comments stripped are equal (blank lines and indentation
//	   of the YAML text included).
func TestEnglishTemplatesMirrorChinese(t *testing.T) {
	pairs := []struct {
		name, zh, en string
	}{
		{"gofer.example.yaml", ExampleYAML, ExampleYAMLEN},
		{"worker.example.yaml", WorkerExampleYAML, WorkerExampleYAMLEN},
	}
	for _, p := range pairs {
		t.Run(p.name, func(t *testing.T) {
			if p.en == "" {
				t.Fatalf("the English template is empty")
			}
			var zhDoc, enDoc any
			if err := yaml.Unmarshal([]byte(p.zh), &zhDoc); err != nil {
				t.Fatalf("decode the Chinese template: %v", err)
			}
			if err := yaml.Unmarshal([]byte(p.en), &enDoc); err != nil {
				t.Fatalf("decode the English template: %v", err)
			}
			if !reflect.DeepEqual(zhDoc, enDoc) {
				t.Errorf("the two templates decode differently:\nzh: %#v\nen: %#v", zhDoc, enDoc)
			}
			if zh, en := stripComments(p.zh), stripComments(p.en); zh != en {
				t.Errorf("the YAML text without comments differs:\n--- zh ---\n%s\n--- en ---\n%s", zh, en)
			}
		})
	}
}

// TestEnglishTemplatesHaveNoCJK: the English templates are written in English —
// no Han character survives, in a comment or anywhere else.
func TestEnglishTemplatesHaveNoCJK(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"gofer.example.en.yaml", ExampleYAMLEN},
		{"worker.example.en.yaml", WorkerExampleYAMLEN},
	} {
		if m := han.FindString(tc.body); m != "" {
			line := 0
			for i, l := range strings.Split(tc.body, "\n") {
				if han.MatchString(l) {
					line = i + 1
					t.Errorf("%s:%d: carries CJK (%q): %s", tc.name, line, m, strings.TrimSpace(l))
					break
				}
			}
		}
	}
}

// TestExampleYAMLFor: zh-CN gets the Chinese template, every other language the
// English one, and an unknown language resolves the way i18n.Resolve does.
func TestExampleYAMLFor(t *testing.T) {
	for _, tc := range []struct {
		lang i18n.Lang
		want string
	}{
		{i18n.ZhCN, ExampleYAML},
		{"zh_TW.UTF-8", ExampleYAML},
		{i18n.EN, ExampleYAMLEN},
		{"", ExampleYAML}, // i18n.Resolve's default is zh-CN
	} {
		if got := ExampleYAMLFor(tc.lang); got != tc.want {
			t.Errorf("ExampleYAMLFor(%q) is not the expected template", tc.lang)
		}
	}
	for _, tc := range []struct {
		lang i18n.Lang
		want string
	}{
		{i18n.ZhCN, WorkerExampleYAML},
		{i18n.EN, WorkerExampleYAMLEN},
	} {
		if got := WorkerExampleYAMLFor(tc.lang); got != tc.want {
			t.Errorf("WorkerExampleYAMLFor(%q) is not the expected template", tc.lang)
		}
	}
}

// stripComments drops every comment from a YAML body — whole comment lines and
// the trailing comment of a value line — keeping the remaining lines (and the
// blank ones) untouched, so two templates can be compared structurally.
func stripComments(body string) string {
	var out []string
	for _, line := range strings.Split(body, "\n") {
		if i := strings.Index(line, "#"); i >= 0 {
			line = line[:i]
		}
		line = strings.TrimRight(line, " \t")
		if strings.TrimSpace(line) == "" {
			continue
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}
