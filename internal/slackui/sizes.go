package slackui

import (
	"context"

	"github.com/slack-go/slack"

	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/slackapp"
)

// actionSizes is the rule form's button that shows the card sizes, and callbackSizes
// the view that it opens.
const (
	actionSizes   = "card_sizes"
	callbackSizes = "card_sizes"
)

// cardPictures is where Slack loads the pictures of the cards from. They are the ones
// of the user guide, which are in docs/usage/slack/images.
const cardPictures = usageGuide + "images/"

// cardSizes are what the view says about each card style, and its picture.
var cardSizes = map[records.CardStyle]struct{ says, picture, alt string }{
	records.CardLarge: {"It shows the whole description.", "card-large@3x.png",
		"A post with a large card: the title, the repository, the team, all of the description, the author and the labels"},
	records.CardMedium: {"It shows the first two lines of the description.", "card-medium@3x.png",
		"A post with a medium card: the title, the repository, the team, two lines of the description, the author and the labels"},
	records.CardSmall: {"It shows only the title, the repository and the team. Click the card to see the rest.", "card-small@3x.png",
		"A post with a small card: the title, the repository and the team"},
}

// CardSizesView shows the same pull request as a card of each size.
func CardSizesView() slack.ModalViewRequest {
	var blocks []slack.Block
	for _, c := range records.CardStyles {
		size := cardSizes[c]
		blocks = append(blocks, mrkdwnSection(bold(cardNames[c])+"\n"+size.says),
			slack.NewImageBlock(cardPictures+size.picture, size.alt, "", nil))
	}
	return slack.ModalViewRequest{
		Type:       slack.VTModal,
		Title:      plain("Card sizes"),
		Close:      plain("Back to the form"),
		CallbackID: callbackSizes,
		Blocks:     slack.Blocks{BlockSet: blocks},
	}
}

// showCardSizes puts the card sizes on top of the form, which keeps what was typed.
func (u *UI) showCardSizes(ctx context.Context, a slackapp.Action) {
	ctx, cancel := opening(ctx)
	defer cancel()
	if _, err := u.views.PushView(ctx, a.Trigger, CardSizesView()); err != nil {
		u.log.Error("could not show the card sizes", "chat_user", a.User.ID, "err", err)
	}
}
