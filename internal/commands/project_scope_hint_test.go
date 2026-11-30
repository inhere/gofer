package commands

import (
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/inhere/gofer/internal/client"
)

func TestProjectScopeHint(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"ceiling 404", &client.StatusError{Status: http.StatusNotFound, Msg: "not found: project p1 not found"}, true},
		{"submit unknown project", fmt.Errorf("submit: %w", &client.StatusError{Status: http.StatusNotFound, Msg: `job rejected: unknown project: unknown project "p1"`}), true},
		{"local unknown project", errors.New(`unknown project "p1" on the server`), true},
		{"unknown job 404", &client.StatusError{Status: http.StatusNotFound, Msg: "unknown job: no job with id j1"}, false},
		{"project 400", &client.StatusError{Status: http.StatusBadRequest, Msg: "invalid project key"}, false},
		{"usage error", errors.New("project show requires a <key> argument"), false},
		{"nil", nil, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := projectScopeHint(c.err) != ""; got != c.want {
				t.Fatalf("projectScopeHint(%v) hint=%v, want %v", c.err, got, c.want)
			}
		})
	}
}
