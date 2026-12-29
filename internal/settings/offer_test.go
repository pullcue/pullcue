// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package settings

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
	{ID: ButtonSubscribe, Label: "Subscribe", Value: "42/100", Primary: true},
	{ID: ButtonDecline, Label: "Ignore repository", Value: "42/100"},
}

func TestOfferMessage(t *testing.T) {
	pr := records.PullRequest{
		Ref:        records.PRRef{Installation: 7, Repository: 100, Number: 5},
		Repository: "acme/api",
		Title:      "Add rate limiting",
		URL:        "https://github.com/acme/api/pull/5",
	}
	m := OfferMessage(42, pr, site)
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
	if got := OfferMessage(42, pr, "").Card.Body[0][1]; got != chat.Text("acme/api") {
		t.Errorf("with no site, the repository is %+v", got)
	}
}

func TestOfferAnswered(t *testing.T) {
	repo := func(state records.RepoState, name string) records.PersonRepo {
		return records.PersonRepo{Person: 42, Repository: 100, RepositoryName: name, State: state}
	}
	tests := []struct {
		name  string
		repo  records.PersonRepo
		text  string
		title chat.Line
		body  chat.Line
	}{
		{
			name:  "on",
			repo:  repo(records.RepoOn, "acme/api"),
			text:  subscribedText,
			title: chat.Line{chat.Text("Subscribed to acme/api")},
			body: chat.Line{chat.Text("You will receive notifications for your PRs in this repository. You can adjust your settings in "),
				chat.SettingsLink("App Home")},
		},
		{
			name:  "ignored",
			repo:  repo(records.RepoIgnored, "acme/api"),
			text:  ignoredText,
			title: chat.Line{chat.Text("Repository "), chat.Link("https://github.com/acme/api", "acme/api"), chat.Text(" ignored")},
			body: chat.Line{chat.Text("You will receive no notifications for your PRs in this repository. You can subscribe in the "),
				chat.SettingsLink("App Home"), chat.Text(" tab")},
		},
		{
			name: "ignored, with no name",
			repo: repo(records.RepoIgnored, ""),
			text: "Repository ignored\nYou will receive no notifications for your PRs in this repository. You can subscribe in the App Home tab",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := OfferAnswered(tt.repo, site)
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

// offerLimitText is the refusal at the limit, as an offer says it.
const offerLimitText = "However, you have 50 subscriptions, the most PullCue allows. " +
	"You will need to remove one in App Home before you can subscribe to this one."

func TestOfferRefused(t *testing.T) {
	cantRead := "However, PullCue can't find this repository, or your GitHub account can't read it."
	for _, tt := range []struct {
		name    string
		refusal Refusal
		text    string
	}{
		{"limit", Refusal{Reason: ReasonLimit, Message: MsgLimit}, offerLimitText},
		{"not linked", Refusal{Reason: ReasonNotLinked, Message: msgNotLinked},
			"However, you will need to link your GitHub account first, so that PullCue can check that you can read this repository."},
		// One text for a repository that is not found, not installed or not
		// readable, whatever the form would say.
		{"can't find", Refusal{Reason: ReasonRepository, Message: cantFind("acme/api")}, cantRead},
		{"other", Refusal{Reason: ReasonRepository, Message: msgNotAName}, cantRead},
		{"too slow", Refusal{Reason: ReasonTooSlow, Message: msgTooSlow},
			"However, checking this repository took too long. Press Subscribe to try again."},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m := OfferRefused("acme/api", 42, 100, &tt.refusal, site)
			// The question, an empty line, then the refusal.
			if got, want := m.PlainText(), offerTitle+"\n"+offerAsk+"\n\n"+tt.text; got != want {
				t.Errorf("text =\n%s\nwant\n%s", got, want)
			}
			if m.Card == nil || m.Card.Icon != chat.IconSubscribe || !reflect.DeepEqual(m.Buttons, offerButtonsWant) {
				t.Errorf("message %+v", m)
			}
		})
	}
	// At the limit, App Home is the link to the settings.
	m := OfferRefused("acme/api", 42, 100, &Refusal{Reason: ReasonLimit, Message: MsgLimit}, site)
	last := m.Card.Body[len(m.Card.Body)-1]
	if len(last) != 3 || last[1] != chat.SettingsLink("App Home") {
		t.Errorf("the refusal is %+v, want App Home linked to the settings", last)
	}
}

func TestParseButtonValue(t *testing.T) {
	id, repo, ok := ParseButtonValue(offerButtonsWant[0].Value)
	if !ok || id != 42 || repo != 100 {
		t.Errorf("read %d, %d, %v", id, repo, ok)
	}
	// An offer sent before settings belonged to an account names only the
	// repository.
	for _, s := range []string{"100", "", "/", "42/", "/100", "a/100", "42/b", "42/100/7", "0/100", "42/-1"} {
		if id, repo, ok := ParseButtonValue(s); ok || id != 0 || repo != 0 {
			t.Errorf("ParseButtonValue(%q) = %d, %d, %v", s, id, repo, ok)
		}
	}
}
