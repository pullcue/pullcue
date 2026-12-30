// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

// Package peopleleft looks once a day for people who have left, and removes what
// is stored about them. The webhooks and the chat platform's events do the same
// sooner. The check is for those that PullCue missed.
//
// The check has two halves, one for GitHub and one for the chat platform. Each has
// a time of its own in the record, so neither depends on the other.
package peopleleft

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
)

const (
	// Interval is how often PullCue looks whether each half of the check is due.
	Interval = time.Hour
	// Period is how long after it last finished a half is due again.
	Period = 24 * time.Hour
	// AwayLimit is how long nobody is removed after an organisation is first
	// seen to have no installation or a suspended one, in case the GitHub App is
	// put back.
	AwayLimit = 7 * 24 * time.Hour
)

// GitHub is what the check asks GitHub.
type GitHub interface {
	// Installations lists the installations of the app that PullCue serves.
	Installations(ctx context.Context) ([]githubapp.Installation, error)
	// Members lists the members of an organisation. It may leave some out.
	Members(ctx context.Context, installation int64, org string) ([]githubapp.Account, error)
	// UserByID reads an account by its ID. ok is false if GitHub gives none.
	UserByID(ctx context.Context, installation, id int64) (account githubapp.Account, ok bool, err error)
	// InternalRepository gives one internal repository that an installation covers.
	// ok is false if there is none.
	InternalRepository(ctx context.Context, installation int64) (repo githubapp.Repository, ok bool, err error)
}

// Chat is what the check asks the chat platform.
type Chat interface {
	// Account gives what the platform says of a user's account. known is false if
	// the platform answers that it has no such user to show.
	Account(ctx context.Context, u chat.User) (a chat.Account, known bool, err error)
	// Workspaces gives the platform's name for each workspace that PullCue is in,
	// for UserGroups.
	Workspaces(ctx context.Context) ([]string, error)
	// UserGroups lists the user groups of a workspace, the disabled ones too.
	UserGroups(ctx context.Context, workspace string) ([]chat.UserGroup, error)
}

// Rules removes pings from the channel rules. rules.Service is one.
type Rules interface {
	// RemovePings takes the ping off every rule that pings the user, and tells the
	// rule's channel. removed is how many there were.
	RemovePings(ctx context.Context, userID string) (removed int, err error)
	// RemoveGroupPings does the same for a user group.
	RemoveGroupPings(ctx context.Context, g chat.UserGroup) (removed int, err error)
}

// Linker removes what is stored about one person. linking.Linker is one.
type Linker interface {
	// UserDeactivated removes every link of a chat user. removed is how many there
	// were.
	UserDeactivated(ctx context.Context, userID string) (removed int, err error)
	// RemoveUnlessMember removes a GitHub account's link and settings, unless
	// GitHub says that it is a member of an organisation of the installations, or
	// can read their internal repositories as a member of the same enterprise.
	// internal gives one of those, and may give the same one for each person.
	RemoveUnlessMember(ctx context.Context, id records.GitHubUserID, login string,
		installations func(context.Context) ([]githubapp.Installation, error),
		internal func(ctx context.Context, installation int64) (githubapp.Repository, bool, error)) (removed bool, err error)
}

// Runner runs the check. It keeps nothing between runs: what it must remember is
// in the store, where the copies of PullCue share it.
type Runner struct {
	db       *records.DB
	github   GitHub
	linker   Linker
	chat     Chat
	rules    Rules
	alertsTo chat.User
	platform string
	now      func() time.Time
	pause    func(context.Context, time.Duration) error
	log      *slog.Logger
}

// Deps is what a Runner is built from.
type Deps struct {
	Records *records.DB
	GitHub  GitHub
	Linker  Linker
	Chat    Chat
	Rules   Rules
	// AlertsTo is the chat user that alerts go to, or zero if they go to a channel
	// or are off.
	AlertsTo chat.User
	// Platform is the chat platform's name, for the log.
	Platform string
	Now      func() time.Time
	// Pause waits for a time, or until ctx is done, which is an error. Nil waits for
	// real.
	Pause func(ctx context.Context, d time.Duration) error
	Log   *slog.Logger
}

// NewRunner returns a Runner.
func NewRunner(d Deps) *Runner {
	if d.Pause == nil {
		d.Pause = pause
	}
	return &Runner{db: d.Records, github: d.GitHub, linker: d.Linker, chat: d.Chat, rules: d.Rules, alertsTo: d.AlertsTo,
		platform: d.Platform, now: d.Now, pause: d.Pause, log: d.Log}
}

// pause waits for a time, or until ctx is done, and then returns its error.
func pause(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// CheckGitHub runs the GitHub half of the check if it is due, whichever copy of
// PullCue ran it last. One that fails is still due.
func (r *Runner) CheckGitHub(ctx context.Context) error {
	return r.ifDue(ctx, func(c records.PeopleCheck) time.Time { return c.GitHubFinishedAt }, r.checkGitHub)
}

// ifDue runs a half of the check, unless it last finished less than Period ago.
func (r *Runner) ifDue(ctx context.Context, finished func(records.PeopleCheck) time.Time, half func(context.Context) error) error {
	c, err := r.db.PeopleCheck(ctx)
	if err != nil {
		return fmt.Errorf("reading when the check last finished: %w", err)
	}
	if r.now().Sub(finished(c)) < Period {
		return nil
	}
	return half(ctx)
}

// update changes the record of the check. change is given the record as it is, and
// is called again if another writer was first.
func (r *Runner) update(ctx context.Context, change func(*records.PeopleCheck)) error {
	for {
		c, err := r.db.PeopleCheck(ctx)
		if err != nil {
			return err
		}
		change(&c)
		if _, err := r.db.SavePeopleCheck(ctx, c); !errors.Is(err, records.ErrConflict) {
			return err
		}
	}
}

// githubFinished records that the GitHub half has finished.
func (r *Runner) githubFinished(ctx context.Context) error {
	return r.update(ctx, func(c *records.PeopleCheck) { c.GitHubFinishedAt = r.now() })
}

// checkGitHub removes what is stored about everyone who is a member of no
// organisation with an installation, and who cannot read the internal repositories
// that the installations cover as a member of the same enterprise. The lists of
// members only find whom to ask about: someone is removed because of GitHub's answer
// about them alone.
//
// Without an organisation to ask, everyone would seem to have left, so nothing is
// checked, and no time is recorded.
func (r *Runner) checkGitHub(ctx context.Context) error {
	insts, err := r.github.Installations(ctx)
	if err != nil {
		return fmt.Errorf("listing the installations: %w", err)
	}
	active := slices.DeleteFunc(slices.Clone(insts), githubapp.Installation.Suspended)
	if len(active) == 0 {
		return nil
	}
	orgs := slices.DeleteFunc(slices.Clone(insts), func(inst githubapp.Installation) bool { return inst.Account.Type != "Organization" })
	// Membership cannot be checked on a personal account, so with one everyone is
	// kept. The organisations are recorded all the same, for when it has gone.
	personal := len(orgs) < len(insts)

	var waiting []records.CheckedOrganization
	err = r.update(ctx, func(c *records.PeopleCheck) {
		now := r.now()
		if waiting = settle(c, orgs, now); personal || len(waiting) > 0 {
			c.GitHubFinishedAt = now
		}
	})
	if err != nil {
		return fmt.Errorf("recording the organisations: %w", err)
	}
	if personal {
		return nil
	}
	if len(waiting) > 0 {
		last := slices.MaxFunc(waiting, func(a, b records.CheckedOrganization) int { return a.AwaySince.Compare(b.AwaySince) })
		r.log.Warn("nobody who has left GitHub is removed, because the GitHub App was uninstalled or suspended in an organisation",
			"organisation_names", r.names(ctx, waiting, insts, active[0].ID), "removals_from", last.AwaySince.Add(AwayLimit).UTC().Format(time.DateOnly))
		return nil
	}

	members := make(map[records.GitHubUserID]bool)
	for _, inst := range active {
		list, err := r.github.Members(ctx, inst.ID, inst.Account.Login)
		if err != nil {
			return fmt.Errorf("listing the members of %s: %w", inst.Account.Login, err)
		}
		for _, m := range list {
			members[records.GitHubUserID(m.ID)] = true
		}
	}
	stored, err := r.stored(ctx)
	if err != nil {
		return err
	}
	missing := slices.DeleteFunc(slices.Clone(stored), func(a records.Account) bool { return members[a.ID] })
	left, err := r.ask(ctx, missing, insts, active)
	if err != nil {
		return err
	}
	if err := r.githubFinished(ctx); err != nil {
		return fmt.Errorf("recording that the check finished: %w", err)
	}
	r.log.Info("checked for people who have left GitHub", "organisations", len(active), "members", len(members),
		"checked", len(stored), "asked", len(missing), "left", left)
	return nil
}

// settle compares the organisations in the record with the installations on
// organisations, orgs, and changes the record to match. waiting are those that are
// away, because they have no installation or a suspended one, and that nobody may
// be removed because of. Each is waited for until AwayLimit has passed since it was
// first seen to be away, and is then left out of the record.
//
// A suspended organisation that is not in the record is one that was left out,
// unless there was no record or it was suspended within AwayLimit.
func settle(c *records.PeopleCheck, orgs []githubapp.Installation, now time.Time) (waiting []records.CheckedOrganization) {
	known := make(map[records.GitHubUserID]records.CheckedOrganization)
	for _, o := range c.Organizations {
		if o.AwaySince.IsZero() {
			o.AwaySince = now
		}
		known[o.ID] = o
	}
	for _, inst := range orgs {
		id := records.GitHubUserID(inst.Account.ID)
		o, found := known[id]
		switch {
		case !inst.Suspended():
			o = records.CheckedOrganization{ID: id}
		case found && inst.SuspendedAt.After(o.AwaySince):
			// It was back since it was last seen to be away.
			o.AwaySince = inst.SuspendedAt
		case found:
		case len(c.Organizations) == 0 || now.Sub(inst.SuspendedAt) < AwayLimit:
			o = records.CheckedOrganization{ID: id, AwaySince: now}
		default:
			continue
		}
		known[id] = o
	}
	c.Organizations = nil
	for _, id := range slices.Sorted(maps.Keys(known)) {
		o := known[id]
		if !o.AwaySince.IsZero() {
			if now.Sub(o.AwaySince) >= AwayLimit {
				continue
			}
			waiting = append(waiting, o)
		}
		c.Organizations = append(c.Organizations, o)
	}
	return waiting
}

// names are the logins of organisations, for the log. One that has no installation
// is read as the installation given, and is named by its ID if that fails.
func (r *Runner) names(ctx context.Context, orgs []records.CheckedOrganization, insts []githubapp.Installation, as int64) []string {
	out := make([]string, 0, len(orgs))
	for _, o := range orgs {
		i := slices.IndexFunc(insts, func(inst githubapp.Installation) bool { return inst.Account.ID == int64(o.ID) })
		if i >= 0 {
			out = append(out, insts[i].Account.Login)
			continue
		}
		name := o.ID.String()
		if a, ok, err := r.github.UserByID(ctx, as, int64(o.ID)); err == nil && ok {
			name = a.Login
		}
		out = append(out, name)
	}
	return out
}

// stored returns the GitHub accounts that have a link or settings, in order of ID.
// The login is the link's if there is one, because that is kept up to date. It is
// empty if neither record gives one.
func (r *Runner) stored(ctx context.Context) ([]records.Account, error) {
	accounts, err := r.db.AccountsWithSettings(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing the people with settings: %w", err)
	}
	links, err := r.db.Links(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing the links: %w", err)
	}
	for _, l := range links {
		i, found := slices.BinarySearchFunc(accounts, l.GitHubUserID, func(a records.Account, id records.GitHubUserID) int { return cmp.Compare(a.ID, id) })
		switch {
		case !found:
			accounts = slices.Insert(accounts, i, records.Account{ID: l.GitHubUserID, Login: l.GitHubLogin})
		case l.GitHubLogin != "":
			accounts[i].Login = l.GitHubLogin
		}
	}
	return accounts, nil
}

// errChanged means that the installations are not those the check started with.
var errChanged = errors.New("the installations of the GitHub App changed during the check")

// ask asks GitHub about each person, and removes what is stored about those who
// have left, as checkGitHub says. left is how many. One that fails does not stop the
// others, unless they would fail too.
//
// The installations are read again for each person, before the questions and before
// anything is removed. If the GitHub App was uninstalled from an organisation
// meanwhile, its members would otherwise be removed without the wait that settle
// keeps.
func (r *Runner) ask(ctx context.Context, people []records.Account, insts, active []githubapp.Installation) (left int, err error) {
	unchanged := func(ctx context.Context) ([]githubapp.Installation, error) {
		again, err := r.github.Installations(ctx)
		if err != nil {
			return nil, fmt.Errorf("listing the installations: %w", err)
		}
		if !githubapp.SameInstallations(insts, again) {
			return nil, errChanged
		}
		return active, nil
	}
	// The people who are elsewhere in the enterprise are asked about every day, and
	// finding an internal repository can take many pages, so it is found once.
	type found struct {
		repo githubapp.Repository
		ok   bool
	}
	known := make(map[int64]found)
	internal := func(ctx context.Context, installation int64) (githubapp.Repository, bool, error) {
		f, have := known[installation]
		if !have {
			var err error
			if f.repo, f.ok, err = r.github.InternalRepository(ctx, installation); err != nil {
				return githubapp.Repository{}, false, err
			}
			known[installation] = f
		}
		return f.repo, f.ok, nil
	}
	failed := 0
	for _, p := range people {
		removed, err := r.linker.RemoveUnlessMember(ctx, p.ID, p.Login, unchanged, internal)
		if removed {
			left++
		}
		if err == nil {
			continue
		}
		if ctx.Err() != nil || githubapp.IsRateLimited(err) || errors.Is(err, errChanged) {
			return left, err
		}
		failed++
		r.log.Warn("could not check whether a person has left GitHub", "github_user_id", p.ID, "github_login", p.Login, "err", err)
	}
	if failed > 0 {
		return left, fmt.Errorf("%d of the %d people who are not in the lists of members could not be checked", failed, len(people))
	}
	return left, nil
}
