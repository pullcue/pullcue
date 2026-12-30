// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package githubapp

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

// searchPages is how many pages of 100 GitHub gives of one search. After them it says
// that there are no more, whatever the number of results.
const searchPages = 10

// PullRequestSearch is what Client.SearchPullRequests found.
type PullRequestSearch struct {
	// PullRequests are in GitHub's order, by and large the last updated first. No pull
	// request is in it twice.
	PullRequests []FoundPullRequest
	// Hidden counts the results that GitHub gave without saying which pull request each
	// is, because the installation may not see it. If GitHub refuses the installation a
	// whole account in this way, all of its results are here. One can be counted twice.
	Hidden int
	// Crowded are the seconds in which so many pull requests were updated that some of
	// them may be missing: about as many as the 1,000 results that a search gives.
	Crowded []time.Time
}

// FoundPullRequest is what a search says of one pull request.
type FoundPullRequest struct {
	RepositoryID int64
	// Owner and Name are the repository's present name.
	Owner, Name string
	Number      int
	State       PRState
	// UpdatedAt is when GitHub says it was last changed. A finished check does not
	// change it.
	UpdatedAt time.Time
	// MergedAt is set once the pull request has merged, and ClosedAt once it has closed
	// or merged.
	MergedAt   time.Time
	ClosedAt   time.Time
	BaseBranch string
	HeadSHA    string
	// FailedChecks is how many checks have failed on the head commit: the check runs and
	// commit statuses for which Check.Failed is true.
	FailedChecks int
}

// SearchPullRequests lists the pull requests of an account, a user's or an
// organisation's, that were updated at since or later. It asks GitHub's search, which
// was seen to know of a change after 8 to 10 seconds, and which also gives those of the
// account's public repositories that the installation does not cover. If there is no
// account of the name, as after a rename, it finds nothing and gives no error.
//
// If a call fails, the error comes with what the calls before it found, which are the
// pull requests that were updated last.
//
// A search gives 1,000 results, so more are asked for in stretches of time, each up to
// where the one before ended. A pull request that is updated meanwhile leaves the
// stretch that it was in, and can take the place of another there, which is then missing.
func (c *Client) SearchPullRequests(ctx context.Context, account string, since time.Time) (PullRequestSearch, error) {
	var found PullRequestSearch
	if !accountLogin.MatchString(account) {
		return found, fmt.Errorf("%q is no name of a GitHub account, so its pull requests cannot be searched for", account)
	}
	type key struct {
		repository int64
		number     int
	}
	seen := map[key]bool{}
	// GitHub's times are whole seconds.
	since = since.UTC().Truncate(time.Second)
	updated := ">=" + searchTime(since)
	// until is the end of the stretch, or zero for the first, which has none.
	var until time.Time
	for {
		stretch, whole, err := c.searchStretch(ctx, "user:"+account+" is:pr updated:"+updated+" sort:updated-desc")
		var times []time.Time
		for _, n := range stretch {
			if n.hidden() {
				found.Hidden++
				continue
			}
			p := n.pullRequest()
			times = append(times, p.UpdatedAt)
			if k := (key{p.RepositoryID, p.Number}); !seen[k] {
				seen[k] = true
				found.PullRequests = append(found.PullRequests, p)
			}
		}
		if err != nil || whole {
			return found, err
		}
		if len(times) == 0 {
			return found, errors.New("GitHub gave as many results as it does for one search, and hid the pull request of each")
		}
		end := stretchEnd(times)
		if !until.IsZero() && !end.Before(until) {
			// The whole stretch is in its last second.
			found.Crowded = append(found.Crowded, until)
			end = until.Add(-time.Second)
		}
		if end.Before(since) {
			return found, nil
		}
		until = end
		updated = searchTime(since) + ".." + searchTime(until)
	}
}

// stretchEnd gives the time up to which the next stretch goes, from the update times of
// the results of one that did not reach the end.
//
// GitHub orders and limits the results by the time in its index. The time that it gives
// with a pull request is the present one, and was seen to be another for about 1 result
// in 25: later for most, and up to 10 minutes earlier for a few. So neither the last
// result nor the earliest tells where the stretch ended. The middle one of the last 100
// does, and the two stretches then have about 50 results in common.
func stretchEnd(times []time.Time) time.Time {
	last := slices.Clone(times[max(0, len(times)-100):])
	slices.SortFunc(last, time.Time.Compare)
	return last[len(last)/2]
}

// searchStretch reads the pages of one search, 1,000 results at most. whole is whether
// that is known to be all there are, which it is not after searchPages pages. If a page
// fails, the error comes with the results before it.
func (c *Client) searchStretch(ctx context.Context, search string) (results []*gqlFound, whole bool, err error) {
	vars := map[string]any{"search": search, "after": nil}
	for page := 1; ; page++ {
		var data struct {
			Search *struct {
				PageInfo gqlPageInfo `json:"pageInfo"`
				// Nodes can hold a null, for a pull request that GitHub does not show.
				Nodes []*gqlFound `json:"nodes"`
			} `json:"search"`
		}
		if err := c.query(ctx, "search_pull_requests", "SearchPullRequests", vars, &data); err != nil {
			return results, false, err
		}
		if data.Search == nil {
			return results, false, errors.New("GitHub gave neither the results of a search nor a reason")
		}
		results = append(results, data.Search.Nodes...)
		if page == searchPages {
			return results, false, nil
		}
		if !data.Search.PageInfo.HasNextPage {
			return results, true, nil
		}
		vars["after"] = data.Search.PageInfo.EndCursor
	}
}

// searchTime writes a time as GitHub's search reads it.
func searchTime(t time.Time) string { return t.Format(time.RFC3339) }

// accountLogin is what the login of a user or an organisation can be: letters, digits and
// hyphens, and an underscore in one that an enterprise manages. Anything else could
// change what a search asks for.
var accountLogin = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// hidesResult reports whether the error says only that the app may not see one result of
// a search. GitHub then gives null for it, also if it is the pull request's repository
// that is hidden.
func (m GraphQLMessage) hidesResult() bool {
	if m.Type != "FORBIDDEN" && m.Type != "NOT_FOUND" || len(m.Path) != 3 && len(m.Path) != 4 {
		return false
	}
	_, place := m.Path[2].(float64)
	return place && m.Path[0] == "search" && m.Path[1] == "nodes" && (len(m.Path) == 3 || m.Path[3] == "repository")
}

// gqlFound is a pull request as the SearchPullRequests query gives it.
type gqlFound struct {
	Number      int        `json:"number"`
	State       PRState    `json:"state"`
	UpdatedAt   time.Time  `json:"updatedAt"`
	MergedAt    *time.Time `json:"mergedAt"`
	ClosedAt    *time.Time `json:"closedAt"`
	BaseRefName string     `json:"baseRefName"`
	HeadRefOid  string     `json:"headRefOid"`
	Repository  *struct {
		DatabaseID    int64  `json:"databaseId"`
		NameWithOwner string `json:"nameWithOwner"`
	} `json:"repository"`
	// StatusCheckRollup is null if nothing has reported on the head commit.
	StatusCheckRollup *struct {
		Contexts struct {
			CheckRuns []gqlStateCount `json:"checkRunCountsByState"`
			Statuses  []gqlStateCount `json:"statusContextCountsByState"`
		} `json:"contexts"`
	} `json:"statusCheckRollup"`
}

// gqlStateCount is how many check runs or commit statuses are in a state.
type gqlStateCount struct {
	State string `json:"state"`
	Count int    `json:"count"`
}

// hidden reports whether GitHub does not say which pull request the result is.
func (n *gqlFound) hidden() bool {
	return n == nil || n.Repository == nil || n.Repository.DatabaseID == 0
}

func (n *gqlFound) pullRequest() FoundPullRequest {
	p := FoundPullRequest{RepositoryID: n.Repository.DatabaseID, Number: n.Number, State: n.State, UpdatedAt: n.UpdatedAt.UTC(),
		BaseBranch: n.BaseRefName, HeadSHA: n.HeadRefOid}
	p.Owner, p.Name, _ = strings.Cut(n.Repository.NameWithOwner, "/")
	if n.MergedAt != nil {
		p.MergedAt = n.MergedAt.UTC()
	}
	if n.ClosedAt != nil {
		p.ClosedAt = n.ClosedAt.UTC()
	}
	if r := n.StatusCheckRollup; r != nil {
		for _, c := range slices.Concat(r.Contexts.CheckRuns, r.Contexts.Statuses) {
			if (Check{Result: c.State}).Failed() {
				p.FailedChecks += c.Count
			}
		}
	}
	return p
}
