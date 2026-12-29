// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

// Package githubtest has what the tests' stand-ins for GitHub share.
package githubtest

import (
	"context"
	"net/http"
	"sync"

	"github.com/pullcue/pullcue/internal/githubapp"
)

// Accounts are GitHub's accounts by login, as they are now. The zero value has
// none.
type Accounts struct {
	mu  sync.Mutex
	ids map[string]int64
	// reads counts the reads by ID, and onRead is called at the start of each.
	reads  int
	onRead func()
}

// NewAccounts returns the accounts with the logins and IDs given.
func NewAccounts(ids map[string]int64) *Accounts {
	a := &Accounts{}
	for login, id := range ids {
		a.Set(login, id)
	}
	return a
}

// Set gives a login to an account, in place of the one it had. Whoever had the
// login before is left with none. An ID of 0 leaves the login to nobody.
func (a *Accounts) Set(login string, id int64) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.ids == nil {
		a.ids = make(map[string]int64)
	}
	for l, i := range a.ids {
		if i == id {
			delete(a.ids, l)
		}
	}
	delete(a.ids, login)
	if id != 0 {
		a.ids[login] = id
	}
}

// OnRead has f called at the start of each read by ID.
func (a *Accounts) OnRead(f func()) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.onRead = f
}

// Reads is how many reads by ID there have been.
func (a *Accounts) Reads() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.reads
}

// ID gives the account that has a login, or GitHub's "not found".
func (a *Accounts) ID(login string) (int64, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	id, ok := a.ids[login]
	if !ok {
		return 0, NotFound()
	}
	return id, nil
}

// UserByID is the call of githubapp.PeopleGitHub.
func (a *Accounts) UserByID(ctx context.Context, _, id int64) (githubapp.Account, bool, error) {
	a.mu.Lock()
	a.reads++
	onRead := a.onRead
	a.mu.Unlock()
	if onRead != nil {
		onRead()
	}
	if err := ctx.Err(); err != nil {
		return githubapp.Account{}, false, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for login, i := range a.ids {
		if i == id {
			return githubapp.Account{ID: id, Login: login, Type: "User"}, true, nil
		}
	}
	return githubapp.Account{}, false, nil
}

// NotFound is GitHub's 404.
func NotFound() error { return &githubapp.Error{Status: http.StatusNotFound} }
