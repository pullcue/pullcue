package slackui

import (
	"context"
	"time"

	"github.com/slack-go/slack"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/slackapp"
)

// A form whose save has to ask GitHub is answered at once with a waiting view,
// which replaces it. Then the work is done, however long it takes, and its
// result is drawn into the same view with views.update, which needs no trigger.

// The callback IDs of a view that says PullCue is working, and of one that says
// how something ended. Neither can be submitted.
const (
	callbackWaiting = "waiting"
	callbackResult  = "result"
)

// drawLimit is how long drawing a result may take. It is apart from the limit of
// the work, so that a result that came late is still drawn.
const drawLimit = 6 * time.Second

// drawCallLimit is how long each step of drawing a result may take. No result
// needs more than three: what is beneath the view or in it is read and drawn, the
// view is updated, and a direct message is sent.
const drawCallLimit = 2 * time.Second

// openLimit is how long after a command or a button press a view may still open.
// Slack's trigger lasts 3 seconds, which is also how long a command waits for its
// answer.
const openLimit = 2500 * time.Millisecond

// opened opens a view with a trigger, with OpenView or PushView, and returns its
// view ID. It gives up when openLimit has passed since start, which is when the
// handler started.
func opened(ctx context.Context, start time.Time, open func(context.Context, string, slack.ModalViewRequest) (string, error),
	trigger string, view slack.ModalViewRequest) (string, error) {
	ctx, cancel := context.WithDeadline(ctx, start.Add(openLimit))
	defer cancel()
	return open(ctx, trigger, view)
}

// waitingText is the smaller text of every waiting view, before what to do if
// nothing changes. If PullCue is killed while it works, nothing else tells the
// user.
const waitingText = "This usually takes a few seconds. If nothing changes after a minute, close this and "

// WaitingView says what PullCue is doing, in the place of a view with the title.
// stuck is what to do if nothing changes, and ends its smaller text.
func WaitingView(title, doing, stuck string) slack.ModalViewRequest {
	return slack.ModalViewRequest{
		Type:       slack.VTModal,
		Title:      plain(title),
		Close:      plain("Close"),
		CallbackID: callbackWaiting,
		Blocks: slack.Blocks{BlockSet: []slack.Block{
			section("", doing),
			slack.NewContextBlock("", plain(waitingText+stuck)),
		}},
	}
}

// ResultView says how something ended, in the place of the waiting view. closing
// is what its close button says.
func ResultView(title, closing string, blocks ...slack.Block) slack.ModalViewRequest {
	return slack.ModalViewRequest{
		Type:       slack.VTModal,
		Title:      plain(title),
		Close:      plain(closing),
		CallbackID: callbackResult,
		Blocks:     slack.Blocks{BlockSet: blocks},
	}
}

// result is how something ended, for draw.
type result struct {
	user chat.User
	// waiting is the view ID of the waiting view, and view what replaces it.
	waiting string
	view    slack.ModalViewRequest
	// work is how long the work took.
	work time.Duration
	// missed is sent to the user as a direct message if the view cannot be
	// drawn, as when they have closed it. It is empty when they need not be told.
	missed chat.Message
}

// drawing is the context to draw a result in. It is not cut short by ctx's
// deadline, which the work may have used up.
func drawing(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), drawLimit)
}

// updateView replaces a view, within drawCallLimit.
func (u *UI) updateView(ctx context.Context, viewID string, view slack.ModalViewRequest) error {
	ctx, cancel := context.WithTimeout(ctx, drawCallLimit)
	defer cancel()
	return u.views.UpdateView(ctx, viewID, view)
}

// draw replaces the waiting view with a result. It tries once. If that fails, a
// user who has to be told gets a direct message, which is also tried once.
func (u *UI) draw(ctx context.Context, r result) {
	err := u.updateView(ctx, r.waiting, r.view)
	if err == nil {
		u.log.Info("result drawn", "chat_user", r.user.ID, "result", r.view.CallbackID, "work", r.work)
		return
	}
	told := "not needed"
	if len(r.missed.AllLines()) > 0 {
		told = "sent"
		ctx, cancel := context.WithTimeout(ctx, drawCallLimit)
		defer cancel()
		if _, err := u.sender.DM(ctx, r.user, r.missed); err != nil {
			told = "failed"
			u.log.Warn("could not send the direct message that says how a form ended", "chat_user", r.user.ID, "err", err)
		}
	}
	u.log.Warn("could not draw a result", "chat_user", r.user.ID, "result", r.view.CallbackID, "work", r.work,
		"view_closed", slackapp.IsViewGone(err), "direct_message", told, "err", err)
}

// notDone is the direct message to someone who closed the waiting view: what was
// not done, why, and how to try again.
func notDone(what chat.Line, why []string, again string) chat.Message {
	lines := []chat.Line{what}
	for _, w := range why {
		lines = append(lines, chat.Line{chat.Text(w)})
	}
	return chat.NewMessage(append(lines, chat.Line{chat.Text(again)})...)
}

// maxFieldMessage is the most characters of a message shown under a field, which
// is what a text in a context block holds.
const maxFieldMessage = 3000

// fieldMessage is a refusal's message, to go under the field it is about.
func fieldMessage(msg string) slack.Block {
	return slack.NewContextBlock("", plain(limit(msg, maxFieldMessage)))
}
