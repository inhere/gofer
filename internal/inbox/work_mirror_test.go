package inbox

import (
	"strings"
	"testing"

	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/today"
)

type fakeMirror struct {
	items []jobstore.MirrorMissingItem
	err   error
}

func (f fakeMirror) MirrorMissing() ([]jobstore.MirrorMissingItem, error) { return f.items, f.err }

// Several stranded items make ONE card (the same key for all of them), listing the items and
// their issues and naming the repository to sync; through the 「等我」 folding it files under
// 「需要你处理」.
func TestWorkMirrorCardsMergeIntoOneCard(t *testing.T) {
	src := fakeMirror{items: []jobstore.MirrorMissingItem{
		{WorkItemID: "w-1", Title: "one", ProjectKey: "p1", Issues: []string{"gofer-a"},
			Repos: []jobstore.TrackerRepo{{TrackerID: "gofer"}}, Since: 100},
		{WorkItemID: "w-2", Title: "two", ProjectKey: "p1", Issues: []string{"gofer-b", "gofer-c"},
			Repos: []jobstore.TrackerRepo{{TrackerID: "gofer"}}, Since: 200},
	}}
	cards, err := WorkMirrorCards(src, "en", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(cards) != 1 {
		t.Fatalf("cards = %+v, want one merged card", cards)
	}
	c := cards[0]
	if c.Kind != today.KindWorkMirrorMissing || c.Key != KindWorkMirrorMissing+":all" {
		t.Fatalf("card = %+v", c)
	}
	for _, want := range []string{"w-1", "w-2", "gofer-a", "gofer-b", "gofer-c", "gofer repo sync"} {
		if !strings.Contains(c.Summary, want) {
			t.Errorf("summary %q must name %q", c.Summary, want)
		}
	}
	if strings.Count(c.Summary, "gofer`") > 1 {
		t.Errorf("the repository must be named once: %q", c.Summary)
	}
	if c.ActivityAt != 200 {
		t.Errorf("activity = %d, want the newest item", c.ActivityAt)
	}
	waiting := Waiting("en", cards)
	if len(waiting) != 1 || waiting[0].Waiting != string(CatAttention) {
		t.Fatalf("「等我」 = %+v, want one attention entry", waiting)
	}
}

// Nothing stranded makes no card; the project scope narrows who sees it.
func TestWorkMirrorCardsEmptyAndScoped(t *testing.T) {
	if cards, err := WorkMirrorCards(fakeMirror{}, "en", nil); err != nil || len(cards) != 0 {
		t.Fatalf("cards = %+v err %v, want none", cards, err)
	}
	src := fakeMirror{items: []jobstore.MirrorMissingItem{{WorkItemID: "w-1", Title: "one", ProjectKey: "p1", Issues: []string{"gofer-a"}, Since: 100}}}
	cards, err := WorkMirrorCards(src, "en", func(project string) bool { return project == "p2" })
	if err != nil || len(cards) != 0 {
		t.Fatalf("out-of-scope cards = %+v err %v, want none", cards, err)
	}
	if cards, err = WorkMirrorCards(src, "en", func(project string) bool { return project == "p1" }); err != nil || len(cards) != 1 {
		t.Fatalf("in-scope cards = %+v err %v, want one", cards, err)
	}
}
