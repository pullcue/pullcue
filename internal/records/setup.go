// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package records

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/pullcue/pullcue/internal/store"
)

// SetupProgress is what was done on the setup page, kept so that a restart
// does not lose it. It has one part for each step of setup, which says that a
// person went through the step, when, and how far. Every time in it is zero
// for something that has not happened.
//
// It holds facts and never a secret: no credential, token, code or state, and
// no text that GitHub or Slack sent other than a name. TestSetupProgressFields
// lists every field it stores.
type SetupProgress struct {
	// GitHubApp is the GitHub App created on the setup page, or nil.
	GitHubApp *SetupGitHubApp `json:"github_app,omitempty"`
	// EarlierGitHubApps are the GitHub Apps created on the setup page before
	// the current one, newest first, so that PullCue can say they still
	// exist. At most EarlierAppsKept are kept.
	EarlierGitHubApps []SetupEarlierApp `json:"earlier_github_apps,omitempty"`
	// UncheckedInstallAt is when there was last a sign of a GitHub App that
	// PullCue held no key to check: GitHub sent a signed-in browser back after
	// an installation, or someone marked the block of one registered by hand
	// as saved.
	UncheckedInstallAt time.Time `json:"unchecked_install_at,omitzero"`
	// SlackApp is the Slack App created on the setup page, or nil.
	SlackApp *SetupSlackApp `json:"slack_app,omitempty"`
	// SlackCheck is the last check that passed of two Slack tokens typed in
	// by hand, or nil.
	SlackCheck *SetupSlackCheck `json:"slack_check,omitempty"`
}

// SetupGitHubApp is a GitHub App created on the setup page.
type SetupGitHubApp struct {
	ID int64 `json:"id"`
	// Name is its name, Slug its name in addresses on GitHub, and Owner the
	// login of the account that owns it.
	Name      string    `json:"name"`
	Slug      string    `json:"slug"`
	Owner     string    `json:"owner"`
	CreatedAt time.Time `json:"created_at"`
	// SavedAt is when its secrets were marked as saved.
	SavedAt time.Time `json:"saved_at,omitzero"`
	// Installs are the accounts the last check of its installations found it
	// installed on, and CheckedAt when that check was made.
	Installs  []SetupInstall `json:"installs,omitempty"`
	CheckedAt time.Time      `json:"checked_at,omitzero"`
	// Deleted is whether GitHub last said that it knows no such app.
	Deleted bool `json:"deleted,omitempty"`
}

// EarlierAppsKept is how many earlier GitHub Apps the setup progress keeps.
const EarlierAppsKept = 5

// SetupEarlierApp is a GitHub App created on the setup page and then replaced
// by another one. Facts only, as for the current app.
type SetupEarlierApp struct {
	ID int64 `json:"id"`
	// Name is its name, Slug its name in addresses on GitHub, and Owner the
	// login of the account that owns it.
	Name      string    `json:"name"`
	Slug      string    `json:"slug"`
	Owner     string    `json:"owner"`
	CreatedAt time.Time `json:"created_at"`
	// Deleted is whether GitHub said that it knows no such app.
	Deleted bool `json:"deleted,omitempty"`
}

// SetupInstall is one account a GitHub App is installed on.
type SetupInstall struct {
	Login string `json:"login"`
	// Repositories is how many repositories the installation covers, or nil
	// if they could not be counted.
	Repositories *int `json:"repositories,omitempty"`
	Suspended    bool `json:"suspended,omitempty"`
}

// SetupSlackApp is a Slack App created on the setup page.
type SetupSlackApp struct {
	ID string `json:"id"`
	// Workspace is the domain of the workspace it belongs to, such as
	// "example" for example.slack.com.
	Workspace   string    `json:"workspace"`
	CreatedAt   time.Time `json:"created_at"`
	InstalledAt time.Time `json:"installed_at,omitzero"`
	// SavedAt is when its secrets were marked as saved.
	SavedAt time.Time `json:"saved_at,omitzero"`
	// TokenCheck is what the check of its two tokens came to once it was
	// installed, and Connection where its bot connects if they passed.
	TokenCheck SetupTokenCheck  `json:"token_check,omitempty"`
	Connection *SetupConnection `json:"connection,omitempty"`
}

// SetupTokenCheck is what the check of a new Slack App's tokens came to.
type SetupTokenCheck string

// What a check of the tokens can come to.
const (
	SetupTokensPassed     SetupTokenCheck = "passed"
	SetupTokensProblem    SetupTokenCheck = "problem"
	SetupTokensNotChecked SetupTokenCheck = "not_checked"
)

// SetupConnection is where a Slack bot connects.
type SetupConnection struct {
	// Name is the name of the workspace, or of the organisation if
	// Organization is true.
	Name         string `json:"name,omitempty"`
	Organization bool   `json:"organization,omitempty"`
	// Bot is the bot's name.
	Bot string `json:"bot,omitempty"`
}

// SetupSlackCheck is a check that passed of two Slack tokens typed in by
// hand.
type SetupSlackCheck struct {
	PassedAt   time.Time       `json:"passed_at"`
	Connection SetupConnection `json:"connection"`
	// AppID is the Slack App the tokens belong to, or empty if Slack did not
	// say.
	AppID string `json:"app_id,omitempty"`
	// SavedAt is when the two tokens were marked as saved.
	SavedAt time.Time `json:"saved_at,omitzero"`
}

const (
	setupPrefix      = "setup/"
	setupProgressKey = setupPrefix + "progress"
)

// setupProgressLife is how long the setup progress is kept after it was last
// written.
const setupProgressLife = 30 * 24 * time.Hour

// ErrSetupProgressUnreadable is the error for a setup progress that is there
// and cannot be decoded, as opposed to a store that could not be asked.
var ErrSetupProgressUnreadable = errors.New("the setup progress is not in a form this release can read")

// SetupProgress reads the setup progress. found is false if there is none, or
// if it had expired by now: setup mode does not run the sweep that deletes
// expired records.
func (db *DB) SetupProgress(ctx context.Context, now time.Time) (p SetupProgress, found bool, err error) {
	r, err := db.s.Get(ctx, setupProgressKey)
	if errors.Is(err, store.ErrNotFound) {
		return SetupProgress{}, false, nil
	}
	if err != nil {
		return SetupProgress{}, false, err
	}
	if r.Expires.Before(now) {
		return SetupProgress{}, false, nil
	}
	if err := decode(setupProgressKey, r, &p); err != nil {
		return SetupProgress{}, false, fmt.Errorf("%w: %w", ErrSetupProgressUnreadable, err)
	}
	return p, true, nil
}

// PutSetupProgress writes the setup progress, replacing any there, and keeps
// it for 30 days from now.
func (db *DB) PutSetupProgress(ctx context.Context, p SetupProgress, now time.Time) error {
	r, err := record(setupProgressKey, p)
	if err != nil {
		return err
	}
	r.Expires = now.Add(setupProgressLife)
	_, err = db.s.Put(ctx, r)
	return err
}
