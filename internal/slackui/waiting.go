// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package slackui

import (
	"context"
	"crypto/rand"
	"log/slog"
	"strings"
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
// needs more than three: what is beneath the view or in it is read, and drawn if it
// is beneath, the view is updated, and a direct message is sent.
const drawCallLimit = 2 * time.Second

// firstRetry and maxRetry are the first and the longest wait between tries to
// replace a waiting view that Slack does not know yet. Each wait is twice the one
// before.
const (
	firstRetry = 100 * time.Millisecond
	maxRetry   = 400 * time.Millisecond
)

// openLimit is how long after a command or a button press a view may still open.
// Slack's trigger lasts 3 seconds, which is also how long a command waits for its
// answer.
const openLimit = 2500 * time.Millisecond

// opening is the context for everything a handler does up to opening a view,
// from when the handler starts.
func opening(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, openLimit)
}

// waitingText is the smaller text of every waiting view, before what to do if
// nothing changes. If PullCue is killed while it works, nothing else tells the
// user.
const waitingText = "This usually takes a few seconds. If nothing changes after a minute, close this and "

// WaitingView says in its title what is happening, and in its text what PullCue is
// doing. stuck is what to do if nothing changes, and ends its smaller text.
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

// answerWaiting answers a submission with a waiting view, and returns the
// external ID to draw the result by. The ID is a new one each time, because a form
// that comes back can be submitted again in the same view.
//
// The view's own ID would not do. It is the ID of the form as well, and Slack takes
// an update sent straight after the answer before the answer itself, which then
// covers the result. The external ID is not known to Slack until it has taken the
// answer.
func answerWaiting(s slackapp.Submission, answer func(slackapp.SubmissionReply), title, doing, stuck string) string {
	view := WaitingView(title, doing, stuck)
	view.ExternalID = s.ViewID + "-" + rand.Text()
	answer(slackapp.SubmissionReply{View: &view})
	return view.ExternalID
}

// ResultView says how something ended, in its title first, in the place of the
// waiting view. closing is what its close button says.
func ResultView(title, closing string, blocks ...slack.Block) slack.ModalViewRequest {
	return slack.ModalViewRequest{
		Type:       slack.VTModal,
		Title:      plain(title),
		Close:      plain(closing),
		CallbackID: callbackResult,
		Blocks:     slack.Blocks{BlockSet: blocks},
	}
}

// DoneView is a ResultView, on top of the rule list, for something that was done.
// Its green button closes the list too, because there is usually nothing left to do.
// Slack draws only a submit button in green, so the button is that. With one, Slack
// draws a white Close even in a view that has none, so the white one says where it
// goes.
func DoneView(title string, blocks ...slack.Block) slack.ModalViewRequest {
	v := ResultView(title, backToList, blocks...)
	v.Submit = plain("Close")
	return v
}

// result is how something ended, for draw.
type result struct {
	user chat.User
	// waiting is the external ID of the waiting view, and view what replaces it.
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

// updateWaiting replaces a waiting view, within drawCallLimit. While Slack does
// not know the view, it tries again: Slack may not have taken the answer that
// showed it yet. A view that was closed looks the same, so the last error is then
// that the view is gone.
func (u *UI) updateWaiting(ctx context.Context, externalID string, view slack.ModalViewRequest) error {
	ctx, cancel := context.WithTimeout(ctx, drawCallLimit)
	defer cancel()
	var gone error
	for wait := firstRetry; ; wait = min(2*wait, maxRetry) {
		err := u.views.UpdateExternalView(ctx, externalID, view)
		switch {
		case slackapp.IsViewGone(err):
			gone = err
		case err != nil && gone != nil && ctx.Err() != nil:
			return gone
		default:
			return err
		}
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			return gone
		}
	}
}

// draw replaces the waiting view with a result. If that fails, a user who has to
// be told gets a direct message, which is tried once.
func (u *UI) draw(ctx context.Context, r result) {
	err := u.updateWaiting(ctx, r.waiting, r.view)
	if err == nil {
		u.log.Debug("result drawn", "chat_user", r.user.ID, "callback", r.view.CallbackID, "duration", r.work)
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
	closed, level := slackapp.IsViewGone(err), slog.LevelWarn
	if closed && told != "failed" {
		// The person closed the form, which is not a fault.
		level = slog.LevelInfo
	}
	u.log.Log(ctx, level, "could not show how a form ended", "chat_user", r.user.ID, "callback", r.view.CallbackID, "duration", r.work,
		"view_closed", closed, "direct_message", told, "err", err)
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

// maxAlert is the most characters that an alert block holds, and maxAlerts the
// most blocks that one error takes, so that a form with one under every field keeps
// within the 100 blocks of a view.
const (
	maxAlert  = 200
	maxAlerts = 5
)

// errorAlert shows what went wrong in red, which only an alert block can do: Slack
// marks a field as wrong only in the answer to a submission. A message that is too
// long for one block goes on in another, and is cut short after maxAlerts. blockID is the first one's, and may be
// empty.
func errorAlert(blockID, msg string) []slack.Block {
	var out []slack.Block
	left := []rune(msg)
	for len(left) > maxAlert && len(out) < maxAlerts-1 {
		end := maxAlert
		for i := maxAlert; i > 0; i-- {
			if left[i] == ' ' {
				end = i
				break
			}
		}
		out = append(out, alertBlock(blockID, string(left[:end])))
		blockID = ""
		left = []rune(strings.TrimSpace(string(left[end:])))
	}
	return append(out, alertBlock(blockID, limit(string(left), maxAlert)))
}

func alertBlock(blockID, msg string) slack.Block {
	return slack.NewAlertBlock(plain(msg), slack.AlertBlockOptionLevel(slack.AlertLevelError), slack.AlertBlockOptionBlockID(blockID))
}
