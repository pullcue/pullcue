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

// searchPages is how many pages of 100 GitHub gives of one query. After them it says
// that there are no more, whatever the number of results.
const searchPages = 10

// PullRequestSearch is what Client.SearchPullRequests found.
type PullRequestSearch struct {
	// PullRequests are in GitHub's order, by and large the last updated first. No pull
	// request is in it twice.
	PullRequests []FoundPullRequest
	// LeftOut counts the results that are not in PullRequests because GitHub did not say
	// which pull request they are, or gave an error about more of one than its checks. One
	// that several answers had is counted each time. LeftOutErr is GitHub's reason for the
	// first that has one, with the pull request if GitHub named it, and nil if none has.
	LeftOut    int
	LeftOutErr error
	// Crowded are the seconds in which about 1,000 pull requests or more were updated.
	// That is as many as GitHub gives of one second, so some may be missing.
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
	// commit statuses for which Check.Failed is true. If ChecksErr is set, GitHub did not
	// say, for that reason, and FailedChecks is 0.
	FailedChecks int
	ChecksErr    error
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
// Each call asks for the 100 last updated up to a time, and the next goes on from about
// where they ended. GitHub's cursor counts places in the list. A pull request that is
// updated between two pages leaves its place, and the one that takes the place of the
// next page's first would be missing. So the cursor is followed only where a page does
// not show where it ended, as when a whole page was updated in one second.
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
	// until is the time up to which the query asks, or zero for the first, which has none.
	// page is the page of the query, cursor where it begins, and times are the update
	// times of what the query has given.
	var until time.Time
	var cursor any
	var times []time.Time
	page := 1
	// repeats counts the calls in a row that gave little or nothing new. Without a limit
	// the search could go on for hours where the index is behind.
	repeats := 0
	for {
		updated := ">=" + searchTime(since)
		if !until.IsZero() {
			updated = searchTime(since) + ".." + searchTime(until)
		}
		answer, err := c.searchPage(ctx, "user:"+account+" is:pr updated:"+updated+" sort:updated-desc", cursor)
		if err != nil {
			return found, err
		}
		found.LeftOut += answer.leftOut
		if found.LeftOutErr == nil {
			found.LeftOutErr = answer.leftOutErr
		}
		fresh := 0
		for _, p := range answer.found {
			times = append(times, p.UpdatedAt)
			if k := (key{p.RepositoryID, p.Number}); !seen[k] {
				seen[k] = true
				found.PullRequests = append(found.PullRequests, p)
				fresh++
			}
		}
		if repeats++; fresh > len(answer.found)/2 {
			repeats = 0
		}
		// After its last page GitHub says that there are no more in any case.
		if !answer.more && (page < searchPages || answer.results < 100) {
			return found, nil
		}

		// An end before since says as little of where the results ended as one after until.
		end := searchedTo(times)
		switch {
		case repeats >= searchPages:
			return found, fmt.Errorf("GitHub's search gave little or nothing new for %d calls in a row, so it was given up", repeats)
		case !end.Before(since) && (until.IsZero() || end.Before(until)):
			until = end
		case page < searchPages:
			page, cursor = page+1, answer.cursor
			continue
		case !end.Equal(until):
			// Many of the results have another time in the index, as when it does not know yet
			// that they were updated after until. Where they stand in it cannot be told, so
			// neither can where to go on.
			return found, errors.New("the pull requests that GitHub's search gives have other update times than it orders them by, so it cannot be read to its end")
		default:
			found.Crowded = append(found.Crowded, until)
			if until = until.Add(-time.Second); until.Before(since) {
				return found, nil
			}
		}
		page, cursor, times = 1, nil, nil
	}
}

// searchedTo gives a time that the results so far reach back to, from their update times
// in GitHub's order. Every result that is still to come is of that time or earlier.
//
// GitHub orders and limits the results by the time in its index. The time that it gives
// with a pull request is the present one, and was seen to be another for about 1 result
// in 25. It is later where the index does not know of the last change, which can be so
// for many in a row after someone changes many at once: of 20 in a row, up to 10 were
// seen. For a few it is earlier, by up to 10 minutes. So the last result does not tell
// how far they reach. The 6th earliest of the last 20 does, unless 6 of them are too
// early or 15 too late, and the next call then repeats about 6 results.
func searchedTo(times []time.Time) time.Time {
	if len(times) == 0 {
		return time.Time{}
	}
	last := slices.Clone(times[max(0, len(times)-20):])
	slices.SortFunc(last, time.Time.Compare)
	return last[len(last)/4]
}

// searchAnswer is one page of a search.
type searchAnswer struct {
	// found are the results that can be used, results is the number of all, and leftOut
	// and leftOutErr are as in PullRequestSearch.
	found      []FoundPullRequest
	results    int
	leftOut    int
	leftOutErr error
	// more is whether GitHub says that there is another page, and cursor where it begins.
	more   bool
	cursor string
}

// searchPage reads the page of a search after the cursor, or the first if it is nil. A
// page of which nothing can be used is an error, unless GitHub only refuses to show what
// is on it.
func (c *Client) searchPage(ctx context.Context, search string, after any) (searchAnswer, error) {
	var data struct {
		Search *struct {
			PageInfo gqlPageInfo `json:"pageInfo"`
			// Nodes can hold a null, for a pull request that GitHub does not give.
			Nodes []*gqlFound `json:"nodes"`
		} `json:"search"`
	}
	errs, err := c.queryPart(ctx, "search_pull_requests", "SearchPullRequests", map[string]any{"search": search, "after": after}, &data)
	if err != nil {
		return searchAnswer{}, err
	}
	if data.Search == nil {
		return searchAnswer{}, errors.New("GitHub gave neither the results of a search nor a reason")
	}
	a := searchAnswer{results: len(data.Search.Nodes), more: data.Search.PageInfo.HasNextPage, cursor: data.Search.PageInfo.EndCursor}
	for i, n := range data.Search.Nodes {
		var about []GraphQLMessage
		for _, m := range errs {
			if m.result() == i {
				about = append(about, m)
			}
		}
		if n.usable() && !slices.ContainsFunc(about, func(m GraphQLMessage) bool { return !m.onChecks() }) {
			p := n.pullRequest()
			if len(about) > 0 {
				p.FailedChecks, p.ChecksErr = 0, &GraphQLError{Errors: about}
			}
			a.found = append(a.found, p)
			continue
		}
		a.leftOut++
		if len(about) > 0 && a.leftOutErr == nil {
			a.leftOutErr = &GraphQLError{Errors: about}
			if n.usable() {
				a.leftOutErr = fmt.Errorf("%s#%d: %w", n.Repository.NameWithOwner, n.Number, a.leftOutErr)
			}
		}
	}
	if len(a.found) == 0 && slices.ContainsFunc(errs, func(m GraphQLMessage) bool { return m.Type != "FORBIDDEN" && m.Type != "NOT_FOUND" }) {
		return searchAnswer{}, &GraphQLError{Errors: errs}
	}
	return a, nil
}

// searchTime writes a time as GitHub's search reads it.
func searchTime(t time.Time) string { return t.Format(time.RFC3339) }

// accountLogin is what the login of a user or an organisation can be: letters, digits and
// hyphens, and an underscore in one that an enterprise manages. Anything else could
// change what a search asks for.
var accountLogin = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// result gives the place on its page of the search result that the error is about, or -1
// if it is about something else. A rate limit is never about one result.
func (m GraphQLMessage) result() int {
	if len(m.Path) < 3 || m.Path[0] != "search" || m.Path[1] != "nodes" || m.limitsRate() {
		return -1
	}
	place, ok := m.Path[2].(float64)
	if !ok {
		return -1
	}
	return int(place)
}

// onChecks reports whether an error about a search result is about its checks alone.
func (m GraphQLMessage) onChecks() bool { return len(m.Path) > 3 && m.Path[3] == "statusCheckRollup" }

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

// usable reports whether GitHub says which pull request the result is.
func (n *gqlFound) usable() bool {
	return n != nil && n.Repository != nil && n.Repository.DatabaseID != 0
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
