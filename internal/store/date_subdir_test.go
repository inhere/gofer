package store

import (
	"testing"

	"github.com/gookit/goutil/x/assert"
)

func TestDateSubdir(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"job-2612261015-1a2b3c":        "20261226",
		"job-20261226-101500-1a2b3c4d": "20261226",
		"20261226-101500-1a2b3c4d":     "20261226",
		"custom-job-1":                 "",
		"job-short":                    "",
	}
	for id, want := range cases {
		assert.Eq(t, want, dateSubdir(id), "dateSubdir(%q)", id)
	}
}
