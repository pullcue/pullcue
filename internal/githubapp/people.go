// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package githubapp

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"
)

// personLimit is how long reading an account by its ID, and passing on its new
// login, may take. It is apart from the caller's own limit.
const personLimit = 30 * time.Second

// PeopleGitHub is what People asks GitHub, as an installation. Only People may
// use the calls that name a person by login, because a login can come to belong
// to someone else.
type PeopleGitHub interface {
	// UserByID reads an account by its ID. ok is false if GitHub gives none.
	UserByID(ctx context.Context, installation, id int64) (user Account, ok bool, err error)
	// Permission gives login's permission on a repository, and the ID of the
	// account that the answer is about, or 0 if it names none.
	Permission(ctx context.Context, installation int64, owner, name, login string) (level string, account int64, err error)
	// Membership reports whether login is an active member of an organisation,
	// with the ID of the account that the answer is about, or 0 if it names
	// none. GitHub answers not found, which is an error, for anyone who is
	// neither a member nor invited.
	Membership(ctx context.Context, installation int64, org, login string) (member bool, account int64, err error)
	// TeamMember reports whether login is a member of a team. The answer does
	// not say which account it is about.
	TeamMember(ctx context.Context, installation int64, org, slug, login string) (bool, error)
}

// People asks GitHub about accounts, each an ID with the login last seen for
// it. GitHub's addresses take a login, and a login can be given up and taken by
// someone else. So an answer counts only if it is about the account with the
// ID. When it is not, the account is read by its ID, and the question is asked
// again with the login it has now. An account whose login is empty is read by its
// ID first.
//
// A People is for one operation, such as saving one form: it reads an account by
// its ID once, however many questions need that. An installation that is not given
// the account says nothing of what another is given, so each asks for itself until
// one has found it. It is safe for concurrent use.
type People struct {
	github PeopleGitHub
	log    *slog.Logger
	// renamed is given each new login, or is nil.
	renamed func(ctx context.Context, id int64, login string)

	mu    sync.Mutex
	reads map[readKey]*accountRead
	// found are the accounts read so far, by ID.
	found map[int64]Account
}

// readKey is what a read by ID asks: an account, as an installation.
type readKey struct{ installation, id int64 }

// accountRead is one read of an account by its ID. The other fields may be read
// once done is closed.
type accountRead struct {
	done    chan struct{}
	account Account
	found   bool
	err     error
}

// NewPeople returns a People for one operation. renamed is called with each
// account that turns out to have another login than the one asked with, as soon as
// that is known. The context it is given does not end with the operation's. It
// may be nil.
func NewPeople(github PeopleGitHub, log *slog.Logger, renamed func(ctx context.Context, id int64, login string)) *People {
	return &People{github: github, log: log, renamed: renamed, reads: make(map[readKey]*accountRead), found: make(map[int64]Account)}
}

// CanRead reports whether an account can read a repository.
func (p *People) CanRead(ctx context.Context, installation int64, owner, name string, who Account) (bool, error) {
	yes, _, err := p.ask(ctx, installation, who, func(login string) (bool, int64, error) {
		level, account, err := p.github.Permission(ctx, installation, owner, name, login)
		return level != "" && level != PermissionNone, account, err
	})
	return yes, err
}

// IsMember reports whether an account is a member of an organisation. Someone
// who has been invited and has not accepted yet is not.
func (p *People) IsMember(ctx context.Context, installation int64, org string, who Account) (bool, error) {
	yes, _, err := p.member(ctx, installation, org, who)
	return yes, err
}

// IsTeamMember reports whether an account is a member of a team, or of one of
// its child teams. GitHub's answer about a team names no account. So the
// account's membership of the organisation, which every member of the team has,
// is asked first, and gives a login that is known to be the account's.
func (p *People) IsTeamMember(ctx context.Context, installation int64, org, slug string, who Account) (bool, error) {
	member, login, err := p.member(ctx, installation, org, who)
	if err != nil || !member {
		return false, err
	}
	return p.github.TeamMember(ctx, installation, org, slug, login)
}

func (p *People) member(ctx context.Context, installation int64, org string, who Account) (member bool, login string, err error) {
	return p.ask(ctx, installation, who, func(login string) (bool, int64, error) {
		return p.github.Membership(ctx, installation, org, login)
	})
}

// ask puts a question about an account to GitHub. question asks it with a login,
// and gives the answer with the ID of the account that it is about. The login ask
// returns with a yes is the one that GitHub's answer confirmed. An account that
// GitHub does not give for its ID gets a no.
func (p *People) ask(ctx context.Context, installation int64, who Account, question func(login string) (yes bool, account int64, err error)) (yes bool, login string, err error) {
	about := func(account int64) bool { return account != 0 && account == who.ID }

	login = p.lastLogin(who)
	var account int64
	missing := false
	// Without a login, the question would name no account.
	if login != "" {
		yes, account, err = question(login)
		missing = IsNotFound(err)
		if err != nil && !missing {
			return false, "", err
		}
		if !missing && about(account) {
			return yes, login, nil
		}
	}

	now, found, err := p.read(ctx, installation, who)
	if err != nil || !found {
		return false, "", err
	}
	if missing && strings.EqualFold(now.Login, login) {
		return false, "", nil
	}
	yes, account, err = question(now.Login)
	if IsNotFound(err) {
		return false, "", nil
	}
	if err != nil {
		return false, "", err
	}
	if !about(account) {
		return false, "", fmt.Errorf("GitHub's answer names account %d (0 is none) when asked about account %d, %s", account, who.ID, now.Login)
	}
	return yes, now.Login, nil
}

// lastLogin is the login to ask with first: the one read by the account's ID, if
// that has been done, and otherwise the caller's.
func (p *People) lastLogin(who Account) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if a, ok := p.found[who.ID]; ok {
		return a.Login
	}
	return who.Login
}

// read reads an account by its ID, or waits for the read that another question
// has started. The read goes on if ctx ends first, so that a new login is not
// lost to an operation that ran out of time. One that failed is made again for a
// later question.
func (p *People) read(ctx context.Context, installation int64, who Account) (Account, bool, error) {
	key := readKey{installation, who.ID}
	p.mu.Lock()
	if a, ok := p.found[who.ID]; ok {
		p.mu.Unlock()
		return a, true, nil
	}
	r := p.reads[key]
	if r == nil {
		r = &accountRead{done: make(chan struct{})}
		p.reads[key] = r
		go p.finish(context.WithoutCancel(ctx), r, installation, who)
	}
	p.mu.Unlock()
	select {
	case <-r.done:
		return r.account, r.found, r.err
	case <-ctx.Done():
		return Account{}, false, ctx.Err()
	}
}

// finish makes the read r, and passes on a new login before anyone waiting for r
// goes on.
func (p *People) finish(ctx context.Context, r *accountRead, installation int64, who Account) {
	defer close(r.done)
	ctx, cancel := context.WithTimeout(ctx, personLimit)
	defer cancel()
	r.account, r.found, r.err = p.github.UserByID(ctx, installation, who.ID)
	p.mu.Lock()
	if r.err != nil {
		delete(p.reads, readKey{installation, who.ID})
	} else if r.found {
		p.found[who.ID] = r.account
	}
	p.mu.Unlock()
	switch {
	case r.err != nil:
	case !r.found:
		p.log.Warn("GitHub gives no account for an ID, so it is taken to have no access", "github_user_id", who.ID, "github_login", who.Login)
	case r.account.Login != who.Login && p.renamed != nil:
		p.renamed(ctx, who.ID, r.account.Login)
	}
}
