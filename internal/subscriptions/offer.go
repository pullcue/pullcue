package subscriptions

import (
	"strconv"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/records"
)

// The IDs of the offer's buttons. Each button's value is the repository's
// ID.
const (
	ButtonSubscribe = "offer_subscribe"
	ButtonCustomize = "offer_customize"
	ButtonDecline   = "offer_decline"
)

// OfferMessage is the DM that offers a user a subscription to the
// repository of one of their pull requests: it names the repository and the
// pull request, linked to it, and asks with three buttons, Subscribe first.
func OfferMessage(pr records.PullRequest) chat.Message {
	repo := pr.Repository
	return chat.Message{
		Lines: []chat.Line{
			{chat.Strong("You have a PR in " + repo)},
			{chat.Link(pr.URL, repo+" #"+strconv.Itoa(pr.Ref.Number)), chat.Text("  " + pr.Title)},
			{chat.Text("Get notifications about your PRs in " + repo + "?")},
		},
		Buttons: offerButtons(pr.Ref.Repository),
	}
}

// offerButtons are the offer's three buttons for a repository.
func offerButtons(repo records.RepositoryID) []chat.Button {
	value := repo.String()
	return []chat.Button{
		{ID: ButtonSubscribe, Label: "Subscribe", Value: value, Primary: true},
		{ID: ButtonCustomize, Label: "Customize…", Value: value},
		{ID: ButtonDecline, Label: "Not this repository", Value: value},
	}
}

// OfferAnswered is what an offer says once it is answered: whether the user
// is now subscribed to the repository, with no buttons.
func OfferAnswered(sub records.Subscription) chat.Message {
	name := displayName(sub.RepositoryName)
	if sub.State == records.SubscriptionSubscribed {
		return chat.NewMessage(chat.Line{chat.Text("Subscribed to " + name + ". Change this on the App Home tab.")})
	}
	return chat.NewMessage(chat.Line{chat.Text("Not subscribed to " + name +
		". Pull Cue won't offer it again. You can subscribe on the App Home tab.")})
}

// OfferRefused is what an offer says when pressing Subscribe was refused:
// why, and the question again with the three buttons, so that the user can
// press Subscribe again once they have dealt with it.
func OfferRefused(name string, repo records.RepositoryID, reason string) chat.Message {
	return chat.Message{
		Lines: []chat.Line{
			{chat.Text(reason)},
			{chat.Text("Get notifications about your PRs in " + displayName(name) + "?")},
		},
		Buttons: offerButtons(repo),
	}
}

// displayName is a repository's stored name, or words for one whose name
// is not known.
func displayName(name string) string {
	if name == "" {
		return "this repository"
	}
	return name
}
