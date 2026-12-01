package jobstore

import (
	"errors"
	"strings"
	"testing"

	"github.com/gookit/goutil/x/assert"
)

func baseAnn() DocAnnotation {
	return DocAnnotation{Project: "p1", Path: "docs/design/x.md", Quote: "the store", Kind: AnnKindComment, Body: "why?", Author: "human:a"}
}

func TestDocAnnotationLifecycle(t *testing.T) {
	s := openTest(t)
	a, err := s.CreateDocAnnotation(baseAnn())
	assert.NoErr(t, err)
	assert.Eq(t, AnnOpen, a.State)
	assert.True(t, strings.HasPrefix(a.ID, "an-"))

	b := baseAnn()
	b.Path, b.Kind, b.Body, b.Replacement, b.WorkItemID, b.ReviewRound = "docs/other.md", AnnKindChange, "", "a table", "w-1", 2
	other, err := s.CreateDocAnnotation(b)
	assert.NoErr(t, err)

	list, err := s.ListDocAnnotations(AnnotationFilter{Project: "p1", Path: "docs/design/x.md", Round: -1})
	assert.NoErr(t, err)
	assert.Eq(t, 1, len(list))
	assert.Eq(t, a.ID, list[0].ID)

	byItem, err := s.ListDocAnnotations(AnnotationFilter{WorkItemID: "w-1", Round: 2})
	assert.NoErr(t, err)
	assert.Eq(t, 1, len(byItem))
	none, err := s.ListDocAnnotations(AnnotationFilter{WorkItemID: "w-1", Round: 1})
	assert.NoErr(t, err)
	assert.Eq(t, 0, len(none))

	got, err := s.SetDocAnnotationState(a.ID, AnnResolved, "human:a")
	assert.NoErr(t, err)
	assert.Eq(t, AnnResolved, got.State)
	assert.Eq(t, "human:a", got.ResolvedBy)
	assert.True(t, got.ResolvedAt > 0)
	open, err := s.ListDocAnnotations(AnnotationFilter{Project: "p1", State: AnnOpen, Round: -1})
	assert.NoErr(t, err)
	assert.Eq(t, 1, len(open))
	assert.Eq(t, other.ID, open[0].ID)

	got, err = s.SetDocAnnotationState(a.ID, AnnOpen, "human:a")
	assert.NoErr(t, err)
	assert.Eq(t, AnnOpen, got.State)
	assert.Eq(t, "", got.ResolvedBy)

	assert.NoErr(t, s.DeleteDocAnnotation(a.ID))
	_, ok, err := s.GetDocAnnotation(a.ID)
	assert.NoErr(t, err)
	assert.False(t, ok)
	assert.True(t, errors.Is(s.DeleteDocAnnotation(a.ID), ErrAnnotationNotFound))
	_, err = s.SetDocAnnotationState("an-missing", AnnResolved, "x")
	assert.True(t, errors.Is(err, ErrAnnotationNotFound))
}

func TestCreateDocAnnotationValidates(t *testing.T) {
	s := openTest(t)
	cases := map[string]func(*DocAnnotation){
		"no project":      func(a *DocAnnotation) { a.Project = "" },
		"no quote":        func(a *DocAnnotation) { a.Quote = "  " },
		"bad kind":        func(a *DocAnnotation) { a.Kind = "nit" },
		"comment no body": func(a *DocAnnotation) { a.Body = "" },
		"change no repl":  func(a *DocAnnotation) { a.Kind, a.Body = AnnKindChange, "" },
		"quote too long":  func(a *DocAnnotation) { a.Quote = strings.Repeat("q", AnnQuoteMax+1) },
		"body too long":   func(a *DocAnnotation) { a.Body = strings.Repeat("b", AnnBodyMax+1) },
	}
	for name, mut := range cases {
		a := baseAnn()
		mut(&a)
		_, err := s.CreateDocAnnotation(a)
		assert.True(t, errors.Is(err, ErrAnnotationInvalid), name)
	}
}

func TestDocAnnotationContextIsCutOnRuneBoundaries(t *testing.T) {
	s := openTest(t)
	a := baseAnn()
	a.Prefix = strings.Repeat("前", 40) // 120 bytes
	a.Suffix = strings.Repeat("后", 40)
	got, err := s.CreateDocAnnotation(a)
	assert.NoErr(t, err)
	assert.True(t, len(got.Prefix) <= AnnContextMax && len(got.Suffix) <= AnnContextMax)
	assert.True(t, strings.Trim(got.Prefix, "前") == "" && strings.Trim(got.Suffix, "后") == "")
}

func TestReviewRoundsAreNumberedPerItem(t *testing.T) {
	s := openTest(t)
	r1, err := s.RecordReviewRound("w-1", map[string]string{"docs/a.md": "aaa1111"})
	assert.NoErr(t, err)
	r2, err := s.RecordReviewRound("w-1", map[string]string{"docs/a.md": "bbb2222"})
	assert.NoErr(t, err)
	other, err := s.RecordReviewRound("w-2", nil)
	assert.NoErr(t, err)
	assert.Eq(t, 1, r1.Round)
	assert.Eq(t, 2, r2.Round)
	assert.Eq(t, 1, other.Round)

	list, err := s.ListReviewRounds("w-1")
	assert.NoErr(t, err)
	assert.Eq(t, 2, len(list))
	assert.Eq(t, "bbb2222", list[1].Docs["docs/a.md"])
	latest, ok, err := s.LatestReviewRound("w-1")
	assert.NoErr(t, err)
	assert.True(t, ok)
	assert.Eq(t, 2, latest.Round)

	assert.NoErr(t, s.SetReviewRoundFeedback("w-1", 2, FeedbackNone))
	latest, _, _ = s.LatestReviewRound("w-1")
	assert.Eq(t, FeedbackNone, latest.Feedback)
	_, ok, err = s.LatestReviewRound("w-none")
	assert.NoErr(t, err)
	assert.False(t, ok)
}

func TestDeletingAWorkItemDropsItsRoundsAndDetachesAnnotations(t *testing.T) {
	s := openTest(t)
	w := stageItem(t, s)
	_, err := s.RecordReviewRound(w.ID, nil)
	assert.NoErr(t, err)
	a := baseAnn()
	a.WorkItemID, a.ReviewRound = w.ID, 1
	made, err := s.CreateDocAnnotation(a)
	assert.NoErr(t, err)
	dropped := WorkDropped
	_, _, err = s.UpdateWorkItem(w.ID, WorkItemPatch{Status: &dropped}, 0, "human:a")
	assert.NoErr(t, err)
	assert.NoErr(t, s.DeleteWorkItem(w.ID, "human:a"))
	rounds, err := s.ListReviewRounds(w.ID)
	assert.NoErr(t, err)
	assert.Eq(t, 0, len(rounds))
	got, ok, err := s.GetDocAnnotation(made.ID)
	assert.NoErr(t, err)
	assert.True(t, ok)
	assert.Eq(t, "", got.WorkItemID)
}
