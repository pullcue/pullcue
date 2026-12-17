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
	value := pr.Ref.Repository.String()
	return chat.Message{
		Lines: []chat.Line{
			{chat.Strong("You have a PR in " + repo)},
			{chat.Link(pr.URL, repo+" #"+strconv.Itoa(pr.Ref.Number)), chat.Text("  " + pr.Title)},
			{chat.Text("Get notifications about your PRs in " + repo + "?")},
		},
		Buttons: []chat.Button{
			{ID: ButtonSubscribe, Label: "Subscribe", Value: value, Primary: true},
			{ID: ButtonCustomize, Label: "Customize…", Value: value},
			{ID: ButtonDecline, Label: "Not this repository", Value: value},
		},
	}
}
