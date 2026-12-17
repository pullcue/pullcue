package subscriptions

import (
	"reflect"
	"testing"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/records"
)

// site is the GitHub site the tests link to.
const site = "https://github.com"

// The texts of the offer's card, for acme/api.
const (
	offerTitle = "Subscribe to repository acme/api?"
	offerAsk   = "You recently created a PR in acme/api. Would you like to receive notifications when your PRs in this repository need attention?"
)

// The texts of the answered offer's cards, for acme/api.
const (
	subscribedText = "Subscribed to acme/api\nYou will receive notifications for your PRs in this repository. You can adjust your settings in App Home"
	ignoredText    = "Repository acme/api ignored\nYou will receive no notifications for your PRs in this repository. You can subscribe in the App Home tab"
)

var offerButtonsWant = []chat.Button{
	{ID: ButtonSubscribe, Label: "Subscribe", Value: "100", Primary: true},
	{ID: ButtonDecline, Label: "Ignore repository", Value: "100"},
}

func TestOfferMessage(t *testing.T) {
	pr := records.PullRequest{
		Ref:        records.PRRef{Installation: 7, Repository: 100, Number: 5},
		Repository: "acme/api",
		Title:      "Add rate limiting",
		URL:        "https://github.com/acme/api/pull/5",
	}
	m := OfferMessage(pr, site)
	if got, want := m.PlainText(), offerTitle+"\n"+offerAsk; got != want {
		t.Errorf("text =\n%s\nwant\n%s", got, want)
	}
	if m.Card == nil || m.Card.Icon != chat.IconSubscribe || len(m.Card.Subtitle) != 0 || len(m.Lines) != 0 {
		t.Fatalf("card %+v, lines %+v", m.Card, m.Lines)
	}
	if got := m.Card.Body[0][1]; got != chat.Link("https://github.com/acme/api", "acme/api") {
		t.Errorf("the repository is %+v, want a link to it", got)
	}
	if !reflect.DeepEqual(m.Buttons, offerButtonsWant) {
		t.Errorf("buttons %+v", m.Buttons)
	}
	// The offer does not name the pull request.
	for _, l := range m.AllLines() {
		for _, s := range l {
			if s.URL == pr.URL || s.Text == pr.Title {
				t.Errorf("the offer names the pull request: %+v", s)
			}
		}
	}
	// With no GitHub site, the name is text.
	if got := OfferMessage(pr, "").Card.Body[0][1]; got != chat.Text("acme/api") {
		t.Errorf("with no site, the repository is %+v", got)
	}
}

func TestOfferAnswered(t *testing.T) {
	sub := func(state records.SubscriptionState, name string) records.Subscription {
		return records.Subscription{Repository: 100, RepositoryName: name, State: state}
	}
	tests := []struct {
		name  string
		sub   records.Subscription
		text  string
		title chat.Line
		body  chat.Line
	}{
		{
			name:  "subscribed",
			sub:   sub(records.SubscriptionSubscribed, "acme/api"),
			text:  subscribedText,
			title: chat.Line{chat.Text("Subscribed to acme/api")},
			body: chat.Line{chat.Text("You will receive notifications for your PRs in this repository. You can adjust your settings in "),
				chat.SettingsLink("App Home")},
		},
		{
			name:  "ignored",
			sub:   sub(records.SubscriptionDeclined, "acme/api"),
			text:  ignoredText,
			title: chat.Line{chat.Text("Repository "), chat.Link("https://github.com/acme/api", "acme/api"), chat.Text(" ignored")},
			body: chat.Line{chat.Text("You will receive no notifications for your PRs in this repository. You can subscribe in the "),
				chat.SettingsLink("App Home"), chat.Text(" tab")},
		},
		{
			name: "ignored, with no name",
			sub:  sub(records.SubscriptionDeclined, ""),
			text: "Repository ignored\nYou will receive no notifications for your PRs in this repository. You can subscribe in the App Home tab",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := OfferAnswered(tt.sub, site)
			if got := m.PlainText(); got != tt.text {
				t.Errorf("text =\n%s\nwant\n%s", got, tt.text)
			}
			if m.Card == nil || m.Card.Icon != "" || len(m.Buttons) != 0 || len(m.Lines) != 0 {
				t.Fatalf("message %+v", m)
			}
			if tt.title != nil && !reflect.DeepEqual(m.Card.Title, tt.title) {
				t.Errorf("title %+v", m.Card.Title)
			}
			if tt.body != nil && !reflect.DeepEqual(m.Card.Body, []chat.Line{tt.body}) {
				t.Errorf("body %+v", m.Card.Body)
			}
		})
	}
}

func TestOfferRefused(t *testing.T) {
	m := OfferRefused("acme/api", 100, MsgLimit, site)
	if got, want := m.PlainText(), offerTitle+"\n"+MsgLimit+"\n"+offerAsk; got != want {
		t.Errorf("text =\n%s\nwant\n%s", got, want)
	}
	if m.Card == nil || m.Card.Icon != chat.IconSubscribe || !reflect.DeepEqual(m.Buttons, offerButtonsWant) {
		t.Errorf("message %+v", m)
	}
}
