// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package records

import (
	"context"
	"time"
)

const uninstalledPrefix = "uninstalled/"

// UninstalledLife is how long PullCue keeps the record of an installation it
// removed.
const UninstalledLife = 30 * 24 * time.Hour

func uninstalledKey(id InstallationID) string { return uninstalledPrefix + id.String() }

// Uninstalled is the record of an installation of the GitHub App that PullCue
// removed, because it was on an account that does not own the app. With it, the
// page GitHub sends the installer to can name the account once the installation
// is gone.
type Uninstalled struct {
	Installation InstallationID `json:"installation"`
	// AccountID and Login are the account the app was installed on. An
	// enterprise has no login, and Login is then its slug.
	AccountID GitHubUserID `json:"account_id"`
	Login     string       `json:"login"`
	// At is when PullCue removed it.
	At time.Time `json:"at"`
}

// CreateUninstalled records a removed installation for UninstalledLife from u.At.
// A record that is there already is left as it is.
func (db *DB) CreateUninstalled(ctx context.Context, u Uninstalled) error {
	return db.createIfAbsent(ctx, uninstalledKey(u.Installation), u, u.At.Add(UninstalledLife))
}

// Uninstalled reads the record of a removed installation. found is false if there
// is none.
func (db *DB) Uninstalled(ctx context.Context, id InstallationID) (u Uninstalled, found bool, err error) {
	found, err = db.get(ctx, uninstalledKey(id), &u)
	return u, found, err
}
