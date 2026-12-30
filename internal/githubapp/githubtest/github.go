// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package githubtest

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/pullcue/pullcue/internal/githubapp"
)

const (
	// Author is the ID of the GitHub account that opened every pull request of Open.
	Author = 42
	// MergeSHA is the commit as which every pull request of Merged has merged.
	MergeSHA = "mmm"
	// pageSize is how many pull requests GitHub gives in one answer.
	pageSize = 100
)

// readyAt is when every pull request of Open was ready for review.
var readyAt = time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)

// Repo is a repository on GitHub. Its pull requests are kept with the times at
// which they were last updated.
type Repo struct {
	ID      int64
	Name    string
	PRs     map[int]githubapp.PullRequest
	Updated map[int]time.Time
	// Runs are the workflow runs that have finished, by their commit.
	Runs map[string][]githubapp.WorkflowRunEvent
}

// Put opens or changes a pull request, at a time.
func (r *Repo) Put(at time.Time, pr githubapp.PullRequest) {
	pr.RepositoryID, pr.Repository, pr.UpdatedAt = r.ID, r.Name, at
	r.PRs[pr.Number], r.Updated[pr.Number] = pr, at
}

// GitHub is a GitHub with pull requests, for the tests of what asks it for them. A test
// changes its fields while nothing calls it, or holding Mu.
type GitHub struct {
	Mu sync.Mutex
	// Accounts are the installations, in GitHub's order.
	Accounts []githubapp.Installation
	// Repos are the repositories by ID.
	Repos map[int64]*Repo
	// Covers is the installation that covers each repository, by their IDs, or 0 for
	// none.
	Covers map[int64]int64
	// Before runs before each call, by the name of the operation, and can refuse it.
	// n is the number of the pull request, for a read of one.
	Before func(op string, installation int64, n int) error
	// Found changes what a search for an account's pull requests found, and can give the
	// error that comes with it.
	Found func(account string, s *githubapp.PullRequestSearch) error
	// Lacks has the installations that exist and that the list of them does not have.
	Lacks map[int64]bool
	// Listed changes what EveryRepository gives. n counts its calls from 1.
	Listed func(n int, repos []githubapp.Repository) []githubapp.Repository
	listed int
	// Token is the installations' token. An ETag holds only for the one that it came with.
	Token int
	// Takes is how long the read of a pull request takes.
	Takes time.Duration
	// Slow is how long the reads of some pull requests take instead.
	Slow map[int]time.Duration

	calls []string
	// Lists is the time that each list and each search went back to.
	Lists []time.Time
	// reading counts the reads in hand, and Most how many there were at once.
	reading, Most int
}

// NewGitHub returns a GitHub with nothing in it.
func NewGitHub() *GitHub {
	return &GitHub{Repos: map[int64]*Repo{}, Covers: map[int64]int64{}}
}

// Repo makes a repository of the account acme, which every installation can read.
func (f *GitHub) Repo(id int64) *Repo {
	r := &Repo{ID: id, Name: fmt.Sprintf("acme/r%d", id), PRs: map[int]githubapp.PullRequest{}, Updated: map[int]time.Time{}, Runs: map[string][]githubapp.WorkflowRunEvent{}}
	f.Repos[id] = r
	return r
}

func (f *GitHub) call(op string, installation int64, n int) error {
	f.Mu.Lock()
	what := op
	if n != 0 {
		what = fmt.Sprintf("%s %d", op, n)
	}
	f.calls = append(f.calls, what)
	before := f.Before
	f.Mu.Unlock()
	if before != nil {
		return before(op, installation, n)
	}
	return nil
}

// Installations gives the installations, in GitHub's order.
func (f *GitHub) Installations(ctx context.Context) ([]githubapp.Installation, error) {
	if err := errors.Join(f.call("installations", 0, 0), ctx.Err()); err != nil {
		return nil, err
	}
	f.Mu.Lock()
	defer f.Mu.Unlock()
	return slices.Clone(f.Accounts), nil
}

// Repositories gives the repositories that an installation covers.
func (f *GitHub) Repositories(ctx context.Context, installation int64) ([]githubapp.Repository, error) {
	return f.repositories(ctx, "repositories", installation)
}

func (f *GitHub) repositories(ctx context.Context, op string, installation int64) ([]githubapp.Repository, error) {
	if err := errors.Join(f.call(op, installation, 0), ctx.Err()); err != nil {
		return nil, err
	}
	f.Mu.Lock()
	defer f.Mu.Unlock()
	var out []githubapp.Repository
	for id, r := range f.Repos {
		if f.Covers[id] == installation {
			out = append(out, githubapp.Repository{ID: r.ID, FullName: r.Name})
		}
	}
	return out, nil
}

// EveryRepository gives the repositories that an installation covers, unless Listed
// changes them.
func (f *GitHub) EveryRepository(ctx context.Context, installation int64) ([]githubapp.Repository, error) {
	repos, err := f.repositories(ctx, "every repository", installation)
	if err != nil || f.Listed == nil {
		return repos, err
	}
	f.listed++
	return f.Listed(f.listed, repos), nil
}

// InstallationExists reports whether an installation is one of Accounts or Lacks.
func (f *GitHub) InstallationExists(ctx context.Context, id int64) (bool, error) {
	if err := errors.Join(f.call("installation exists", id, 0), ctx.Err()); err != nil {
		return false, err
	}
	f.Mu.Lock()
	defer f.Mu.Unlock()
	return f.Lacks[id] || slices.ContainsFunc(f.Accounts, func(inst githubapp.Installation) bool { return inst.ID == id }), nil
}

// SearchPullRequests finds the pull requests of every repository of an account, whether
// or not the installation covers it, as GitHub does for public ones.
func (f *GitHub) SearchPullRequests(ctx context.Context, installation int64, account string, since time.Time) (githubapp.PullRequestSearch, error) {
	if err := errors.Join(f.call("search", installation, 0), ctx.Err()); err != nil {
		return githubapp.PullRequestSearch{}, err
	}
	f.Mu.Lock()
	defer f.Mu.Unlock()
	f.Lists = append(f.Lists, since)
	var s githubapp.PullRequestSearch
	for _, r := range f.Repos {
		owner, name, _ := strings.Cut(r.Name, "/")
		if !strings.EqualFold(owner, account) {
			continue
		}
		for n, pr := range r.PRs {
			if r.Updated[n].Before(since) {
				continue
			}
			found := githubapp.FoundPullRequest{RepositoryID: r.ID, Owner: owner, Name: name, Number: n, State: pr.State, UpdatedAt: r.Updated[n],
				MergedAt: pr.MergedAt, ClosedAt: pr.ClosedAt, BaseBranch: pr.BaseBranch, HeadSHA: pr.HeadSHA, ChecksErr: pr.ChecksErr}
			for _, c := range pr.Checks {
				if c.Failed() {
					found.FailedChecks++
				}
			}
			s.PullRequests = append(s.PullRequests, found)
		}
	}
	slices.SortFunc(s.PullRequests, func(a, b githubapp.FoundPullRequest) int {
		return cmp.Or(b.UpdatedAt.Compare(a.UpdatedAt), cmp.Compare(a.RepositoryID, b.RepositoryID), cmp.Compare(a.Number, b.Number))
	})
	if f.Found != nil {
		return s, f.Found(account, &s)
	}
	return s, nil
}

func (f *GitHub) RepositoryByID(ctx context.Context, installation, id int64) (githubapp.Repository, bool, error) {
	if err := errors.Join(f.call("repository", installation, 0), ctx.Err()); err != nil {
		return githubapp.Repository{}, false, err
	}
	f.Mu.Lock()
	defer f.Mu.Unlock()
	r, ok := f.Repos[id]
	if !ok {
		return githubapp.Repository{}, false, nil
	}
	return githubapp.Repository{ID: r.ID, FullName: r.Name}, true, nil
}

func (f *GitHub) RepositoryInstallationByID(ctx context.Context, id int64) (githubapp.Installation, bool, error) {
	if err := errors.Join(f.call("installation", 0, 0), ctx.Err()); err != nil {
		return githubapp.Installation{}, false, err
	}
	f.Mu.Lock()
	defer f.Mu.Unlock()
	if f.Repos[id] == nil || f.Covers[id] == 0 {
		return githubapp.Installation{}, false, nil
	}
	return githubapp.Installation{ID: f.Covers[id]}, true, nil
}

func (f *GitHub) named(name string) *Repo {
	for _, r := range f.Repos {
		if r.Name == name {
			return r
		}
	}
	return nil
}

func (f *GitHub) PullRequestsUpdatedSince(ctx context.Context, installation int64, owner, name string, since time.Time) (githubapp.UpdatedPullRequests, bool, error) {
	if err := errors.Join(f.call("list", installation, 0), ctx.Err()); err != nil {
		return githubapp.UpdatedPullRequests{}, false, err
	}
	f.Mu.Lock()
	f.Lists = append(f.Lists, since)
	r := f.named(owner + "/" + name)
	f.Mu.Unlock()
	if r == nil {
		return githubapp.UpdatedPullRequests{}, false, nil
	}
	list := githubapp.UpdatedPullRequests{RepositoryID: r.ID}
	for {
		page := f.page(r, list.PullRequests)
		for _, pr := range page {
			if pr.UpdatedAt.Before(since) {
				return list, true, nil
			}
			list.PullRequests = append(list.PullRequests, pr)
		}
		if len(page) < pageSize {
			return list, true, nil
		}
		if err := errors.Join(f.call("page", installation, 0), ctx.Err()); err != nil {
			return githubapp.UpdatedPullRequests{}, false, err
		}
	}
}

// page gives the pull requests that come after those of the pages before it, as they
// are at present, the one that was updated last at the front.
func (f *GitHub) page(r *Repo, before []githubapp.UpdatedPullRequest) []githubapp.UpdatedPullRequest {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	order := func(a, b githubapp.UpdatedPullRequest) int {
		return cmp.Or(b.UpdatedAt.Compare(a.UpdatedAt), cmp.Compare(a.Number, b.Number))
	}
	var page []githubapp.UpdatedPullRequest
	for n, at := range r.Updated {
		pr := githubapp.UpdatedPullRequest{Number: n, UpdatedAt: at, State: r.PRs[n].State, ClosedAt: r.PRs[n].ClosedAt}
		if len(before) == 0 || order(pr, before[len(before)-1]) > 0 {
			page = append(page, pr)
		}
	}
	slices.SortFunc(page, order)
	return page[:min(len(page), pageSize)]
}

func (f *GitHub) PullRequest(ctx context.Context, installation int64, owner, name string, number int) (githubapp.PullRequest, bool, error) {
	f.Mu.Lock()
	f.reading++
	f.Most = max(f.Most, f.reading)
	f.Mu.Unlock()
	defer func() {
		f.Mu.Lock()
		f.reading--
		f.Mu.Unlock()
	}()
	if err := f.call("read", installation, number); err != nil {
		return githubapp.PullRequest{}, false, err
	}
	if takes := cmp.Or(f.Slow[number], f.Takes); takes > 0 {
		select {
		case <-time.After(takes):
		case <-ctx.Done():
			return githubapp.PullRequest{}, false, ctx.Err()
		}
	}
	if err := ctx.Err(); err != nil {
		return githubapp.PullRequest{}, false, err
	}
	f.Mu.Lock()
	defer f.Mu.Unlock()
	r := f.named(owner + "/" + name)
	if r == nil {
		return githubapp.PullRequest{}, false, nil
	}
	pr, ok := r.PRs[number]
	pr.UpdatedAt = r.Updated[number]
	return pr, ok, nil
}

// FinishedRuns gives the runs on a commit. The name of the operation ends in "unchanged"
// if the answer is that nothing about them has changed since the one with the ETag.
func (f *GitHub) FinishedRuns(ctx context.Context, installation int64, owner, name, sha, etag string) (githubapp.FinishedRuns, bool, error) {
	f.Mu.Lock()
	var runs []githubapp.WorkflowRunEvent
	r := f.named(owner + "/" + name)
	found := r != nil && r.Runs != nil
	if found {
		runs = slices.Clone(r.Runs[sha])
	}
	answer := githubapp.FinishedRuns{Runs: runs, ETag: fmt.Sprint(f.Token, runs)}
	f.Mu.Unlock()
	op := "runs " + sha
	if found && etag == answer.ETag {
		op += " unchanged"
		answer = githubapp.FinishedRuns{NotModified: true, ETag: etag}
	}
	if err := errors.Join(f.call(op, installation, 0), ctx.Err()); err != nil || !found {
		return githubapp.FinishedRuns{}, false, err
	}
	return answer, true, nil
}

// Made gives the calls since the last time it was asked.
func (f *GitHub) Made() []string {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	calls := f.calls
	f.calls = nil
	return calls
}

// Reads gives the pull requests read since the last time the calls were asked for, in
// order of their numbers.
func (f *GitHub) Reads() []int {
	var out []int
	for _, c := range f.Made() {
		var n int
		if _, err := fmt.Sscanf(c, "read %d", &n); err == nil {
			out = append(out, n)
		}
	}
	slices.Sort(out)
	return out
}

// Many opens n pull requests, numbered in the order of their updates, which are step
// apart from a time on.
func (r *Repo) Many(n int, from time.Time, step time.Duration) {
	for i := range n {
		r.Put(from.Add(time.Duration(i)*step), Open(i+1))
	}
}

// FailOn fails the reads of some pull requests.
func (f *GitHub) FailOn(prs ...int) {
	f.Before = func(op string, _ int64, n int) error {
		if op == "read" && slices.Contains(prs, n) {
			return ErrBad
		}
		return nil
	}
}

// Open is an open pull request that needs a review.
func Open(number int) githubapp.PullRequest {
	return githubapp.PullRequest{Number: number, Title: "Add a thing", URL: "https://github.com/acme/r/pull/1", State: githubapp.PROpen,
		Author: githubapp.Account{ID: Author, Login: "octocat", Type: "User"}, BaseBranch: "main", HeadSHA: "aaa", ReadyAt: readyAt,
		ReviewDecision: githubapp.ReviewRequired, Labels: []string{}, Checks: []githubapp.Check{}}
}

// Failing is a pull request with a required check that has failed.
func Failing(pr githubapp.PullRequest) githubapp.PullRequest {
	pr.Checks = []githubapp.Check{{Name: "required", Result: "FAILURE", Required: true}}
	return pr
}

// Closed is a pull request closed at a time.
func Closed(pr githubapp.PullRequest, at time.Time) githubapp.PullRequest {
	pr.State, pr.ClosedAt = githubapp.PRClosed, at
	return pr
}

// Merged is a pull request merged at a time.
func Merged(pr githubapp.PullRequest, at time.Time) githubapp.PullRequest {
	pr.State, pr.ClosedAt, pr.MergedAt, pr.MergeSHA = githubapp.PRMerged, at, at, MergeSHA
	return pr
}

// ErrBad is a failure of the work of one pull request.
var ErrBad = errors.New("GitHub GraphQL: something went wrong")

// RefusedLimit is GitHub's refusal of a call for a rate limit that holds until a time.
func RefusedLimit(until time.Time) error {
	return fmt.Errorf("reading: %w", &githubapp.Error{Method: "GET", Path: "/x", Status: 403, Message: "API rate limit exceeded", RateLimited: true, LimitedUntil: until})
}
