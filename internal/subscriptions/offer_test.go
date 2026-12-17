package subscriptions

import (
	"testing"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/records"
)

func TestOfferMessage(t *testing.T) {
	pr := records.PullRequest{
		Ref:        records.PRRef{Installation: 7, Repository: 100, Number: 5},
		Repository: "acme/api",
		Title:      "Add rate limiting",
		URL:        "https://github.com/acme/api/pull/5",
	}
	m := OfferMessage(pr)
	const want = "You have a PR in acme/api\nacme/api #5  Add rate limiting\nGet notifications about your PRs in acme/api?"
	if got := m.PlainText(); got != want {
		t.Errorf("text =\n%s\nwant\n%s", got, want)
	}
	if got := m.Lines[1][0]; got.Kind != chat.SpanLink || got.URL != pr.URL {
		t.Errorf("the pull request's line starts with %+v, want a link to it", got)
	}
	wantButtons := []chat.Button{
		{ID: ButtonSubscribe, Label: "Subscribe", Value: "100", Primary: true},
		{ID: ButtonCustomize, Label: "Customize…", Value: "100"},
		{ID: ButtonDecline, Label: "Not this repository", Value: "100"},
	}
	if len(m.Buttons) != len(wantButtons) {
		t.Fatalf("buttons = %+v", m.Buttons)
	}
	for i, b := range m.Buttons {
		if b != wantButtons[i] {
			t.Errorf("button %d = %+v, want %+v", i, b, wantButtons[i])
		}
	}
	if m.Card != nil {
		t.Error("the offer has a card")
	}
}
