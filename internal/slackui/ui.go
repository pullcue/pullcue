// Package slackui is Slack's own screens: the /pullcue command, its help, the
// rule list and form, the App Home tab, the subscription form and the offer's
// buttons. It turns what arrives on the socket into calls to the services,
// and their answers into what Slack shows.
package slackui

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/linking"
	"github.com/pullcue/pullcue/internal/peopleleft"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/rules"
	"github.com/pullcue/pullcue/internal/settings"
	"github.com/pullcue/pullcue/internal/slackapp"
)

// UI is the handler for slackapp.Socket.
type UI struct {
	linker   *linking.Linker
	db       *records.DB
	rules    *rules.Service
	settings *settings.Service
	delivery records.DeliveryName
	left     *peopleleft.Runner
	views    Views
	sender   chat.Sender
	log      *slog.Logger
	// command is the slash command, as the replies name it.
	command string
	// githubWeb is the GitHub site the rule views link to.
	githubWeb string
}

// Deps is what a UI is built from.
type Deps struct {
	Linker  *linking.Linker
	Records *records.DB
	Rules   *rules.Service
	// Settings reads and changes what people have chosen, and Delivery is what
	// it calls Slack.
	Settings *settings.Service
	Delivery records.DeliveryName
	// PeopleLeft removes what is stored about a user who was deactivated.
	PeopleLeft *peopleleft.Runner
	Views      Views
	// Sender sends the direct message that says a form failed, to someone who
	// closed it before it did.
	Sender chat.Sender
	Log    *slog.Logger
	// GitHubWeb is the GitHub site users visit, with no trailing slash.
	GitHubWeb string
}

// New returns a UI.
func New(d Deps) *UI {
	return &UI{linker: d.Linker, db: d.Records, rules: d.Rules, settings: d.Settings, delivery: d.Delivery, left: d.PeopleLeft, views: d.Views, sender: d.Sender, log: d.Log,
		command: slackapp.CurrentSpec().Command, githubWeb: d.GitHubWeb}
}

var _ slackapp.Handler = (*UI)(nil)

// Command routes a slash command by the first word of its text, ignoring
// case and anything after it. Any other word, or none, opens the help. The text
// itself is never logged.
func (u *UI) Command(ctx context.Context, c slackapp.Command, answer func(chat.Message)) {
	word := ""
	if f := strings.Fields(c.Text); len(f) > 0 {
		word = strings.ToLower(f[0])
	}
	switch word {
	case "connect":
		answer(u.connect(ctx, c.User))
	case "disconnect":
		answer(u.disconnect(ctx, c.User))
	case "list":
		answer(u.listRules(ctx, c))
	case "add":
		u.addRule(ctx, c, answer)
	default:
		u.openHelp(ctx, c, answer)
	}
}

// help lists the command's four words, for when the help cannot be opened as a
// popup.
func (u *UI) help() chat.Message {
	return chat.NewMessage(
		chat.Line{chat.Text("PullCue tells you in Slack when a pull request needs your attention. Commands:")},
		chat.Line{chat.Text(u.command + " connect: link your GitHub account")},
		chat.Line{chat.Text(u.command + " disconnect: remove your links to GitHub")},
		chat.Line{chat.Text(u.command + " list: show this channel's notifications")},
		chat.Line{chat.Text(u.command + " add: add a notification to this channel")},
	)
}

// notFoundHint goes beside every link that starts linking. GitHub lets only the
// members of the organisation that owns the GitHub App authorise it, and shows
// anyone else a 404 page that does not mention PullCue.
const notFoundHint = "If GitHub says the page is not found, you may be signed in to the wrong GitHub account, " +
	"or not be a member of the organisation."

// connect replies with a link that starts linking. If the user already has
// links, it names them first.
func (u *UI) connect(ctx context.Context, user chat.User) chat.Message {
	links, err := u.db.LinksFor(ctx, user)
	if err != nil {
		u.log.Error("could not read a chat user's links", "chat_user", user.ID, "err", err)
		return failed()
	}
	link, err := u.linker.Begin(user)
	if err != nil {
		u.log.Error("could not start linking", "chat_user", user.ID, "err", err)
		return failed()
	}
	expiry := fmt.Sprintf("It works once and expires in %d minutes.", int(linking.Expiry.Minutes()))
	if len(links) == 0 {
		return chat.NewMessage(
			chat.Line{chat.Text("To link your GitHub account to PullCue, open this link and authorise on GitHub: "),
				chat.Link(link, "Connect GitHub")},
			chat.Line{chat.Text(expiry)},
			chat.Line{chat.Text(notFoundHint)},
		)
	}
	logins := make([]string, len(links))
	for i, l := range links {
		logins[i] = l.GitHubLogin
	}
	return chat.NewMessage(
		chat.Line{chat.Text("Your Slack account is already linked to GitHub " + named(logins) + ".")},
		chat.Line{chat.Text("To link another GitHub account, open this link and authorise on GitHub as that account: "),
			chat.Link(link, "Connect GitHub")},
		chat.Line{chat.Text(expiry)},
		chat.Line{chat.Text(notFoundHint)},
	)
}

// disconnect removes the user's links and names them.
func (u *UI) disconnect(ctx context.Context, user chat.User) chat.Message {
	logins, err := u.removeLinks(ctx, user)
	if err != nil {
		return failed()
	}
	if len(logins) == 0 {
		return text("Your Slack account is not linked to any GitHub account. Run " + u.command + " connect to link one.")
	}
	return text("Your Slack account is no longer linked to GitHub " + named(logins) +
		". Run " + u.command + " connect to link again.")
}

// removeLinks removes the user's links and returns their logins. It logs what it
// did.
func (u *UI) removeLinks(ctx context.Context, user chat.User) ([]string, error) {
	logins, err := u.linker.Disconnect(ctx, user)
	if len(logins) > 0 {
		u.log.Info("links removed by the chat user", "chat_user", user.ID, "github_logins", logins)
	}
	if err != nil {
		u.log.Error("could not remove a chat user's links", "chat_user", user.ID, "err", err)
	}
	return logins, err
}

// Submission handles a submitted rule form, a confirmed delete, or a submitted
// subscription form or form of an account's defaults. Any other form is closed.
func (u *UI) Submission(ctx context.Context, s slackapp.Submission, answer func(slackapp.SubmissionReply)) {
	switch s.CallbackID {
	case callbackForm:
		u.submitRule(ctx, s, answer)
	case callbackDelete:
		u.submitDelete(ctx, s, answer)
	case callbackSubscription:
		u.submitSubscription(ctx, s, answer)
	case callbackDefaults:
		u.submitDefaults(ctx, s, answer)
	case callbackList, callbackResult:
		// Their green Close button.
		answer(slackapp.SubmissionReply{CloseAll: true})
	default:
		answer(slackapp.SubmissionReply{})
	}
}

// UserChanged removes what is stored about a user whose account was deactivated.
// Any other change is ignored. What cannot be removed waits for the daily check.
func (u *UI) UserChanged(ctx context.Context, c slackapp.UserChange) {
	if !c.Deactivated {
		return
	}
	if _, _, err := u.left.ChatUserLeft(ctx, c.User.ID, c.Handle); err != nil {
		u.log.Error("could not remove everything stored about a deactivated chat user", "chat_user", c.User.ID, "err", err)
	}
}

// text is a message of one line of plain text.
func text(s string) chat.Message { return chat.NewMessage(chat.Line{chat.Text(s)}) }

// failed is the reply when something went wrong that trying again may fix.
func failed() chat.Message { return text("Something went wrong. Try again in a minute.") }

// named lists GitHub logins: @a, @a and @b, or @a, @b and @c.
func named(logins []string) string {
	at := make([]string, len(logins))
	for i, l := range logins {
		at[i] = "@" + l
	}
	return joined(at)
}

// joined lists one item or more: a, a and b, or a, b and c.
func joined(items []string) string {
	last := len(items) - 1
	if last == 0 {
		return items[0]
	}
	return strings.Join(items[:last], ", ") + " and " + items[last]
}
