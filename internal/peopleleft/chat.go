package peopleleft

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/records"
)

const (
	// askEvery is the time between two questions to the chat platform. Slack
	// takes about 100 of them a minute.
	askEvery = time.Second
	// limitedTries is how often the platform is asked about one user while it
	// answers that it was asked too often.
	limitedTries = 3
	// limitedWait is the wait after such an answer that does not say how long.
	limitedWait = time.Minute
	// removeLimit is how long removing what is stored about one user may take.
	removeLimit = 30 * time.Second
)

// CheckChat runs the chat platform's half of the check if it is due, whichever copy
// of PullCue ran it last. One that fails is still due. It asks one question a
// second, so for a large deployment it takes many minutes.
func (r *Runner) CheckChat(ctx context.Context) error {
	return r.ifDue(ctx, func(c records.PeopleCheck) time.Time { return c.ChatFinishedAt }, r.checkChat)
}

// checkChat asks the chat platform about each user that is stored, and removes what
// is stored about those whose account it says was deactivated. No other answer
// removes anyone. If the platform cannot be asked, the half stops, and those
// already removed stay so.
func (r *Runner) checkChat(ctx context.Context) error {
	users, err := r.chatUsers(ctx)
	if err != nil {
		return err
	}
	var left, links, pings, unanswered, failed int
	for i, u := range users {
		if i > 0 {
			if err := r.pause(ctx, askEvery); err != nil {
				return err
			}
		}
		a, known, err := r.account(ctx, u)
		switch {
		case err != nil:
			return fmt.Errorf("asking about the user %s: %w", u.ID, err)
		case !known:
			unanswered++
			continue
		case !a.Deactivated:
			continue
		}
		left++
		l, p, err := r.remove(ctx, u.ID, a.Handle)
		links, pings = links+l, pings+p
		if err == nil {
			continue
		}
		if ctx.Err() != nil {
			return err
		}
		failed++
		r.log.Warn("could not remove everything stored about a deactivated chat user", "chat_user", u.ID, "err", err)
	}
	if failed > 0 {
		return fmt.Errorf("not everything stored about %d of the %d users who have left could be removed", failed, left)
	}
	if err := r.update(ctx, func(c *records.PeopleCheck) { c.ChatFinishedAt = r.now() }); err != nil {
		return fmt.Errorf("recording that the check finished: %w", err)
	}
	r.log.Info("people who have left "+r.platform+" checked", "checked", len(users), "left", left,
		"links_removed", links, "pings_removed", pings, "not_answered_for", unanswered)
	return nil
}

// remove is ChatUserLeft for the check. Once begun it is not cut short when PullCue
// stops, as the event is not. If the write of a rule were cut off, the ping could be
// gone with no attempt at a note in the channel.
func (r *Runner) remove(ctx context.Context, userID, handle string) (links, pings int, err error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), removeLimit)
	defer cancel()
	return r.ChatUserLeft(ctx, userID, handle)
}

// ChatUserLeft removes what is stored about a chat user whose account was
// deactivated: their links, and the ping of every rule that pings them. links and
// pings are how many. What they have chosen stays, because it belongs to their
// GitHub account. If alerts go to them, that is logged, since only whoever runs
// PullCue can change it. handle is the platform's name for them.
//
// The user is given by the ID alone, as the platform is asked about one, and is
// removed whatever tenant a record has beside it. Each part is tried even if the
// other fails. A link or a ping that is left is what makes the next check ask about
// the user again, so nothing has to be remembered.
func (r *Runner) ChatUserLeft(ctx context.Context, userID, handle string) (links, pings int, err error) {
	if userID == r.alertsTo.ID {
		r.log.Warn("the "+r.platform+" user that PULLCUE_ALERTS_TO names has been deactivated, so alerts reach nobody",
			"name", handle, "chat_user", userID)
	}
	links, linksErr := r.linker.UserDeactivated(ctx, userID)
	pings, pingsErr := r.rules.RemovePings(ctx, userID)
	return links, pings, errors.Join(linksErr, pingsErr)
}

// chatUsers returns the users that a link or a rule's ping names, and the one that
// alerts go to, in order of ID. A user ID is there once, whatever tenants it is
// stored with.
func (r *Runner) chatUsers(ctx context.Context) ([]chat.User, error) {
	links, err := r.db.Links(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing the links: %w", err)
	}
	rules, err := r.db.Rules(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing the rules: %w", err)
	}
	users := []chat.User{r.alertsTo}
	for _, l := range links {
		users = append(users, l.Chat)
	}
	for _, rule := range rules {
		users = append(users, rule.Ping.User)
	}
	users = slices.DeleteFunc(users, func(u chat.User) bool { return u.ID == "" })
	slices.SortFunc(users, func(a, b chat.User) int { return cmp.Compare(a.ID, b.ID) })
	return slices.CompactFunc(users, func(a, b chat.User) bool { return a.ID == b.ID }), nil
}

// account asks the chat platform about a user. If it answers that it was asked too
// often, it is asked again after the wait it wants, and the third such answer in a
// row is an error.
func (r *Runner) account(ctx context.Context, u chat.User) (a chat.Account, known bool, err error) {
	for try := 1; ; try++ {
		a, known, err = r.chat.Account(ctx, u)
		wait, limited := chat.IsRateLimited(err)
		if !limited || try == limitedTries {
			return a, known, err
		}
		if err := r.pause(ctx, cmp.Or(wait, limitedWait)); err != nil {
			return chat.Account{}, false, err
		}
	}
}
