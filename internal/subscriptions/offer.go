package subscriptions

import (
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

// offer is the offer's message for a repository, by its name and ID, with
// the card's body after any lines given first.
func offer(name string, repo records.RepositoryID, githubWeb string, first ...chat.Line) chat.Message {
	title := "Subscribe to this repository?"
	if name != "" {
		title = "Subscribe to repository " + name + "?"
	}
	ask := chat.Line{chat.Text("You recently created a PR in "), repoSpan(name, githubWeb),
		chat.Text(". Would you like to receive notifications when your PRs in this repository need attention?")}
	return chat.Message{
		Card: &chat.Card{
			Title: chat.Line{chat.Text(title)},
			Body:  append(first, ask),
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
// the offer again, with why at the top of its card, and its buttons, so that
// the user can press Subscribe again once they have dealt with it.
func OfferRefused(name string, repo records.RepositoryID, reason, githubWeb string) chat.Message {
	return offer(name, repo, githubWeb, chat.Line{chat.Text(reason)})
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
