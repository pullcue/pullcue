// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
)

// uninstallInterval is how often PullCue looks for installations on other
// accounts after the first time, at startup. An alert about one waits for longer
// than this, so that it is raised only once PullCue has tried.
const uninstallInterval = 5 * time.Minute

// uninstallTimeout is how long removing one installation and recording it may take,
// once begun.
const uninstallTimeout = 15 * time.Second

// uninstaller removes PullCue's GitHub App from the accounts that do not own it.
// One PullCue serves one account, unless an enterprise owns the app.
type uninstaller struct {
	gh  *githubapp.App
	db  *records.DB
	now func() time.Time
	log *slog.Logger
}

// outcome is what an uninstaller found an installation to be.
type outcome int

const (
	// nothing means that there is no such installation, or that PullCue could
	// not tell whose it is. It is left alone.
	nothing outcome = iota
	// served means that PullCue serves the installation's account.
	served
	// foreign means that the installation is on an account that does not own the
	// app. It has been removed, unless there is an error too.
	foreign
)

// remove removes the installation with the given ID, which a webhook or a browser
// named, unless PullCue serves its account. It goes by what GitHub says of the
// installation, and by nothing else that the webhook or the browser said.
func (u *uninstaller) remove(ctx context.Context, installation int64) (githubapp.Installation, outcome, error) {
	inst, ok, err := u.gh.Installation(ctx, installation)
	if err != nil {
		return inst, nothing, fmt.Errorf("reading the installation: %w", err)
	}
	if !ok {
		return inst, nothing, nil
	}
	o, err := u.removeFrom(ctx, inst)
	return inst, o, err
}

// removeFrom removes an installation, as GitHub gave it, unless PullCue serves its
// account. It reads who owns the app each time, because the owner held in memory
// is wrong once the app has been transferred. If GitHub does not say clearly who
// owns the app, or whose the installation is, nothing is removed.
//
// Several callers, or several copies of PullCue, may try the same installation.
// Only a caller whose call GitHub accepts logs it and writes the record, which is
// usually one of them. If GitHub's answer is lost or the store fails, there is no
// record.
func (u *uninstaller) removeFrom(ctx context.Context, inst githubapp.Installation) (outcome, error) {
	if inst.ID == 0 || inst.Account.ID == 0 {
		return nothing, nil
	}
	owner, one, err := u.owner(ctx)
	if err != nil {
		return nothing, err
	}
	if !one || inst.Account.ID == owner.ID {
		return served, nil
	}
	account := inst.Account.Name()
	// Once begun, it is finished even if the browser that asked goes away.
	// Otherwise the app would be gone with no log line and no record.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), uninstallTimeout)
	defer cancel()
	removed, err := u.gh.Uninstall(ctx, inst.ID)
	if err != nil {
		return foreign, fmt.Errorf("uninstalling the GitHub App from %s: %w", account, err)
	}
	if !removed {
		return foreign, nil
	}
	u.log.Warn("GitHub App uninstalled from an account that does not own it, because PullCue serves only the account that does",
		"account", account, "account_id", inst.Account.ID, "installation", inst.ID, "owner", owner.Login)
	rec := records.Uninstalled{Installation: records.InstallationID(inst.ID), AccountID: records.GitHubUserID(inst.Account.ID),
		Login: account, At: u.now()}
	if err := u.db.CreateUninstalled(ctx, rec); err != nil {
		u.log.Warn("could not record that the GitHub App was uninstalled", "account", account, "installation", inst.ID, "err", err)
	}
	return foreign, nil
}

// owner asks GitHub which account owns the app. one is false if an enterprise
// does: PullCue then serves every installation.
func (u *uninstaller) owner(ctx context.Context) (owner githubapp.Account, one bool, err error) {
	reg, err := u.gh.Registration(ctx)
	if err != nil {
		return owner, false, fmt.Errorf("reading who owns the GitHub App: %w", err)
	}
	return reg.OneOwner()
}

// sweep removes every installation on an account PullCue does not serve. It finds
// those made while PullCue was stopped, and those whose webhook was lost. It tries
// each, and returns the errors together. For an enterprise's app it does nothing.
func (u *uninstaller) sweep(ctx context.Context) error {
	owner, one, err := u.owner(ctx)
	if err != nil || !one {
		return err
	}
	all, err := u.gh.Installations(ctx)
	if err != nil {
		return fmt.Errorf("listing the installations: %w", err)
	}
	var errs []error
	for _, inst := range all {
		if inst.Account.ID == owner.ID {
			continue
		}
		if _, err := u.removeFrom(ctx, inst); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
