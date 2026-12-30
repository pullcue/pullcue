// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

// Package linking links a GitHub account to a chat user, and removes links.
package linking

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/pullcue/pullcue/internal/access"
	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/signed"
)

// NotFoundHint goes beside every link that starts linking, and on the page it
// opens. GitHub lets only the members of the organisation that owns the GitHub
// App authorise it, and shows anyone else a 404 page that does not mention
// PullCue.
const NotFoundHint = "If GitHub says the page is not found, you may be signed in to the wrong GitHub account, " +
	"or not be a member of the organisation."

// Expiry is how long a link from Begin works, and so how long the user has to
// authorise and confirm.
const Expiry = 10 * time.Minute

// checkTimeout is how long the check of a newly linked account may take. It leaves
// time for the DM after it.
const checkTimeout = 30 * time.Second

// signerLabel separates the key linking signs with from any other key derived
// from the same secret.
const signerLabel = "pullcue linking signer v1"

// The kinds of value linking signs. They differ so that a state cannot be
// posted as a confirmation.
const (
	// KindState is the state carried through GitHub's authorisation page.
	KindState signed.Kind = "state"
	// KindConfirm is the value the confirmation page's form posts.
	KindConfirm signed.Kind = "confirm"
)

// NewSigner returns the signer a Linker is given. Its key is derived from the
// GitHub App's client secret, so a new secret ends every link in progress.
func NewSigner(clientSecret string) (*signed.Signer, error) {
	return signed.NewSigner(clientSecret, signerLabel)
}

// OAuth is what the linker needs of GitHub's OAuth flow. githubapp.OAuth is
// one.
type OAuth interface {
	// AuthorizeURL is GitHub's page where the user authorises the app.
	AuthorizeURL(state string) string
	// Exchange turns a code into the GitHub account that authorised.
	Exchange(ctx context.Context, code string) (githubapp.Account, error)
}

// GitHub is what the linker asks GitHub as the app's installations, for the
// wrong-account warning and when a member leaves an organisation.
type GitHub interface {
	githubapp.PeopleGitHub
	// Installations lists the installations of the app that PullCue serves.
	Installations(ctx context.Context) ([]githubapp.Installation, error)
	// Repositories lists the repositories an installation covers.
	Repositories(ctx context.Context, installation int64) ([]githubapp.Repository, error)
	// InternalRepository gives one internal repository that an installation
	// covers. ok is false if there is none.
	InternalRepository(ctx context.Context, installation int64) (repo githubapp.Repository, ok bool, err error)
	// RepositoryByID reads a repository as an installation. ok is false if it is
	// not found.
	RepositoryByID(ctx context.Context, installation, id int64) (repo githubapp.Repository, ok bool, err error)
}

// Linker links GitHub accounts to chat users and removes links.
type Linker struct {
	// ReadOnly says that the GitHub App has been found to have no permission
	// beyond reading, which the page before GitHub's then says. It is set, if
	// at all, before anything is served.
	ReadOnly bool

	db       *records.DB
	oauth    OAuth
	signer   *signed.Signer
	sender   chat.Sender
	dir      chat.Directory
	github   GitHub
	now      func() time.Time
	log      *slog.Logger
	platform string
	// githubWeb is the GitHub site's root, with its scheme.
	githubWeb string
	// address is where Connect is served.
	address string
}

// Deps is what a Linker is built from.
type Deps struct {
	Records   *records.DB
	OAuth     OAuth
	Signer    *signed.Signer
	Sender    chat.Sender
	Directory chat.Directory
	GitHub    GitHub
	Now       func() time.Time
	Log       *slog.Logger
	// Platform is the chat platform's name, as the pages show it.
	Platform string
	// GitHubWeb is the address of the GitHub site, such as
	// https://github.com, without a trailing slash. The confirmation page
	// names the GitHub account by it.
	GitHubWeb string
	// Address is where Connect is served, such as
	// https://pullcue.example.com/github/connect. Begin's links go there.
	Address string
}

// NewLinker returns a Linker.
func NewLinker(d Deps) *Linker {
	return &Linker{
		db:        d.Records,
		oauth:     d.OAuth,
		signer:    d.Signer,
		sender:    d.Sender,
		dir:       d.Directory,
		github:    d.GitHub,
		now:       d.Now,
		log:       d.Log,
		platform:  d.Platform,
		githubWeb: d.GitHubWeb,
		address:   d.Address,
	}
}

// stateValue is what the state carried through GitHub's authorisation page
// holds. Expires repeats the token's own expiry, so that the confirmation
// value can be given the same one.
type stateValue struct {
	User    chat.User `json:"user"`
	ID      string    `json:"id"`
	Expires int64     `json:"exp"`
}

// confirmValue is what the confirmation page's form posts: both identities,
// the state's ID and the state's expiry.
type confirmValue struct {
	User    chat.User            `json:"user"`
	GitHub  records.GitHubUserID `json:"github_id"`
	Login   string               `json:"github_login"`
	StateID string               `json:"state_id"`
	Expires int64                `json:"exp"`
}

// Begin returns the link that starts linking for a chat user: the page that says
// what GitHub will ask, with a signed state that names the user, has an ID of its
// own and expires after Expiry.
func (l *Linker) Begin(user chat.User) (string, error) {
	if user.Tenant == "" || user.ID == "" {
		return "", errors.New("linking needs a chat tenant and user")
	}
	expires := l.now().Add(Expiry).Truncate(time.Second)
	v := stateValue{User: user, ID: rand.Text(), Expires: expires.Unix()}
	state, err := l.signer.Sign(KindState, v, expires)
	if err != nil {
		return "", err
	}
	return l.address + "?" + url.Values{"state": {state}}.Encode(), nil
}

// Disconnect removes every link a chat user has, and returns the GitHub
// logins that were linked.
func (l *Linker) Disconnect(ctx context.Context, user chat.User) ([]string, error) {
	links, err := l.db.LinksFor(ctx, user)
	if err != nil {
		return nil, err
	}
	var logins []string
	for _, k := range links {
		if err := l.db.DeleteLink(ctx, user, k.GitHubUserID); err != nil {
			return logins, err
		}
		logins = append(logins, k.GitHubLogin)
	}
	return logins, nil
}

// UserDeactivated removes the links of a chat user whose account was
// deactivated, and returns how many there were. What they have chosen belongs to
// their GitHub account, and waits for a new link.
//
// The user is given by the ID alone, and each link is removed under the tenant it
// is stored with. What says that an account was deactivated can name another
// tenant than the one the user linked under. A link that cannot be removed does
// not keep the others.
func (l *Linker) UserDeactivated(ctx context.Context, userID string) (removed int, err error) {
	links, err := l.db.Links(ctx)
	if err != nil {
		return 0, err
	}
	var logins []string
	var errs []error
	for _, k := range links {
		if k.Chat.ID != userID {
			continue
		}
		if err := l.db.DeleteLink(ctx, k.Chat, k.GitHubUserID); err != nil {
			errs = append(errs, err)
			continue
		}
		logins = append(logins, k.GitHubLogin)
	}
	if len(logins) > 0 {
		l.log.Info("GitHub accounts unlinked, because the chat user was deactivated", "chat_user", userID, "github_logins", logins)
	}
	return len(logins), errors.Join(errs...)
}

// MemberRemoved is called when a GitHub user leaves an organisation. If they
// are now a member of no organisation the app is installed on, and cannot read the
// internal repositories it covers, their link is removed, and everything they have
// chosen, whether or not they have a link. If one of the installations is on a
// personal account, both are kept, because membership cannot be checked there.
// login is the one that the webhook gives, which can be old by now.
func (l *Linker) MemberRemoved(ctx context.Context, id records.GitHubUserID, login string) error {
	_, err := l.RemoveUnlessMember(ctx, id, login, l.github.Installations, l.github.InternalRepository)
	return err
}

// errChanged means that the app's installations changed while GitHub was asked
// about a person, so its answers may not hold.
var errChanged = errors.New("the installations of the GitHub App changed while a person was checked")

// errRepositoryChanged means the same of the internal repositories that the
// installations cover.
var errRepositoryChanged = errors.New("the internal repositories that the GitHub App covers changed while a person was checked")

// internalRepository gives one internal repository that an installation covers. ok is
// false if there is none.
type internalRepository = func(ctx context.Context, installation int64) (repo githubapp.Repository, ok bool, err error)

// RemoveUnlessMember does what MemberRemoved describes, for the installations
// that the function installations gives, which is called only for an account that
// has something stored. login may be empty. removed is false if there was nothing
// to remove or the account is kept.
//
// installations is called again before anything is removed, and an error or another
// answer then keeps the account. GitHub's answer for an organisation that has been
// renamed or has uninstalled the app is the one for someone who is no member.
//
// internal gives an internal repository that an installation covers. It may give what
// it gave for another person, because GitHub is asked again before its answer leads
// to a removal.
func (l *Linker) RemoveUnlessMember(ctx context.Context, id records.GitHubUserID, login string,
	installations func(context.Context) ([]githubapp.Installation, error), internal internalRepository) (removed bool, err error) {
	link, linked, err := l.db.Link(ctx, id)
	if err != nil {
		return false, err
	}
	if !linked {
		known, err := l.hasSettings(ctx, id)
		if err != nil || !known {
			return false, err
		}
	}
	insts, err := installations(ctx)
	if err != nil {
		return false, err
	}
	belongs, err := l.belongs(ctx, githubapp.Account{ID: int64(id), Login: login}, insts, internal, false)
	if err != nil || belongs {
		return false, err
	}
	again, err := installations(ctx)
	if err != nil {
		return false, err
	}
	if !githubapp.SameInstallations(insts, again) {
		return false, errChanged
	}
	// The link goes first, so that nothing is offered or chosen for them once
	// their settings have gone.
	if linked {
		if err := l.db.DeleteLink(ctx, link.Chat, id); err != nil {
			return false, err
		}
		l.log.Info("GitHub account unlinked, because it is in no organisation that PullCue is installed on", "github_user_id", id, "github_login", login, "chat_user", link.Chat.ID)
	}
	if err := l.db.DeletePerson(ctx, id); err != nil {
		return false, err
	}
	l.log.Info("settings removed of a GitHub account that is in no organisation that PullCue is installed on", "github_user_id", id, "github_login", login)
	return true, nil
}

// hasSettings says whether anything is stored that a GitHub user has chosen.
func (l *Linker) hasSettings(ctx context.Context, id records.GitHubUserID) (bool, error) {
	if _, found, err := l.db.Person(ctx, id); err != nil || found {
		return found, err
	}
	repos, err := l.db.PersonRepos(ctx, id)
	return len(repos) > 0, err
}

// Pair is a link supplied by whoever runs the deployment.
type Pair struct {
	GitHubUserID records.GitHubUserID
	GitHubLogin  string
	Chat         chat.User
}

// Import writes supplied links, with the source admin. A GitHub account
// whose owner linked it themselves keeps that link: it is returned in
// skipped, and nothing is written for it.
func (l *Linker) Import(ctx context.Context, pairs []Pair) (skipped []Pair, err error) {
	for _, p := range pairs {
		old, found, err := l.db.Link(ctx, p.GitHubUserID)
		if err != nil {
			return skipped, err
		}
		if found && old.Source == records.SourceSelf {
			skipped = append(skipped, p)
			continue
		}
		link := records.Link{
			GitHubUserID: p.GitHubUserID,
			GitHubLogin:  p.GitHubLogin,
			Chat:         p.Chat,
			Source:       records.SourceAdmin,
			LinkedAt:     l.now(),
		}
		if _, _, err := l.db.PutLink(ctx, link); err != nil {
			return skipped, err
		}
	}
	return skipped, nil
}

// Remove removes the link of a GitHub account, whoever it belongs to. found
// is false if there was none.
func (l *Linker) Remove(ctx context.Context, id records.GitHubUserID) (found bool, err error) {
	link, found, err := l.db.Link(ctx, id)
	if err != nil || !found {
		return false, err
	}
	return true, l.db.DeleteLink(ctx, link.Chat, id)
}

// confirm writes a confirmed link, checks the account against the
// installations, and DMs the chat user. If the link was taken from another
// chat user, that user is told too. It is the last step of linking, once the
// state has been claimed, so it runs once per state.
func (l *Linker) confirm(ctx context.Context, v confirmValue) error {
	link := records.Link{
		GitHubUserID: v.GitHub,
		GitHubLogin:  v.Login,
		Chat:         v.User,
		Source:       records.SourceSelf,
		LinkedAt:     l.now(),
	}
	previous, found, err := l.db.PutLink(ctx, link)
	if err != nil {
		return fmt.Errorf("writing the link: %w", err)
	}
	if found && previous.Chat != v.User {
		if _, err := l.sender.DM(ctx, previous.Chat, l.movedMessage(v.Login)); err != nil {
			l.log.Warn("could not send the DM that tells a chat user their link moved", "chat_user", previous.Chat.ID, "github_login", v.Login, "err", err)
		}
	}
	belongs := false
	checkCtx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	insts, err := l.github.Installations(checkCtx)
	if err == nil {
		belongs, err = l.belongs(checkCtx, githubapp.Account{ID: int64(v.GitHub), Login: v.Login}, insts, l.github.InternalRepository, true)
	}
	if err != nil {
		l.log.Warn("could not check the linked GitHub account against the installations", "github_login", v.Login, "err", err)
		belongs = true
	}
	if _, err := l.sender.DM(ctx, v.User, linkedMessage(v.Login, !belongs)); err != nil {
		l.log.Warn("could not send the DM that confirms a link", "chat_user", v.User.ID, "err", err)
	}
	return nil
}

// belongs reports whether a GitHub user belongs to an account of one of the
// installations: a member of an organisation with an installation, a member of
// another organisation in its enterprise who can read an internal repository that
// the installation covers, or, with checkPersonal, a user who can read a repository
// of a personal-account installation. Without checkPersonal, any personal-account
// installation counts as belonging.
func (l *Linker) belongs(ctx context.Context, who githubapp.Account, insts []githubapp.Installation, internal internalRepository, checkPersonal bool) (bool, error) {
	people := access.NewPeople(l.github, l.db, l.log)
	for _, inst := range insts {
		if inst.Account.Type == "Organization" {
			member, err := people.IsMember(ctx, inst.ID, inst.Account.Login, who)
			if err != nil || member {
				return member, err
			}
			continue
		}
		if !checkPersonal {
			return true, nil
		}
		repos, err := l.github.Repositories(ctx, inst.ID)
		if err != nil {
			return false, err
		}
		for _, r := range repos {
			owner, name, ok := strings.Cut(r.FullName, "/")
			if !ok {
				continue
			}
			reads, err := people.CanRead(ctx, inst.ID, owner, name, who)
			if err != nil || reads {
				return reads, err
			}
		}
	}
	orgs := slices.DeleteFunc(slices.Clone(insts), func(inst githubapp.Installation) bool { return inst.Account.Type != "Organization" })
	return l.readsInternal(ctx, people, orgs, who, internal)
}

// readsInternal reports whether a GitHub user can read the internal repositories
// that installations on organisations cover. GitHub lets the members of every
// organisation in the enterprise read all of them, so one repository of each
// installation gives the answer for them. A public repository would not, because
// everyone can read it.
//
// Before a no counts, GitHub is asked again whether each repository still is an
// internal one, and whether an installation without one still has none. Its answer
// for a repository that was deleted or made private is the one for someone who cannot
// read it. That comes after every installation has given a no, because listing the
// repositories of one again can take many calls.
func (l *Linker) readsInternal(ctx context.Context, people *githubapp.People, orgs []githubapp.Installation, who githubapp.Account, internal internalRepository) (bool, error) {
	// asked has the repository of each installation, or a zero one if it has none.
	asked := make([]githubapp.Repository, len(orgs))
	for i, inst := range orgs {
		repo, ok, err := internal(ctx, inst.ID)
		if err != nil {
			return false, err
		}
		if !ok {
			continue
		}
		asked[i] = repo
		owner, name, _ := strings.Cut(repo.FullName, "/")
		reads, err := people.CanRead(ctx, inst.ID, owner, name, who)
		if err != nil || reads {
			return reads, err
		}
	}
	for i, inst := range orgs {
		changed, err := l.internalChanged(ctx, inst.ID, asked[i])
		if err != nil {
			return false, err
		}
		if changed {
			return false, errRepositoryChanged
		}
	}
	return false, nil
}

// internalChanged reports whether a repository is no longer the internal one that it
// was, or, if repo is zero, whether the installation covers an internal one now.
func (l *Linker) internalChanged(ctx context.Context, installation int64, repo githubapp.Repository) (bool, error) {
	if repo.ID == 0 {
		_, ok, err := l.github.InternalRepository(ctx, installation)
		return ok, err
	}
	now, ok, err := l.github.RepositoryByID(ctx, installation, repo.ID)
	return !ok || now.Visibility != githubapp.VisibilityInternal || now.FullName != repo.FullName, err
}

// linkedMessage is the DM that confirms a link, with the warning when belongs says
// that the GitHub user belongs to no account the app is installed on.
func linkedMessage(login string, warn bool) chat.Message {
	lines := []chat.Line{{chat.Text("Your GitHub account @" + login + " is now linked to PullCue.")}}
	if warn {
		lines = append(lines, chat.Line{chat.Text("@" + login + " is not in any GitHub organisation or account that PullCue is installed on, " +
			"so PullCue will not see its pull requests. If you meant to link another account, sign in to GitHub as that account " +
			"and run /pullcue connect again.")})
	}
	return chat.NewMessage(lines...)
}

// movedMessage is the DM to a chat user whose link to a GitHub account was
// taken by another chat user. It does not name the new holder.
func (l *Linker) movedMessage(login string) chat.Message {
	return chat.NewMessage(chat.Line{chat.Text("GitHub @" + login + " is now linked to another " + l.platform +
		" user. If that was not you, run /pullcue connect.")})
}
