// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package setup

import (
	"context"
	"errors"
	"time"

	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
)

// Progress reads and writes the record of what was done on the setup page.
type Progress interface {
	SetupProgress(ctx context.Context, now time.Time) (p records.SetupProgress, found bool, err error)
	PutSetupProgress(ctx context.Context, p records.SetupProgress, now time.Time) error
}

// A page that changed the progress waits for it to be saved, so that what it
// says was done is kept before it says so. It waits for at most progressWait,
// because setup goes on without a store that does not answer. progressTimeout
// bounds each read and each write itself. Only a test changes progressWait.
var progressWait = 3 * time.Second

const progressTimeout = 10 * time.Second

// progressParts says which parts of the progress this run has changed.
type progressParts struct{ github, unchecked, slack, check bool }

// progressSave is the saving of the progress that is under way. done is
// closed once it has ended, and pages wait for that no longer than until.
type progressSave struct {
	done  chan struct{}
	until time.Time
}

// keepProgress writes the progress to the data store if this run changed it
// since it was last written. The first time the store is open, it reads what
// was kept there before. Without a store, or if either fails, the progress is
// only in memory, and the next call tries again. Both go on if the page stops
// waiting, as it does when ctx ends.
func (w *Wizard) keepProgress(ctx context.Context) {
	w.mu.Lock()
	if w.store == nil || w.saving == nil && w.progressRead && !w.unsaved {
		w.mu.Unlock()
		return
	}
	if w.saving == nil {
		w.saving = &progressSave{done: make(chan struct{}), until: time.Now().Add(progressWait)}
		go w.saveProgress(context.WithoutCancel(ctx), w.store, w.saving.done)
	}
	done, wait := w.saving.done, time.NewTimer(time.Until(w.saving.until))
	w.mu.Unlock()
	defer wait.Stop()
	select {
	case <-done:
	case <-wait.C:
	case <-ctx.Done():
	}
}

// saveProgress reads the progress if that was not done, and writes it until
// no change is missing or one of the two fails. Only one runs at a time, so an
// older picture never replaces a newer one. It closes done when it ends.
func (w *Wizard) saveProgress(ctx context.Context, store Progress, done chan struct{}) {
	defer close(done)
	w.mu.Lock()
	defer w.mu.Unlock()
	defer func() { w.saving = nil }()
	// step runs one read or write without the lock.
	step := func(do func(context.Context) error) error {
		w.saving.until = time.Now().Add(progressWait)
		w.mu.Unlock()
		defer w.mu.Lock()
		ctx, cancel := context.WithTimeout(ctx, progressTimeout)
		defer cancel()
		return do(ctx)
	}
	if !w.progressRead {
		var kept records.SetupProgress
		err := step(func(ctx context.Context) (err error) {
			kept, _, err = store.SetupProgress(ctx, w.d.Now())
			return err
		})
		if err != nil {
			w.d.Log.Warn("setup progress could not be read", "err", err)
			// Writing over a record that could not be asked for would lose what
			// it holds. One that cannot be decoded is as good as none.
			if !errors.Is(err, records.ErrSetupProgressUnreadable) {
				return
			}
		}
		w.adoptProgress(kept)
	}
	for w.unsaved {
		p := w.progress
		w.unsaved = false
		if err := step(func(ctx context.Context) error { return store.PutSetupProgress(ctx, p, w.d.Now()) }); err != nil {
			w.d.Log.Warn("setup progress could not be saved", "err", err)
			w.unsaved = true
			return
		}
	}
}

// adoptProgress puts what was kept in the data store beside what this run has
// changed, which stands. If this run created a GitHub App before it could read
// what was kept, the kept one was replaced without PullCue knowing of it, and
// becomes an earlier app here. The caller holds w.mu.
func (w *Wizard) adoptProgress(kept records.SetupProgress) {
	w.progressRead = true
	github, slack := kept.GitHubApp != nil || !kept.UncheckedInstallAt.IsZero(), kept.SlackApp != nil || kept.SlackCheck != nil
	if github || slack {
		w.d.Log.Info("read the setup progress that is kept in the data store", "github_kept", github, "slack_kept", slack)
	}
	if !w.changed.github {
		w.progress.GitHubApp, w.progress.EarlierGitHubApps = kept.GitHubApp, kept.EarlierGitHubApps
	} else {
		current := w.progress.GitHubApp.ID
		w.setEarlier(joinEarlier(current, w.progress.EarlierGitHubApps, w.replacedApp(kept.GitHubApp, current), kept.EarlierGitHubApps))
	}
	if !w.changed.unchecked {
		w.progress.UncheckedInstallAt = kept.UncheckedInstallAt
	}
	if !w.changed.slack {
		w.progress.SlackApp = kept.SlackApp
	}
	if !w.changed.check {
		w.progress.SlackCheck = kept.SlackCheck
	}
}

// The functions below change one part of the progress. Each puts a new part
// in place of the old one, which a save may be reading. The caller calls
// keepProgress afterwards, without the lock.

// setGitHubApp replaces the GitHub App. The caller holds w.mu.
func (w *Wizard) setGitHubApp(a records.SetupGitHubApp) {
	w.progress.GitHubApp = &a
	w.changed.github, w.unsaved = true, true
}

// setEarlier replaces the earlier GitHub Apps. The caller holds w.mu.
func (w *Wizard) setEarlier(apps []records.SetupEarlierApp) {
	w.progress.EarlierGitHubApps = apps
	w.unsaved = true
}

// setUnchecked replaces when an app was installed or registered by hand that
// PullCue cannot check, which is zero for never. The caller holds w.mu.
func (w *Wizard) setUnchecked(at time.Time) {
	w.progress.UncheckedInstallAt = at
	w.changed.unchecked, w.unsaved = true, true
}

// setSlackApp replaces the Slack App. The caller holds w.mu.
func (w *Wizard) setSlackApp(a records.SetupSlackApp) {
	w.progress.SlackApp = &a
	w.changed.slack, w.unsaved = true, true
}

// setSlackCheck replaces the check of two tokens typed in by hand, or removes
// it if c is nil. The caller holds w.mu.
func (w *Wizard) setSlackCheck(c *records.SetupSlackCheck) {
	w.progress.SlackCheck = c
	w.changed.check, w.unsaved = true, true
}

// changeGitHubApp makes a change to the GitHub App, if it is the one with
// this ID. The caller holds w.mu.
func (w *Wizard) changeGitHubApp(id int64, change func(*records.SetupGitHubApp)) {
	if a := w.progress.GitHubApp; a != nil && a.ID == id {
		changed := *a
		change(&changed)
		w.setGitHubApp(changed)
	}
}

// changeSlackApp makes a change to the Slack App, if it is the one with this
// ID. The caller holds w.mu.
func (w *Wizard) changeSlackApp(id string, change func(*records.SetupSlackApp)) {
	if a := w.progress.SlackApp; a != nil && a.ID == id {
		changed := *a
		change(&changed)
		w.setSlackApp(changed)
	}
}

// nowUTC is the time to keep for something done now, in UTC.
func (w *Wizard) nowUTC() time.Time { return w.d.Now().UTC() }

// keptInstalls is what is kept of the installations a check found. Why
// repositories could not be counted is not kept.
func keptInstalls(found []githubapp.InstallationCheck) []records.SetupInstall {
	var installs []records.SetupInstall
	for _, f := range found {
		in := records.SetupInstall{Login: f.Account.Login, Suspended: f.Suspended()}
		if f.RepositoriesErr == nil && !in.Suspended {
			n := f.Repositories
			in.Repositories = &n
		}
		installs = append(installs, in)
	}
	return installs
}

// kept is what is kept of where a bot connects.
func (c connection) kept() records.SetupConnection {
	k := records.SetupConnection{Name: c.Workspace, Organization: c.Kind == kindOrganization}
	if c.Bot != nil {
		k.Bot = c.Bot.Text
	}
	return k
}

// tokenCheck is what is kept of the check of a new Slack App's tokens.
func (r *slackRun) tokenCheck() records.SetupTokenCheck {
	switch {
	case r.trouble == nil:
		return records.SetupTokensPassed
	case r.trouble.Found:
		return records.SetupTokensProblem
	default:
		return records.SetupTokensNotChecked
	}
}
