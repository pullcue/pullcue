package slackui

import (
	"os"
	"strings"
	"testing"

	"github.com/slack-go/slack"

	"github.com/pullcue/pullcue/internal/store"
)

// The form's button puts the sizes on top of it, and leaves the form alone.
func TestCardSizes(t *testing.T) {
	golden(t, "sizes.json", CardSizesView())
	f := newFixture(t, store.NewMemory())
	a := listAction(alice, actionSizes, "")
	a.ViewID = "VFORM"
	f.ui.Action(ctx, a)
	if c := f.slack.expect(t, "views.push")[0]; c.Trigger != "T-ACT" || mustJSON(t, c.view(t)) != mustJSON(t, CardSizesView()) {
		t.Errorf("pushed with %q: %s", c.Trigger, c.View)
	}

	f.slack.failWith("views.push", "expired_trigger_id")
	f.ui.Action(ctx, a)
	f.slack.expect(t, "views.push")
	if !strings.Contains(f.log.String(), "could not show the card sizes") {
		t.Errorf("the log is %s", f.log.String())
	}
}

// The website publishes the guide's pictures from the docs folder, so one that is
// renamed there would leave a gap in the popup.
func TestCardPicturesExist(t *testing.T) {
	var n int
	for _, b := range CardSizesView().Blocks.BlockSet {
		if b, ok := b.(*slack.ImageBlock); ok {
			n++
			name, found := strings.CutPrefix(b.ImageURL, "https://pullcue.dev/")
			if _, err := os.Stat("../../" + name); !found || err != nil {
				t.Errorf("%s: %v", b.ImageURL, err)
			}
		}
	}
	if n != 3 {
		t.Errorf("%d pictures", n)
	}
}
