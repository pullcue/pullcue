package pass

import (
	"context"
	"errors"
	"time"

	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/queue"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/router"
	"github.com/pullcue/pullcue/internal/settings"
)

// read reads a pull request from GitHub, and if wait is true waits for GitHub to
// name the teams of a new approval. ok is false if there is no such pull request,
// or if another repository has come to have the name.
func (r *Runner) read(ctx context.Context, s subject, old records.PullRequest, wait bool) (current githubapp.PullRequest, ok bool, err error) {
	current, ok, err = r.readOnce(ctx, s)
	if err != nil || !ok || !wait {
		return current, ok, err
	}
	return r.teamsNamed(ctx, s, old, current)
}

func (r *Runner) readOnce(ctx context.Context, s subject) (githubapp.PullRequest, bool, error) {
	pr, ok, err := r.GitHub.PullRequest(ctx, int64(s.ref.Installation), s.owner, s.name, s.ref.Number, s.aboutChecks())
	if err != nil {
		return githubapp.PullRequest{}, false, err
	}
	if !ok || pr.RepositoryID != int64(s.ref.Repository) {
		r.Log.Info("pull request not found, so nothing to do", "pr", queue.RefAttr(s.ref), "repository", s.repository())
		return githubapp.PullRequest{}, false, nil
	}
	return pr, true, nil
}

// teamWaits are the pauses before each read again for the teams of a new
// approval. GitHub names a review's teams 1 to 2 seconds after the review, and
// waits 10 seconds for the webhook's answer.
var teamWaits = []time.Duration{2 * time.Second, 3 * time.Second}

// teamsNamed gives the pull request once GitHub names the teams of its new
// approvals. GitHub names them a moment after the review, so the webhook about an
// approval often comes first, and a team's approval would wait for the next
// webhook. While a channel's rule names a team that is lacking, it pauses and
// reads the pull request again, at most once for each of teamWaits. Then it gives
// what it has. If a read again fails, it gives the one before.
func (r *Runner) teamsNamed(ctx context.Context, s subject, old records.PullRequest, current githubapp.PullRequest) (githubapp.PullRequest, bool, error) {
	if len(router.LackingTeams(old, current)) == 0 {
		return current, true, nil
	}
	rules, err := r.Records.Rules(ctx)
	if err != nil {
		return githubapp.PullRequest{}, false, err
	}
	shown, err := r.Records.ShownOf(ctx, s.ref)
	if err != nil {
		return githubapp.PullRequest{}, false, err
	}
	for _, d := range teamWaits {
		if !router.WaitsForTeams(old, current, rules, shown) {
			break
		}
		if err := r.Wait(ctx, d); err != nil {
			return githubapp.PullRequest{}, false, err
		}
		again, ok, err := r.readOnce(ctx, s)
		if err != nil {
			r.Log.Warn("could not read the pull request again for the teams of an approval, so the read before is used", "pr", queue.RefAttr(s.ref), "err", err)
			break
		}
		if !ok {
			return githubapp.PullRequest{}, false, nil
		}
		current = again
	}
	return current, true, nil
}

// author reads what the router needs to know of a pull request's author: where
// each delivery sends their notifications, and what they have chosen. One whom no
// delivery reaches is the zero value.
func (r *Runner) author(ctx context.Context, id records.GitHubUserID, login string, s subject) (router.Author, error) {
	if id <= 0 {
		return router.Author{}, nil
	}
	var a router.Author
	for _, d := range r.Deliveries {
		name, ok, err := d.Destination(ctx, id)
		if err != nil {
			return router.Author{}, err
		}
		if ok {
			a.Destinations = append(a.Destinations, router.Destination{Delivery: d.Name(), Name: name})
		}
	}
	if len(a.Destinations) == 0 {
		return router.Author{}, nil
	}
	var err error
	if a.Person, err = r.Settings.Person(ctx, r.Records, settings.Account{ID: id, Login: login}, r.Now()); err != nil {
		return router.Author{}, err
	}
	if a.Repo, a.RepoFound, err = r.Records.PersonRepo(ctx, id, s.ref.Repository); err != nil {
		return router.Author{}, err
	}
	if name := s.repository(); a.RepoFound && name != "" && a.Repo.RepositoryName != name {
		// The repository has been renamed. Whatever else changes the record
		// meanwhile wins, and the name is written the next time.
		a.Repo.RepositoryName = name
		saved, err := r.Records.PutPersonRepo(ctx, a.Repo)
		switch {
		case err == nil:
			a.Repo = saved
		case !errors.Is(err, records.ErrConflict):
			return router.Author{}, err
		}
	}
	return a, nil
}

// renamed writes the author's login to their link, if GitHub has come to give
// another. A change of the link meanwhile wins, and the login is written the next
// time.
func (r *Runner) renamed(ctx context.Context, id records.GitHubUserID, login string) error {
	if id <= 0 || login == "" {
		return nil
	}
	link, linked, err := r.Records.Link(ctx, id)
	if err != nil || !linked || link.GitHubLogin == login {
		return err
	}
	if err := r.Records.SetLinkLogin(ctx, link.Chat, id, login); err != nil && !errors.Is(err, records.ErrConflict) {
		return err
	}
	return nil
}
