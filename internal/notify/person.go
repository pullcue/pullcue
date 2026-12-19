package notify

import (
	"context"
	"errors"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/settings"
)

// recipient is the linked author of a pull request, with what they have
// chosen.
type recipient struct {
	link   records.Link
	person records.Person
	// repo is their record for the pull request's repository, or the zero
	// value if found is false.
	repo  records.PersonRepo
	found bool
}

// settingsOf reads what a linked author has chosen, and their record for a
// repository. When the record's stored name differs from name, the
// repository's name now, the new name is written with the record's version. A
// conflict there is ignored: whatever changed the record wins, and the name is
// written next time.
func (e *Engine) settingsOf(ctx context.Context, link records.Link, repo records.RepositoryID, name string) (recipient, error) {
	a := recipient{link: link}
	var err error
	a.person, err = e.deliveries.Person(ctx, e.db, settings.Account{ID: link.GitHubUserID, Login: link.GitHubLogin}, e.now())
	if err != nil {
		return recipient{}, err
	}
	a.repo, a.found, err = e.db.PersonRepo(ctx, link.GitHubUserID, repo)
	if err != nil {
		return recipient{}, err
	}
	if !a.found || name == "" || a.repo.RepositoryName == name {
		return a, nil
	}
	a.repo.RepositoryName = name
	a.repo.ChangedAt = e.now()
	saved, err := e.db.PutPersonRepo(ctx, a.repo)
	switch {
	case err == nil:
		a.repo = saved
	case !errors.Is(err, records.ErrConflict):
		return recipient{}, err
	}
	return a, nil
}

// webhookName is a repository's name as owner/name, from a webhook, or
// empty if the webhook did not give both parts, so that nothing is written.
func webhookName(owner, name string) string {
	if owner == "" || name == "" {
		return ""
	}
	return owner + "/" + name
}

// wanted says whether an author is sent a kind of notification about a pull
// request, and logs why not if they are not.
func (e *Engine) wanted(key records.SentKey, a recipient, k records.Kind, pr records.PullRequest) bool {
	send, why := settings.Decide(a.person, a.repo, e.delivery, k, pr)
	if !send {
		e.logNotification(key, a.link.Chat.ID, "skipped: "+why)
	}
	return send
}

// wantedBeforeLabels is wanted for a pull request whose labels are not known
// yet: it goes by everything else.
func (e *Engine) wantedBeforeLabels(key records.SentKey, a recipient, k records.Kind, pr records.PullRequest) bool {
	a.repo.Filters.RequireLabels, a.repo.Filters.ExcludeLabels = nil, nil
	return e.wanted(key, a, k, pr)
}

// offer offers the author of a pull request notifications about its
// repository, once. The caller has found no record for the repository. The
// record is created in the offered state before the DM is sent, so that a
// repeated webhook, catch-up or another copy of PullCue finds it and sends
// nothing. If the DM fails and trying again could help, the record is
// deleted and the error returned, so that the redelivered webhook offers
// again. A failure that trying again cannot fix keeps the record.
//
// offered is true if this call made the record. The changes being handled
// then send no personal notification, because the repository was not on when
// they happened.
func (e *Engine) offer(ctx context.Context, pr records.PullRequest, author records.Link) (offered bool, err error) {
	repo := pr.Ref.Repository
	created, err := e.db.CreatePersonRepo(ctx, records.PersonRepo{
		Person:         author.GitHubUserID,
		Repository:     repo,
		RepositoryName: pr.Repository,
		State:          records.RepoOffered,
		Filters:        settings.DefaultFilters(),
		ChangedAt:      e.now(),
	})
	if errors.Is(err, records.ErrConflict) {
		e.logOffer(pr.Ref, author.Chat, "skipped: already offered or decided")
		return false, nil
	}
	if err != nil {
		return false, err
	}
	ref, err := e.sender.DM(ctx, author.Chat, settings.OfferMessage(author.GitHubUserID, pr, e.githubWeb))
	if err != nil {
		if chat.IsPermanent(err) {
			e.log.Warn("notification", "key", "offer", "pr", refAttr(pr.Ref), "to", author.Chat.ID, "outcome", "dropped", "err", err)
			return true, nil
		}
		e.log.Warn("notification", "key", "offer", "pr", refAttr(pr.Ref), "to", author.Chat.ID, "outcome", "failed", "err", err)
		now, found, rerr := e.db.PersonRepo(ctx, author.GitHubUserID, repo)
		if rerr != nil {
			return false, errors.Join(err, rerr)
		}
		// The person can have decided in the meantime, on the App Home tab or
		// from the offer, which can arrive although the call failed. What
		// they decided stays.
		if found && now.State != records.RepoOffered {
			return true, nil
		}
		if derr := e.db.DeletePersonRepo(ctx, author.GitHubUserID, repo); derr != nil {
			return false, errors.Join(err, derr)
		}
		return false, err
	}
	e.logOffer(pr.Ref, author.Chat, "sent")
	// A conflict means the person has answered already, and the reference is
	// not needed.
	created.Offer = ref
	if _, err := e.db.PutPersonRepo(ctx, created); err != nil && !errors.Is(err, records.ErrConflict) {
		return true, err
	}
	return true, nil
}

func (e *Engine) logOffer(pr records.PRRef, to chat.User, outcome string) {
	e.log.Info("notification", "key", "offer", "pr", refAttr(pr), "to", to.ID, "outcome", outcome)
}
