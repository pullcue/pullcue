package subscriptions

import (
	"fmt"
	"net/url"
	"strings"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/records"
)

// The IDs of the offer's buttons. Each button's value is the repository's
// ID.
const (
	ButtonSubscribe = "offer_subscribe"
	ButtonDecline   = "offer_decline"
)

// OfferMessage is the DM that offers a user a subscription to the
// repository of one of their pull requests: a card that asks, with the
// repository linked to it on githubWeb, and two buttons, Subscribe first.
func OfferMessage(pr records.PullRequest, githubWeb string) chat.Message {
	return offer(pr.Repository, pr.Ref.Repository, githubWeb)
}

// offer is the offer's message for a repository, by its name and ID.
func offer(name string, repo records.RepositoryID, githubWeb string) chat.Message {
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
		Buttons: offerButtons(repo),
	}
}

// offerButtons are the offer's two buttons for a repository.
func offerButtons(repo records.RepositoryID) []chat.Button {
	value := repo.String()
	return []chat.Button{
		{ID: ButtonSubscribe, Label: "Subscribe", Value: value, Primary: true},
		{ID: ButtonDecline, Label: "Ignore repository", Value: value},
	}
}

// OfferAnswered is what an offer says once it is answered: a card, with no
// icon and no buttons, that says whether the user is now subscribed to the
// repository and links to their settings.
func OfferAnswered(sub records.Subscription, githubWeb string) chat.Message {
	if sub.State == records.SubscriptionSubscribed {
		return chat.Message{Card: &chat.Card{
			Title: chat.Line{chat.Text("Subscribed to " + displayName(sub.RepositoryName))},
			Body: []chat.Line{{chat.Text("You will receive notifications for your PRs in this repository. " +
				"You can adjust your settings in "), chat.SettingsLink("App Home")}},
		}}
	}
	title := chat.Line{chat.Text("Repository ignored")}
	if sub.RepositoryName != "" {
		title = chat.Line{chat.Text("Repository "), repoSpan(sub.RepositoryName, githubWeb), chat.Text(" ignored")}
	}
	return chat.Message{Card: &chat.Card{
		Title: title,
		Body: []chat.Line{{chat.Text("You will receive no notifications for your PRs in this repository. " +
			"You can subscribe in the "), chat.SettingsLink("App Home"), chat.Text(" tab")}},
	}}
}

// OfferRefused is what an offer says when pressing Subscribe was refused:
// the offer again, with why below its question, an empty line between them,
// and its buttons, so that the user can press Subscribe again once they have
// dealt with it.
func OfferRefused(name string, repo records.RepositoryID, refusal *Refusal, githubWeb string) chat.Message {
	m := offer(name, repo, githubWeb)
	m.Card.Body = append(m.Card.Body, chat.Line{chat.Text("")}, offerRefusal(refusal))
	return m
}

// offerRefusal says why Subscribe was refused, in words that follow the
// offer's question, which the form's messages do not. Every refusal about
// the repository but running out of time says the same thing, so that the
// offer does not say whether a private repository exists.
func offerRefusal(r *Refusal) chat.Line {
	switch {
	case r.Reason == ReasonLimit:
		return chat.Line{chat.Text(fmt.Sprintf("However, you have %d subscriptions, the most Pull Cue allows. "+
			"You will need to remove one in ", Limit)), chat.SettingsLink("App Home"),
			chat.Text(" before you can subscribe to this one.")}
	case r.Reason == ReasonNotLinked:
		return chat.Line{chat.Text("However, you will need to link your GitHub account first, " +
			"so that Pull Cue can check that you can read this repository.")}
	case r.Message == msgTooSlow:
		return chat.Line{chat.Text("However, checking this repository took too long. Press Subscribe to try again.")}
	default:
		return chat.Line{chat.Text("However, Pull Cue can't find this repository, or your GitHub account can't read it.")}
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
