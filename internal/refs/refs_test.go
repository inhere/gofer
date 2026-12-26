package refs

import (
	"reflect"
	"testing"
)

func TestExtract(t *testing.T) {
	for _, tc := range []struct {
		name string
		text string
		want []Reference
	}{
		{"all contexts and dedupe", "gofer-w9b2 [job-20261028-235959-0123abcd] plan-demo todo-1 wf-chain `gofer-w9b2` https://x/job-20261028-235959-0123abcd", []Reference{{KindIssue, "gofer-w9b2"}, {KindJob, "job-20261028-235959-0123abcd"}, {KindPlan, "plan-demo"}, {KindTodo, "todo-1"}, {KindWF, "wf-chain"}}},
		{"not partial job", "job-20261028-235959-short", []Reference{}},
		// Short object ids (plan/todo/wf minted from now on) and the older long form stay
		// both extractable — nothing migrates an id, so both shapes must be recognised.
		{"short ids", "job-2612072300-5693cb plan-2612072300-5693cc took todo-2612072300-5693cd through wf-2612072300-5693ce", []Reference{{KindJob, "job-2612072300-5693cb"}, {KindPlan, "plan-2612072300-5693cc"}, {KindTodo, "todo-2612072300-5693cd"}, {KindWF, "wf-2612072300-5693ce"}}},
		{"long ids", "plan-20261207-230031-5693cc63 todo-20261207-230031-5693cc64 wf-20261207-230031-5693cc65", []Reference{{KindPlan, "plan-20261207-230031-5693cc63"}, {KindTodo, "todo-20261207-230031-5693cc64"}, {KindWF, "wf-20261207-230031-5693cc65"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Extract(tc.text); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("Extract() = %#v, want %#v", got, tc.want)
			}
		})
	}
}
