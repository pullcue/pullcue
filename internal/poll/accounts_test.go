// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package poll

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/githubapp/githubtest"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/store"
)

// wantBehind checks whether PullCue is behind something that happened half an hour ago.
func (f *fixture) wantBehind(when string, p *Poller, want bool) {
	f.Helper()
	if got, err := p.Behind(ctx, f.now().Add(-30*time.Minute)); err != nil || got != want {
		f.Errorf("%s: behind %v, %v; want %v", when, got, err, want)
	}
}

// wantAccounts checks the accounts, each as its login, when its last finished round began,
// whether it is suspended, and since when it no longer is.
func (f *fixture) wantAccounts(when string, p *Poller, want ...string) {
	f.Helper()
	accounts, known, err := p.Accounts(ctx)
	if err != nil || !known {
		f.Fatalf("%s: known %v, %v", when, known, err)
	}
	var got []string
	for _, a := range accounts {
		s := a.Login + " " + a.Rounds.FinishedStart.Format("15:04")
		if a.Suspended {
			s += " suspended"
		}
		if !a.Resumed.IsZero() {
			s += " resumed " + a.Resumed.Format("15:04")
		}
		got = append(got, s)
	}
	if !slices.Equal(got, want) {
		f.Errorf("%s: %q, want %q", when, got, want)
	}
}

// PullCue is behind from its start until the first round after an outage has finished,
// whichever copy makes it.
func TestBehindAfterAnOutage(t *testing.T) {
	inBubble(t, func(f *fixture) {
		r := f.repo(100)
		p := f.begin()
		f.run(p)
		f.wantBehind("on an ordinary day", p, false)

		f.until(at(65))
		p, other := f.copyOf(), f.copyOf()
		if accounts, known, err := p.Accounts(ctx); accounts != nil || known || err != nil {
			t.Errorf("before the first run the accounts are %v, %v, %v; want that they are not known", accounts, known, err)
		}
		f.wantBehind("before the first run", p, true)
		r.Put(at(60), open(1))
		f.gh.Before = func(op string, _ int64, _ int) error {
			if op == "read" {
				f.wantBehind("during the first round", p, true)
				f.run(other)
				f.wantBehind("during the round of another copy", other, true)
				time.Sleep(time.Minute)
			}
			return nil
		}
		f.run(p)
		f.wantPasses("the first round", "r100#1 17 10:05")
		f.wantBehind("after it", p, false)
		f.wantBehind("after the round of another copy", other, false)

		// No round finishes.
		f.gh.Before = func(op string, _ int64, _ int) error {
			if op == "search" {
				return githubtest.ErrBad
			}
			return nil
		}
		f.until(at(95))
		f.run(p)
		f.wantBehind("half an hour after it began", p, false)
		time.Sleep(time.Second)
		f.wantBehind("after more", p, true)
	})
}

// Only the rounds of an account that PullCue serves, and whose installation is not
// suspended, say whether PullCue is behind.
func TestWhichAccountsCount(t *testing.T) {
	inBubble(t, func(f *fixture) {
		if _, err := f.db.AddRounds(ctx, 5, 2, at(-300), at(-300)); err != nil {
			t.Fatal(err)
		}
		if _, err := f.mem.Create(ctx, store.Record{Key: "polls/6", Value: []byte(`"damaged"`)}); err != nil {
			t.Fatal(err)
		}
		f.gh.Accounts = append(f.gh.Accounts, account(8, "beta"))
		p := f.begin()
		f.run(p)
		f.wantAccounts("two accounts", p, "acme 10:05", "beta 10:05")
		f.wantBehind("with records of installations that are not served", p, false)

		f.gh.Accounts[1].SuspendedAt = at(6)
		for n := 10; n <= 60; n += 5 {
			f.until(at(n))
			f.run(p)
		}
		f.wantAccounts("while one is suspended", p, "acme 11:00", "beta 10:05 suspended")
		f.wantBehind("while one is suspended", p, false)

		// No round has finished since the suspension ended.
		f.gh.Before = func(op string, inst int64, _ int) error {
			if op == "search" && inst == 8 {
				return githubtest.ErrBad
			}
			return nil
		}
		f.gh.Accounts[1].SuspendedAt = time.Time{}
		for n := 65; n <= 75; n += 5 {
			f.until(at(n))
			f.run(p)
		}
		f.wantAccounts("afterwards", p, "acme 11:15", "beta 10:05 resumed 11:05")
		f.wantBehind("afterwards", p, true)

		// The GitHub App is uninstalled there, or transferred, and its record stays.
		f.gh.Accounts = f.gh.Accounts[:1]
		f.until(at(80))
		f.run(p)
		f.wantAccounts("once it is not served", p, "acme 11:20")
		f.wantBehind("once it is not served", p, false)

		// A damaged record says nothing until the next run writes it over.
		if _, err := f.mem.Put(ctx, store.Record{Key: "polls/7", Value: []byte(`"damaged"`)}); err != nil {
			t.Fatal(err)
		}
		f.wantAccounts("with a damaged record", p)
		f.wantBehind("with a damaged record", p, false)
	})
}

// An account whose rounds wait says until when.
func TestAnAccountThatWaits(t *testing.T) {
	inBubble(t, func(f *fixture) {
		p := f.begin()
		f.run(p)
		p.allowances.Observe(githubapp.Limit{Installation: 7, Resource: "graphql", Total: 5000, Remaining: 900, Reset: at(50)})
		accounts, _, err := p.Accounts(ctx)
		if err != nil || len(accounts) != 1 || accounts[0].Wait == nil || !accounts[0].Wait.Until.Equal(at(50)) {
			t.Errorf("the accounts are %+v, %v; want one that waits until %v", accounts, err, at(50))
		}
	})
}

// UpToDate is told when the last round ended of the account whose one ended first.
func TestUpToDate(t *testing.T) {
	inBubble(t, func(f *fixture) {
		var told []time.Time
		note := func(at time.Time) { told = append(told, at) }
		want := func(when string, want ...time.Time) {
			t.Helper()
			if !slices.EqualFunc(told, want, time.Time.Equal) {
				t.Errorf("%s: told %v, want %v", when, told, want)
			}
			told = nil
		}
		f.gh.Accounts = append(f.gh.Accounts, account(8, "beta"))
		p := f.copyOf()
		p.upToDate = note
		f.run(p)
		want("the first run", at(0))
		f.until(at(5))
		f.run(p)
		want("both rounds finished", at(5))

		// The rounds of one account fail.
		f.gh.Before = func(op string, inst int64, _ int) error {
			if op == "search" && inst == 8 {
				return githubtest.ErrBad
			}
			return nil
		}
		f.until(at(10))
		f.run(p)
		want("one failed", at(5))
		f.gh.Accounts[1].SuspendedAt = at(11)
		f.until(at(15))
		f.run(p)
		want("that one is suspended", at(15))
		f.gh.Accounts = f.gh.Accounts[1:]
		f.until(at(20))
		f.run(p)
		want("every one is suspended", at(20))
		f.gh.Accounts = nil
		f.until(at(25))
		f.run(p)
		want("the GitHub App is installed nowhere", at(25))
	})
}

// If the installations cannot be listed, those of the last run that could list them
// stand, and their rounds grow old.
func TestBehindWhileTheInstallationsCannotBeListed(t *testing.T) {
	inBubble(t, func(f *fixture) {
		p := f.begin()
		f.run(p)
		f.gh.Before = func(string, int64, int) error { return githubtest.ErrBad }
		fresh := f.copyOf()
		for n := 10; n <= 40; n += 5 {
			f.until(at(n))
			for _, c := range []*Poller{p, fresh} {
				if err := c.Run(ctx); err == nil {
					t.Error("Run gave no error")
				}
			}
		}
		f.wantAccounts("afterwards", p, "acme 10:05")
		f.wantBehind("afterwards", p, true)
		f.wantBehind("on a copy that has never listed them", fresh, true)
	})
}

func TestTheRecordsOfRoundsCannotBeRead(t *testing.T) {
	inBubble(t, func(f *fixture) {
		p := f.begin()
		p.db = records.New(noList{f.mem})
		if _, err := p.Behind(ctx, at(0)); !errors.Is(err, errNoList) {
			t.Errorf("Behind gave %v, want %v", err, errNoList)
		}
	})
}

var errNoList = errors.New("the disk is broken")

// noList fails to list anything.
type noList struct{ *store.Memory }

func (noList) List(context.Context, string) ([]store.Record, error) { return nil, errNoList }
