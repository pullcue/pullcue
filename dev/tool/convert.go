// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"
	"time"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/settings"
	"github.com/pullcue/pullcue/internal/store"
)

// oldSubsPrefix is where an older PullCue kept a chat user's subscriptions,
// as <tenant>/<user>/<repository ID>.
const oldSubsPrefix = "subscriptions/"

// oldSub is a subscription as an older PullCue stored it.
type oldSub struct {
	RepositoryID       records.RepositoryID `json:"repository_id"`
	RepositoryName     string               `json:"repository_name"`
	State              string               `json:"state"`
	ReviewsComplete    bool                 `json:"reviews_complete"`
	ChangesRequested   bool                 `json:"changes_requested"`
	ChecksFailed       bool                 `json:"checks_failed"`
	RequiredChecksOnly bool                 `json:"required_checks_only"`
	WorkflowFailed     bool                 `json:"workflow_failed"`
	RequireLabels      []string             `json:"require_labels"`
	ExcludeLabels      []string             `json:"exclude_labels"`
	IgnoreChecks       []string             `json:"ignore_checks"`
	IgnoreWorkflows    []string             `json:"ignore_workflows"`
	ChangedAt          time.Time            `json:"changed_at"`
}

// personRepo is the subscription as a person's repository. A box that was off
// is set for the repository, and one that was on follows the person's
// defaults, which start with every box ticked. So it is right until the person
// changes their defaults. A repository that was turned down keeps none of its
// settings, since turning it on again would put them back to the defaults.
func (s oldSub) personRepo(id records.GitHubUserID, d records.DeliveryName) (records.PersonRepo, error) {
	r := records.PersonRepo{Person: id, Repository: s.RepositoryID, RepositoryName: s.RepositoryName,
		Filters: settings.DefaultFilters(), ChangedAt: s.ChangedAt}
	switch s.State {
	case "declined":
		r.State = records.RepoIgnored
	case "subscribed":
		r.State = records.RepoOn
		r.Filters = records.RepoFilters{RequiredChecksOnly: s.RequiredChecksOnly, RequireLabels: s.RequireLabels,
			ExcludeLabels: s.ExcludeLabels, IgnoreChecks: s.IgnoreChecks, IgnoreWorkflows: s.IgnoreWorkflows}
		off := records.Boxes{}
		for k, on := range map[records.Kind]bool{settings.ReviewsComplete: s.ReviewsComplete, settings.ChangesRequested: s.ChangesRequested,
			settings.ChecksFailed: s.ChecksFailed, settings.WorkflowFailed: s.WorkflowFailed} {
			if !on {
				off[k] = false
			}
		}
		r.Boxes = map[records.DeliveryName]records.Boxes{d: off}
	default:
		return r, fmt.Errorf("the state %q is not one a subscription had", s.State)
	}
	return r, nil
}

// convertSubs copies each chat user's old subscriptions to each GitHub account
// they have linked, as settings of the delivery d. A repository the account
// has a record for keeps it, so running it again changes nothing. One that was
// offered and not answered is not copied, so that PullCue offers it again: the
// old offer's buttons do nothing now. The old records are left as they are.
func convertSubs(ctx context.Context, st store.Store, db *records.DB, svc *settings.Service, d records.DeliveryName, out io.Writer) error {
	recs, err := st.List(ctx, oldSubsPrefix)
	if err != nil {
		return err
	}
	for _, rec := range recs {
		user, err := oldSubUser(rec.Key)
		if err != nil {
			return err
		}
		var s oldSub
		if err := json.Unmarshal(rec.Value, &s); err != nil {
			return fmt.Errorf("reading %s: %w", rec.Key, err)
		}
		if s.State == "offered" {
			if _, err := fmt.Fprintf(out, "%s: offered and not answered, so it is not copied, and PullCue offers it again\n", rec.Key); err != nil {
				return err
			}
			continue
		}
		accounts, err := svc.Accounts(ctx, user)
		if err != nil {
			return err
		}
		if len(accounts) == 0 {
			if _, err := fmt.Fprintf(out, "%s: no GitHub account is linked, so it is not copied\n", rec.Key); err != nil {
				return err
			}
		}
		for _, a := range accounts {
			// This stores the person, with the delivery, if they have no
			// record yet.
			if _, err := svc.ReadRepository(ctx, a, 0); err != nil {
				return err
			}
			r, err := s.personRepo(a.ID, d)
			if err != nil {
				return fmt.Errorf("reading %s: %w", rec.Key, err)
			}
			did := "copied, " + string(r.State)
			if _, err := db.CreatePersonRepo(ctx, r); errors.Is(err, records.ErrConflict) {
				did = "has a record already, which is kept"
			} else if err != nil {
				return err
			}
			if _, err := fmt.Fprintf(out, "%s to %s (%d): %s\n", rec.Key, a.Login, a.ID, did); err != nil {
				return err
			}
		}
	}
	_, err = fmt.Fprintf(out, "%d old records read and left in place\n", len(recs))
	return err
}

// oldSubUser reads the chat user from an old subscription's key.
func oldSubUser(key string) (chat.User, error) {
	parts := strings.Split(strings.TrimPrefix(key, oldSubsPrefix), "/")
	if len(parts) != 3 {
		return chat.User{}, fmt.Errorf("the key %q is not a subscription's", key)
	}
	tenant, errT := url.PathUnescape(parts[0])
	id, errU := url.PathUnescape(parts[1])
	if err := errors.Join(errT, errU); err != nil {
		return chat.User{}, fmt.Errorf("the key %q is not a subscription's: %w", key, err)
	}
	return chat.User{Tenant: tenant, ID: id}, nil
}

// removeSubs deletes every old subscription, copied or not.
func removeSubs(ctx context.Context, st store.Store, out io.Writer) error {
	recs, err := st.List(ctx, oldSubsPrefix)
	if err != nil {
		return err
	}
	for _, rec := range recs {
		if err := st.Delete(ctx, rec.Key); err != nil {
			return err
		}
	}
	_, err = fmt.Fprintf(out, "removed %d old records, with any that were not copied\n", len(recs))
	return err
}

// earlierPrefixes are where a build from before the first release kept what it
// knew of pull requests and what it had sent about them. The pull requests come
// last: while there is one, the store counts as an earlier build's, so that a
// removal which stopped part way can be made again.
var earlierPrefixes = []string{"posts/", "sent/", "late/", "heads/", "merges/", "prs/"}

// removePRs removes the records about pull requests from a store that a build
// from before the first release used, so that PullCue can use it. Links, people's
// settings and rules stay as they are. Any other store is left alone.
func removePRs(ctx context.Context, st store.Store, out io.Writer) error {
	db := records.New(st)
	err := db.OpenFormat(ctx)
	if err == nil {
		_, err = fmt.Fprintln(out, "this data store is not from an earlier build, so nothing was removed")
		return err
	}
	if !errors.Is(err, records.ErrEarlier) {
		return err
	}
	removed := 0
	for _, prefix := range earlierPrefixes {
		recs, err := st.List(ctx, prefix)
		if err != nil {
			return err
		}
		for _, r := range recs {
			if err := st.Delete(ctx, r.Key); err != nil {
				return err
			}
			removed++
		}
	}
	// It has none of an earlier build's records now, and is given the format.
	if err := db.OpenFormat(ctx); err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "removed %d records about pull requests, and PullCue can use the data store now\n", removed)
	return err
}
