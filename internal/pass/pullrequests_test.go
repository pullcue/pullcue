// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package pass

import (
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
)

var (
	ref      = records.PRRef{Installation: 7, Repository: 100, Number: 5}
	testers  = githubapp.Team{ID: 9, Slug: "testers", Org: "acme"}
	payments = githubapp.Team{ID: 4, Slug: "payments", Org: "acme"}
)

// reviewerIDs are the IDs of the reviewers' accounts.
var reviewerIDs = map[string]int64{"alice": 11, "bob": 12, "carol": 13, "dave": 14, "erin": 15, "github-actions": 16}

func approve(login string) githubapp.Review {
	return githubapp.Review{ReviewerID: reviewerIDs[login], Login: login, State: githubapp.ReviewApproved}
}

func requestChanges(login string) githubapp.Review {
	return changesReview(login, "PRR_"+login)
}

// changesReview is a review with the ID that requests changes.
func changesReview(login, id string) githubapp.Review {
	return githubapp.Review{ID: id, URL: "https://github.com/acme/api/pull/5#" + id, ReviewerID: reviewerIDs[login], Login: login, State: githubapp.ReviewChangesRequested}
}

// open is an open, unreviewed pull request as GitHub gives it.
func open() githubapp.PullRequest {
	return githubapp.PullRequest{
		RepositoryID:   100,
		Repository:     "acme/api",
		Number:         5,
		Title:          "Add rate limiting",
		URL:            "https://github.com/acme/api/pull/5",
		State:          githubapp.PROpen,
		Author:         githubapp.Account{ID: 42, Login: "octocat", Type: "User"},
		BaseBranch:     "main",
		HeadSHA:        "aaa",
		ReviewDecision: githubapp.ReviewRequired,
		Labels:         []string{},
		RequestedTeams: []githubapp.Team{},
		Reviews:        []githubapp.Review{},
	}
}

// with returns the open pull request changed by f.
func with(f func(*githubapp.PullRequest)) githubapp.PullRequest {
	pr := open()
	f(&pr)
	return pr
}

// approveFor is an approval made for teams.
func approveFor(login string, teams ...githubapp.Team) githubapp.Review {
	r := approve(login)
	for _, t := range teams {
		r.Teams = append(r.Teams, t.ID)
	}
	return r
}

// approval is approveFor with an ID.
func approval(login, id string, teams ...githubapp.Team) githubapp.Review {
	r := approveFor(login, teams...)
	r.ID = id
	return r
}

// unnamed is a review as GitHub gives it before it has named the teams.
func unnamed(r githubapp.Review) githubapp.Review {
	r.Teams = nil
	return r
}

// waiting is an open pull request that lacks a review it needs, with the
// reviews.
func waiting(reviews ...githubapp.Review) githubapp.PullRequest {
	return with(func(pr *githubapp.PullRequest) { pr.Reviews = reviews })
}

// complete is an open pull request with every review it needs.
func complete(reviews ...githubapp.Review) githubapp.PullRequest {
	pr := waiting(reviews...)
	pr.ReviewDecision = githubapp.ReviewApproved
	return pr
}

func draft(pr githubapp.PullRequest) githubapp.PullRequest {
	pr.Draft = true
	return pr
}

func pushed(sha string, pr githubapp.PullRequest) githubapp.PullRequest {
	pr.HeadSHA = sha
	return pr
}
