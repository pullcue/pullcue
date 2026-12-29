// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package records

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/store"
)

// LinkSource says how a link was made.
type LinkSource string

// The sources of a link.
const (
	// SourceSelf is a link its owner proved by authorising with GitHub.
	SourceSelf LinkSource = "self_oauth"
	// SourceAdmin is a link supplied by whoever runs the deployment.
	SourceAdmin LinkSource = "admin"
	// SourceSSO is a link matched through single sign-on.
	SourceSSO LinkSource = "sso"
)

// Link ties a GitHub account to a chat user. A GitHub account has at most one
// link. A chat user can have several.
type Link struct {
	GitHubUserID GitHubUserID
	// GitHubLogin is the login as last seen. The ID is what identifies the
	// account.
	GitHubLogin string
	Chat        chat.User
	Source      LinkSource
	LinkedAt    time.Time
}

// linkDoc is a link as stored.
type linkDoc struct {
	GitHubUserID GitHubUserID `json:"github_user_id"`
	GitHubLogin  string       `json:"github_login"`
	ChatTenantID string       `json:"chat_tenant_id"`
	ChatUserID   string       `json:"chat_user_id"`
	Source       LinkSource   `json:"source"`
	LinkedAt     time.Time    `json:"linked_at"`
}

func (l Link) doc() linkDoc {
	return linkDoc{
		GitHubUserID: l.GitHubUserID,
		GitHubLogin:  l.GitHubLogin,
		ChatTenantID: l.Chat.Tenant,
		ChatUserID:   l.Chat.ID,
		Source:       l.Source,
		LinkedAt:     l.LinkedAt.UTC(),
	}
}

func (d linkDoc) link() Link {
	return Link{
		GitHubUserID: d.GitHubUserID,
		GitHubLogin:  d.GitHubLogin,
		Chat:         chat.User{Tenant: d.ChatTenantID, ID: d.ChatUserID},
		Source:       d.Source,
		LinkedAt:     d.LinkedAt,
	}
}

const (
	linksPrefix        = "links/"
	linkPointersPrefix = "links_by_chat/"
	linkStatesPrefix   = "link_states/"
)

func linkKey(id GitHubUserID) string { return linksPrefix + id.String() }

// linkPointerPrefix is the prefix of a chat user's link pointers. It ends in
// a slash, so one user's prefix is never the start of another's.
func linkPointerPrefix(u chat.User) string {
	return linkPointersPrefix + segment(u.Tenant) + "/" + segment(u.ID) + "/"
}

func linkPointerKey(u chat.User, id GitHubUserID) string {
	return linkPointerPrefix(u) + id.String()
}

func linkStateKey(id string) string { return linkStatesPrefix + segment(id) }

// Link reads the link for a GitHub account. found is false if there is none.
func (db *DB) Link(ctx context.Context, id GitHubUserID) (l Link, found bool, err error) {
	var d linkDoc
	found, err = db.get(ctx, linkKey(id), &d)
	if err != nil || !found {
		return Link{}, found, err
	}
	return d.link(), true, nil
}

// PutLink writes a link, replacing any link for the same GitHub account. The
// chat user's pointer is written first. If the account was linked to another
// chat user, that user's pointer is deleted last.
//
// previous is the link that was replaced, and found is false if there was
// none. It is read from the link record itself, never from pointers, which
// can be left behind by a write that failed part way.
func (db *DB) PutLink(ctx context.Context, l Link) (previous Link, found bool, err error) {
	if l.GitHubUserID <= 0 {
		return Link{}, false, errors.New("a link needs a GitHub user ID")
	}
	if l.Chat.Tenant == "" || l.Chat.ID == "" {
		return Link{}, false, errors.New("a link needs a chat tenant and user")
	}
	old, found, err := db.Link(ctx, l.GitHubUserID)
	if err != nil {
		return Link{}, false, err
	}
	if err := db.put(ctx, linkPointerKey(l.Chat, l.GitHubUserID), emptyValue); err != nil {
		return Link{}, false, err
	}
	if err := db.put(ctx, linkKey(l.GitHubUserID), l.doc()); err != nil {
		return Link{}, false, err
	}
	if found && old.Chat != l.Chat {
		if err := db.s.Delete(ctx, linkPointerKey(old.Chat, l.GitHubUserID)); err != nil {
			return old, true, err
		}
	}
	return old, found, nil
}

// SetLinkLogin changes the login a link holds for its GitHub account, which
// GitHub reports under a new name after a rename. It changes nothing if the
// link has gone or now belongs to another chat user than u, and returns
// ErrConflict if the link changed while it was being written.
func (db *DB) SetLinkLogin(ctx context.Context, u chat.User, id GitHubUserID, login string) error {
	key := linkKey(id)
	r, err := db.s.Get(ctx, key)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	var d linkDoc
	if err := decode(key, r, &d); err != nil {
		return err
	}
	if d.link().Chat != u || d.GitHubLogin == login {
		return nil
	}
	d.GitHubLogin = login
	rec, err := record(key, d)
	if err != nil {
		return err
	}
	rec.Version, rec.Expires = r.Version, r.Expires
	_, err = db.s.Put(ctx, rec)
	return err
}

// LoginSeen writes to a GitHub account's link the login that GitHub gives for the
// account now, if it has a link that holds another. A change of the link meanwhile
// wins, and the login is written the next time.
func (db *DB) LoginSeen(ctx context.Context, id GitHubUserID, login string) error {
	if id <= 0 || login == "" {
		return nil
	}
	link, linked, err := db.Link(ctx, id)
	if err != nil || !linked || link.GitHubLogin == login {
		return err
	}
	if err := db.SetLinkLogin(ctx, link.Chat, id, login); err != nil && !errors.Is(err, ErrConflict) {
		return err
	}
	return nil
}

// DeleteLink removes a chat user's link to a GitHub account: the link if it
// still belongs to that user, and then the user's pointer to it. Removing a
// link that is not there succeeds.
func (db *DB) DeleteLink(ctx context.Context, u chat.User, id GitHubUserID) error {
	l, found, err := db.Link(ctx, id)
	if err != nil {
		return err
	}
	if found && l.Chat == u {
		if err := db.s.Delete(ctx, linkKey(id)); err != nil {
			return err
		}
	}
	return db.s.Delete(ctx, linkPointerKey(u, id))
}

// LinksFor returns a chat user's links, in key order. A pointer whose link is
// missing or belongs to another chat user is ignored.
func (db *DB) LinksFor(ctx context.Context, u chat.User) ([]Link, error) {
	prefix := linkPointerPrefix(u)
	ptrs, err := db.s.List(ctx, prefix)
	if err != nil {
		return nil, err
	}
	var out []Link
	for _, p := range ptrs {
		n, err := strconv.ParseInt(strings.TrimPrefix(p.Key, prefix), 10, 64)
		if err != nil {
			return nil, fmt.Errorf("the link pointer %q names no GitHub user", p.Key)
		}
		l, found, err := db.Link(ctx, GitHubUserID(n))
		if err != nil {
			return nil, err
		}
		if found && l.Chat == u {
			out = append(out, l)
		}
	}
	return out, nil
}

// Links returns every link, in order of GitHub user ID.
func (db *DB) Links(ctx context.Context) ([]Link, error) {
	recs, err := db.s.List(ctx, linksPrefix)
	if err != nil {
		return nil, err
	}
	out := make([]Link, 0, len(recs))
	for _, rec := range recs {
		var d linkDoc
		if err := decode(rec.Key, rec, &d); err != nil {
			return nil, err
		}
		if rec.Key != linkKey(d.GitHubUserID) {
			return nil, &DamagedError{Key: rec.Key, Err: fmt.Errorf("it holds the GitHub user %d", d.GitHubUserID)}
		}
		out = append(out, d.link())
	}
	// Keys sort as text, so links/10 comes before links/9.
	slices.SortFunc(out, func(a, b Link) int { return cmp.Compare(a.GitHubUserID, b.GitHubUserID) })
	return out, nil
}

// LinkStateClaimed reports whether a linking state has been used.
func (db *DB) LinkStateClaimed(ctx context.Context, id string) (bool, error) {
	if id == "" {
		return false, errors.New("a linking state needs an ID")
	}
	_, err := db.s.Get(ctx, linkStateKey(id))
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

// ClaimLinkState records that a linking state has been used. It returns false
// if the state was claimed already. The record may be removed after expires.
func (db *DB) ClaimLinkState(ctx context.Context, id string, expires time.Time) (claimed bool, err error) {
	if id == "" {
		return false, errors.New("a linking state needs an ID")
	}
	_, err = db.s.Create(ctx, store.Record{Key: linkStateKey(id), Value: emptyValue, Expires: expires})
	if errors.Is(err, store.ErrExists) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}
