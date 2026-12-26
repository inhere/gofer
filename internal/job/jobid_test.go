package job

import (
	"regexp"
	"strings"
	"testing"
	"time"
)

// newJobIDRe is the id shape Submit mints now that job ids share util.ShortID
// with plan / todo / wf / dec (gofer-e1u4): job-<yymmddHHMM>-<6 hex>.
var newJobIDRe = regexp.MustCompile(`^job-\d{10}-[0-9a-f]{6}$`)

// TestGenJobIDCarriesKindPrefix pins the new short job id shape. Only minting
// changes: older long ids (with or without the job- prefix) stay valid everywhere,
// so the checks that read an id must accept all three shapes (see store.dateSubdir,
// hookrelay.submittedJobRE, and generatedJobIDRe).
func TestGenJobIDCarriesKindPrefix(t *testing.T) {
	t.Parallel()
	s := &Service{nowFn: func() time.Time { return time.Date(2026, 10, 21, 21, 24, 12, 0, time.UTC) }}
	got := s.genJobID()
	if want := JobIDPrefix + "2610212124-"; !strings.HasPrefix(got, want) {
		t.Fatalf("genJobID() = %q, want prefix %q", got, want)
	}
	if !newJobIDRe.MatchString(got) {
		t.Fatalf("genJobID() = %q, want shape %s", got, newJobIDRe)
	}
	if !generatedJobIDRe.MatchString(got) {
		t.Fatalf("generatedJobIDRe rejected newly minted id %q", got)
	}
	if other := s.genJobID(); other == got {
		t.Fatalf("genJobID() returned the same id twice: %q", got)
	}
	for _, legacy := range []string{"job-20261021-212412-6a715d34", "20261021-212412-6a715d34"} {
		if !generatedJobIDRe.MatchString(legacy) {
			t.Fatalf("generatedJobIDRe rejected legacy id %q", legacy)
		}
	}
	for _, nonJob := range []string{"rel-v1", "job-2610212124-short", "2610212124-6a715d"} {
		if generatedJobIDRe.MatchString(nonJob) {
			t.Fatalf("generatedJobIDRe matched non-job id %q", nonJob)
		}
	}
}
