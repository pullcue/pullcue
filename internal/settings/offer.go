// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package settings

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/records"
)

// The IDs of the offer's buttons. Each button's value is one that
// ParseButtonValue reads.
const (
	ButtonSubscribe = "offer_subscribe"
	ButtonDecline   = "offer_decline"
)

// ButtonValue is the value of a button about a repository: the GitHub account
// whose it is, and the repository.
func ButtonValue(id records.GitHubUserID, repo records.RepositoryID) string {
	return id.String() + "/" + repo.String()
}

// ParseButtonValue reads a value that ButtonValue gave. ok is false for any
// other, which may be one from before settings belonged to a GitHub account.
func ParseButtonValue(s string) (id records.GitHubUserID, repo records.RepositoryID, ok bool) {
	account, repository, _ := strings.Cut(s, "/")
	a, errA := strconv.ParseInt(account, 10, 64)
	r, errR := strconv.ParseInt(repository, 10, 64)
	if errA != nil || errR != nil || a <= 0 || r <= 0 {
		return 0, 0, false
	}
	return records.GitHubUserID(a), records.RepositoryID(r), true
}

// OfferMessage is the DM that offers a person notifications about the
// repository of one of their pull requests: a card that asks, with the
// repository linked to it on githubWeb, and two buttons, Subscribe first. id
// is the GitHub account it is offered to.
func OfferMessage(id records.GitHubUserID, pr records.PullRequest, githubWeb string) chat.Message {
	return offer(pr.Repository, id, pr.Ref.Repository, githubWeb)
}

// offer is the offer's message for a repository, by its name and ID.
func offer(name string, id records.GitHubUserID, repo records.RepositoryID, githubWeb string) chat.Message {
	title := "Subscribe to this repository?"
	if name != "" {
		title = "Subscribe to repository " + name + "?"
	}
	ask := chat.Line{chat.Text("You recently created a PR in "), repoSpan(name, githubWeb),
		chat.Text(". Would you like to receive notifications when your PRs in this repository need attention?")}
	return chat.Message{
		Card: &chat.Card{
			Title: chat.Line{chat.Text(title)},
			Body:  []chat.Line{ask},
			Icon:  chat.IconSubscribe,
		},
		Buttons: offerButtons(id, repo),
	}
}

// offerButtons are the offer's two buttons for a repository.
func offerButtons(id records.GitHubUserID, repo records.RepositoryID) []chat.Button {
	value := ButtonValue(id, repo)
	return []chat.Button{
		{ID: ButtonSubscribe, Label: "Subscribe", Value: value, Primary: true},
		{ID: ButtonDecline, Label: "Ignore repository", Value: value},
	}
}

// OfferAnswered is what an offer says once it is answered: a card, with no
// icon and no buttons, that says whether the repository is now on and links to
// the person's settings.
func OfferAnswered(r records.PersonRepo, githubWeb string) chat.Message {
	if r.State == records.RepoOn {
		return chat.Message{Card: &chat.Card{
			Title: chat.Line{chat.Text("Subscribed to " + displayName(r.RepositoryName))},
			Body: []chat.Line{{chat.Text("You will receive notifications for your PRs in this repository. " +
				"You can adjust your settings in "), chat.SettingsLink("App Home")}},
		}}
	}
	title := chat.Line{chat.Text("Repository ignored")}
	if r.RepositoryName != "" {
		title = chat.Line{chat.Text("Repository "), repoSpan(r.RepositoryName, githubWeb), chat.Text(" ignored")}
	}
	return chat.Message{Card: &chat.Card{
		Title: title,
		Body: []chat.Line{{chat.Text("You will receive no notifications for your PRs in this repository. " +
			"You can subscribe in the "), chat.SettingsLink("App Home"), chat.Text(" tab")}},
	}}
}

// OfferRefused is what an offer says when the press of a button was refused:
// the offer again, with why below its question, an empty line between them,
// and its buttons, so that the person can press again once they have dealt
// with it.
func OfferRefused(name string, id records.GitHubUserID, repo records.RepositoryID, refusal *Refusal, githubWeb string) chat.Message {
	m := offer(name, id, repo, githubWeb)
	m.Card.Body = append(m.Card.Body, chat.Line{chat.Text("")}, offerRefusal(refusal))
	return m
}

// offerRefusal says why a press was refused, in words that follow the
// offer's question, which the form's messages do not. Every refusal about
// the repository says the same thing, so that the offer does not say whether
// a private repository exists. Ignore repository is refused only with
// ReasonNotLinked.
func offerRefusal(r *Refusal) chat.Line {
	switch r.Reason {
	case ReasonLimit:
		return chat.Line{chat.Text(fmt.Sprintf("However, you have %d subscriptions, the most PullCue allows. "+
			"You will need to remove one in ", Limit)), chat.SettingsLink("App Home"),
			chat.Text(" before you can subscribe to this one.")}
	case ReasonNotLinked:
		return chat.Line{chat.Text("However, you will need to link your GitHub account first, " +
			"so that PullCue can check that you can read this repository.")}
	case ReasonTooSlow:
		return chat.Line{chat.Text("However, checking this repository took too long. Press Subscribe to try again.")}
	default:
		return chat.Line{chat.Text("However, PullCue can't find this repository, or your GitHub account can't read it.")}
	}
}

// repoSpan is a repository's name linked to it on githubWeb, or as text if
// githubWeb is empty. A repository whose name is not known is "this
// repository".
func repoSpan(name, githubWeb string) chat.Span {
	if name == "" {
		return chat.Text("this repository")
	}
	if githubWeb == "" {
		return chat.Text(name)
	}
	parts := strings.Split(name, "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	return chat.Link(githubWeb+"/"+strings.Join(parts, "/"), name)
}

// displayName is a repository's stored name, or words for one whose name
// is not known.
func displayName(name string) string {
	if name == "" {
		return "this repository"
	}
	return name
}
