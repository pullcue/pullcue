// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package poll

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/pullcue/pullcue/internal/records"
)

// Once a day, what is stored about pull requests is compared with GitHub's lists of
// installations and of repositories, and what is stored about one that has gone is
// deleted. Its webhook does that at once. This is for a webhook that was lost, for one
// whose deletion failed part way, and for what a pass wrote after the deletion.
//
// A wrong deletion would have PullCue tell people again what they have been told. So a
// list only finds what may have gone, and GitHub is then asked about each by its ID. An
// error of any kind deletes nothing.

const (
	// compareAgain is how long after a comparison that failed it is made again. Each reads
	// every record of a pull request of the installation, which can cost money.
	compareAgain = 4 * time.Hour
	// compareLimit is how long a comparison can take, because the rounds wait meanwhile.
	// What it has not deleted by then is left for the next one.
	compareLimit = Interval
)

// due reports whether what is stored about an installation is to be compared. A time that
// a wrong clock put far in the future does not count. What was stored as another GitHub
// App is never compared, because GitHub would say of all of it that it does not exist.
func (p *Poller) due(r records.Rounds) bool {
	left := r.CompareAt.Sub(p.now())
	return r.App == p.app && (left <= 0 || left > records.CompareEvery+compareAgain)
}

// compared gives the time of the comparison after one that has ended with err.
func (p *Poller) compared(err error) time.Time {
	if err != nil {
		return p.now().Add(compareAgain)
	}
	return p.now().Add(records.CompareEvery)
}

// compareRepositories compares the repositories that something is stored about with those
// that the installation covers, if that is due. It comes after the round's work and does
// not keep the round from finishing. A stop or a lost claim leaves it due.
func (r *round) compareRepositories(ctx context.Context, e ending) {
	if !r.due(r.record) || MeaningOf(e.err) == Gone || r.allowances.Held(r.inst.ID, r.now()) != nil {
		return
	}
	limited, cancel := context.WithTimeout(ctx, compareLimit)
	defer cancel()
	err := r.deleteGone(limited)
	if ctx.Err() != nil {
		return
	}
	r.record.CompareAt = r.compared(err)
	if err != nil {
		r.log.Warn("could not compare what is stored about an account's repositories with GitHub's list of them; trying again later",
			append(about(r.inst), "next_in", compareAgain, "err", err)...)
		return
	}
	r.log.Debug("compared what is stored about an account's repositories with GitHub's list of them", about(r.inst)...)
}

// deleteGone deletes what is stored about the pull requests of each repository that has
// left the installation.
//
// The store is read before GitHub, so a repository that joins meanwhile is not among those
// compared. The list can be behind, or skip a repository when another is removed while its
// pages are read. So GitHub is asked which installation covers each that the list lacks,
// and that answer decides. Reading the repository would not do, because an installation
// can read every public one.
func (r *round) deleteGone(ctx context.Context) error {
	gone, err := r.db.RepositoriesOf(ctx, r.record.Installation)
	if err != nil {
		return fmt.Errorf("reading which repositories something is stored about: %w", err)
	}
	if len(gone) == 0 {
		return nil
	}
	if err := r.ask(func() error {
		repos, err := r.github.Repositories(ctx, r.inst.ID)
		for _, repo := range repos {
			delete(gone, records.RepositoryID(repo.ID))
		}
		return err
	}); err != nil {
		return fmt.Errorf("listing the repositories: %w", err)
	}
	// The order is another one each time, so that comparisons that are cut short get to all
	// of them in the end.
	for id, name := range gone {
		if covered, err := r.coversNow(ctx, int64(id)); err != nil {
			return err
		} else if covered {
			continue
		}
		if err := r.checkClaim(ctx); err != nil {
			return err
		}
		if err := r.db.DeleteRepository(ctx, r.record.Installation, id); err != nil {
			return fmt.Errorf("deleting what is stored about the repository %d: %w", id, err)
		}
		r.log.Info("a repository has left an account's installation, so its pull requests are forgotten", append(about(r.inst), "repository", name, "repository_id", int64(id))...)
	}
	return nil
}

// compareInstallation asks GitHub for an installation that is not among those that PullCue
// serves, if that is due, and deletes what is stored about it if there is none. One that
// exists can be on an account that does not own the GitHub App any more. PullCue uninstalls
// itself from there, and the next comparison then finds that it has gone. An error means
// that the record of rounds could not be written.
func (p *Poller) compareInstallation(ctx context.Context, last records.Rounds) error {
	if !p.due(last) {
		return nil
	}
	claim, claimed, err := p.claim(ctx, last, p.now())
	if err != nil || !claimed {
		return err
	}
	gone, lost := false, false
	p.whileClaimed(ctx, claim, func(working context.Context, _ func()) {
		limited, cancel := context.WithTimeout(working, compareLimit)
		defer cancel()
		gone, err = p.deleteIfGone(limited, claim)
		if lost = errors.Is(err, records.ErrConflict); lost || working.Err() != nil {
			// The claim is lost, or PullCue is shutting down.
			return
		}
		claim.CompareAt = p.compared(err)
		if err != nil {
			p.log.Warn("could not find out whether an installation of the GitHub App has gone, or could not delete all that is stored about one that has; trying again later",
				"installation", int64(claim.Installation), "next_in", compareAgain, "err", err)
		}
	})
	if gone || lost {
		return nil
	}
	writing, cancel := Unstopped(ctx)
	defer cancel()
	if err := p.db.EndRound(writing, claim, false, p.now()); err != nil && !errors.Is(err, records.ErrConflict) {
		return err
	}
	return nil
}

// deleteIfGone deletes what is stored about an installation if GitHub has none with its ID.
func (p *Poller) deleteIfGone(ctx context.Context, claim records.Rounds) (gone bool, err error) {
	exists, err := p.github.InstallationExists(ctx, int64(claim.Installation))
	if err != nil || exists {
		return false, err
	}
	repos, err := p.db.RepositoriesOf(ctx, claim.Installation)
	if err != nil {
		return false, fmt.Errorf("reading which repositories something is stored about: %w", err)
	}
	if err := p.db.CheckRound(ctx, claim); err != nil {
		return false, err
	}
	if err := p.db.DeleteInstallation(ctx, claim.Installation); err != nil {
		return false, fmt.Errorf("deleting what is stored about the installation: %w", err)
	}
	attrs := []any{"installation", int64(claim.Installation)}
	if len(repos) == 0 {
		// Its webhook had come, and nothing was written after that.
		p.log.Debug("an installation of the GitHub App has gone, and nothing was left of its pull requests", attrs...)
		return true, nil
	}
	for _, name := range repos {
		if account, _, ok := strings.Cut(name, "/"); ok {
			attrs = append(attrs, "account", account)
			break
		}
	}
	p.log.Info("the GitHub App is not installed in an account any more, so its pull requests are forgotten", append(attrs, "repositories", len(repos))...)
	return true, nil
}

// sayOnce logs a warning about a record of rounds once since the start.
func (p *Poller) sayOnce(key, msg string, attrs ...any) {
	if !p.said[key] {
		p.said[key] = true
		p.log.Warn(msg, attrs...)
	}
}
