// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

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
	// groupsEvery is the time between two questions about user groups. Slack takes
	// about 20 of them a minute.
	groupsEvery = 3 * time.Second
	// limitedTries is how often the platform is asked about one user while it
	// answers that it was asked too often.
	limitedTries = 3
	// limitedWait is the wait after such an answer that does not say how long.
	limitedWait = time.Minute
	// removeLimit is how long removing what is stored about one user or group may
	// take.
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
// already removed stay so. Then it does the same for the user groups that rules
// ping.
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
	groupPings, err := r.checkGroups(ctx)
	pings += groupPings
	if err != nil {
		return err
	}
	if failed > 0 {
		return fmt.Errorf("not everything stored about %d of the %d users who have left could be removed", failed, left)
	}
	if err := r.update(ctx, func(c *records.PeopleCheck) { c.ChatFinishedAt = r.now() }); err != nil {
		return fmt.Errorf("recording that the check finished: %w", err)
	}
	r.log.Info("checked for people who have left "+r.platform, "checked", len(users), "left", left,
		"links_removed", links, "pings_removed", pings, "not_answered_for", unanswered)
	return nil
}

// checkGroups removes the ping of each user group that the platform lists as
// disabled, and returns how many there were. No other answer removes one, nor does
// a group that is in no list.
//
// Workspaces or groups that cannot be listed are logged, and are asked about again
// the next day. The half does not fail because of them: the platform has just
// answered about the users, if there are any, so such a failure is likely to last,
// as one for want of a permission does, and the half would ask about everyone again
// each hour.
func (r *Runner) checkGroups(ctx context.Context) (pings int, err error) {
	pinged, err := r.pingedGroups(ctx)
	if err != nil || len(pinged) == 0 {
		return 0, err
	}
	workspaces, err := r.chat.Workspaces(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return 0, err
		}
		r.log.Warn("could not list the workspaces to check the user groups that rules ping", "err", err)
		return 0, nil
	}
	failed := 0
	for i, w := range workspaces {
		if i > 0 {
			if err := r.pause(ctx, groupsEvery); err != nil {
				return pings, err
			}
		}
		var groups []chat.UserGroup
		err := r.patiently(ctx, func() (err error) {
			groups, err = r.chat.UserGroups(ctx, w)
			return err
		})
		if err != nil {
			if ctx.Err() != nil {
				return pings, err
			}
			r.log.Warn("could not check the user groups that rules ping", "workspace", w, "err", err)
			if chat.LacksAccess(err) {
				// No other workspace would answer either.
				break
			}
			continue
		}
		for _, g := range groups {
			if !g.Disabled || !pinged[g.Group] {
				continue
			}
			// A channel takes one note a second.
			if err := r.pause(ctx, askEvery); err != nil {
				return pings, err
			}
			n, err := r.removeGroup(ctx, g)
			pings += n
			if err != nil {
				failed++
				r.log.Warn("could not remove every ping of a disabled user group", "user_group", g.Group.ID, "err", err)
			}
		}
	}
	if failed > 0 {
		return pings, fmt.Errorf("not every ping of %d disabled user groups could be removed", failed)
	}
	return pings, nil
}

// removeGroup removes the pings of a group. Like remove, it is not cut short.
func (r *Runner) removeGroup(ctx context.Context, g chat.UserGroup) (pings int, err error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), removeLimit)
	defer cancel()
	return r.rules.RemoveGroupPings(ctx, g)
}

// pingedGroups returns the user groups that a rule pings.
func (r *Runner) pingedGroups(ctx context.Context) (map[chat.Group]bool, error) {
	rules, err := r.db.Rules(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing the rules: %w", err)
	}
	pinged := make(map[chat.Group]bool)
	for _, rule := range rules {
		if rule.Ping.Group.ID != "" {
			pinged[rule.Ping.Group] = true
		}
	}
	return pinged, nil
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

// account asks the chat platform about a user.
func (r *Runner) account(ctx context.Context, u chat.User) (a chat.Account, known bool, err error) {
	err = r.patiently(ctx, func() (err error) {
		a, known, err = r.chat.Account(ctx, u)
		return err
	})
	return a, known, err
}

// patiently asks the chat platform one thing. If it answers that it was asked too
// often, it is asked again after the wait it wants, and the third such answer in a
// row is an error.
func (r *Runner) patiently(ctx context.Context, ask func() error) error {
	for try := 1; ; try++ {
		err := ask()
		wait, limited := chat.IsRateLimited(err)
		if !limited || try == limitedTries {
			return err
		}
		if err := r.pause(ctx, cmp.Or(wait, limitedWait)); err != nil {
			return err
		}
	}
}
