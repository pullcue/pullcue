// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package poll

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
)

// Account is how the rounds of an account stand on which the GitHub App is installed.
type Account struct {
	// Login is the account's, and Suspended whether the installation is, as this copy last
	// listed them.
	Login     string
	Suspended bool
	// Resumed is when this copy found that a suspension was over, or zero. No round could
	// finish before.
	Resumed time.Time
	Rounds  records.Rounds
	// Wait says why this copy makes no round for the account at present, or is nil.
	Wait *WaitError
}

// Accounts gives the accounts that PullCue serves, by their logins. The records of rounds
// of any other installation say nothing about how up to date PullCue is, and are left out.
// Such a record can stay for as long as the GitHub App is installed where PullCue does not
// serve it. GitHub is not asked. The installations are those of this copy's last run, and
// known is false until there has been one.
//
// Every copy lists the installations every 5 minutes, whichever makes the rounds. One whose
// record has been damaged since is left out until the next run has written it over.
func (p *Poller) Accounts(ctx context.Context) (accounts []Account, known bool, err error) {
	p.mu.Lock()
	served := p.served
	p.mu.Unlock()
	if served == nil {
		return nil, false, nil
	}
	rounds, _, err := p.db.Rounds(ctx)
	if err != nil {
		return nil, false, err
	}
	for _, r := range rounds {
		s, ok := served[r.Installation]
		if !ok {
			continue
		}
		accounts = append(accounts, Account{Login: s.inst.Account.Login, Suspended: s.inst.Suspended(), Resumed: s.resumed, Rounds: r,
			Wait: p.allowances.held(s.inst.ID, p.now())})
	}
	slices.SortFunc(accounts, func(a, b Account) int { return strings.Compare(a.Login, b.Login) })
	return accounts, true, nil
}

// Behind reports whether PullCue may not know yet of something that happened before a
// time: the last finished round of an account began before it. An installation that is
// suspended does not count, because no round can finish there for as long as it is. Until
// this copy has listed the installations it cannot tell, and says that it is behind.
func (p *Poller) Behind(ctx context.Context, before time.Time) (bool, error) {
	accounts, known, err := p.Accounts(ctx)
	if err != nil || !known {
		return err == nil, err
	}
	return slices.ContainsFunc(accounts, func(a Account) bool { return !a.Suspended && a.Rounds.FinishedStart.Before(before) }), nil
}

// report tells UpToDate when the last finished round ended of the account whose one ended
// first. It is now if there is no account that a round can be made of, because PullCue
// misses nothing then.
func (p *Poller) report(ctx context.Context) error {
	if p.upToDate == nil || ctx.Err() != nil {
		return nil
	}
	accounts, _, err := p.Accounts(ctx)
	if err != nil {
		return fmt.Errorf("reading the records of rounds: %w", err)
	}
	oldest := p.now()
	for _, a := range accounts {
		if !a.Suspended && a.Rounds.FinishedAt.Before(oldest) {
			oldest = a.Rounds.FinishedAt
		}
	}
	p.upToDate(oldest)
	return nil
}

// served is an installation that PullCue serves, as this copy last listed it.
type served struct {
	inst    githubapp.Installation
	resumed time.Time
}

// serve notes the installations that a run has listed, once each has its record of rounds.
func (p *Poller) serve(insts []githubapp.Installation) {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := make(map[records.InstallationID]served, len(insts))
	for _, inst := range insts {
		s := p.served[records.InstallationID(inst.ID)]
		if s.inst.Suspended() && !inst.Suspended() {
			s.resumed = p.now()
		}
		s.inst = inst
		now[records.InstallationID(inst.ID)] = s
	}
	p.served = now
}
