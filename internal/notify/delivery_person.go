package notify

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/queue"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/settings"
)

// person does a job for a person. It edits the checks failed DMs that are there
// already, and then tells what is left.
func (h *handling) person(ctx context.Context) error {
	to, err := parseUser(h.job.Destination)
	if err != nil {
		for i := range h.job.Items {
			h.refuse(i, err.Error())
		}
		return nil
	}
	var left []int
	for i, it := range h.job.Items {
		if it.Level != queue.Tell {
			continue
		}
		edited, err := h.editChecks(ctx, i)
		if err != nil {
			return err
		}
		if !edited {
			left = append(left, i)
		}
	}
	if h.job.Late {
		return h.lateDM(ctx, to, left)
	}
	for _, i := range left {
		if _, err := h.dm(ctx, to, i); err != nil {
			return err
		}
	}
	return nil
}

// lateDM tells a person what is left of a late job, the items at left, in one DM.
// It is the DM of the first of them, which says that other updates may have been
// missed. The others tell nothing.
func (h *handling) lateDM(ctx context.Context, to chat.User, left []int) error {
	for _, i := range left {
		// The next is told only if there is no DM to send for this one.
		if tried, err := h.dm(ctx, to, i); err != nil || tried {
			return err
		}
	}
	return nil
}

// editChecks edits the DM that told the author of failed checks on the same head
// commit, if the item is about failed checks and there is such a DM. It does so
// once for the same checks, over all tries of the job. A DM that says it is late
// goes on saying so.
func (h *handling) editChecks(ctx context.Context, i int) (edited bool, err error) {
	it := h.job.Items[i]
	s := h.prs[it.Entry.PR]
	notes := s.notes
	ref := chat.MessageRef(notes[noteChecks])
	if it.Entry.Event != records.EventChecksFailed || ref == "" || notes[noteHead] != it.Entry.Head {
		return false, nil
	}
	if sum := sumOf(it.Checks); s.attempt.Edited != sum {
		m := checksMessage(it)
		if notes[noteLate] != "" {
			m = LateMessage(m, h.GitHubWeb)
		}
		s.attempt.Edited, s.attempt.Refused = "", ""
		_, err = h.call(ctx, callEdit, func() error { return h.Sender.Edit(ctx, ref, m) })
		if errors.Is(err, errAgain) {
			return false, err
		}
		s.attempt.Edited = sum
		if err != nil {
			s.attempt.Refused = err.Error()
		}
	}
	if why := s.attempt.Refused; why != "" {
		h.refuse(i, why)
	} else {
		h.told(i)
	}
	return true, nil
}

// dm sends the DM for an item, which says that it is late if the job is. tried is
// false if there is no DM to build for the item, which is then refused.
func (h *handling) dm(ctx context.Context, to chat.User, i int) (tried bool, err error) {
	it := h.job.Items[i]
	m, why := h.personalMessage(it)
	if why != "" {
		h.refuse(i, why)
		return false, nil
	}
	if h.job.Late {
		m = LateMessage(m, h.GitHubWeb)
	}
	ref, sent, err := h.send(ctx, i, func() (chat.MessageRef, error) { return h.Sender.DM(ctx, to, m) })
	if err != nil || !sent {
		return true, err
	}
	switch it.Entry.Event {
	case records.EventChecksFailed:
		notes := map[string]string{noteChecks: string(ref), noteHead: it.Entry.Head}
		if h.job.Late {
			notes[noteLate] = "yes"
		}
		h.prs[it.Entry.PR].notes = notes
	case records.EventOffer:
		if err := h.noteOffer(ctx, it.Entry, ref); err != nil {
			h.Log.Warn("could not record an offer's message, so the repository may be offered again", "pr", queue.RefAttr(it.Entry.PR), "to", h.job.Destination, "err", err)
		}
	}
	return true, nil
}

// personalMessage builds the DM for an item from the pull request's record. why
// says why it cannot.
func (h *handling) personalMessage(it queue.Item) (m chat.Message, why string) {
	switch it.Entry.Event {
	case records.EventReviewsComplete:
		return ReviewsCompleteMessage(it.PR, h.GitHubWeb), ""
	case records.EventChangesRequested:
		i := slices.IndexFunc(it.PR.Requests, func(r records.ChangeRequest) bool { return r.Reviewer() == it.Entry.Reviewer })
		if i < 0 {
			return chat.Message{}, "the record has no review by the reviewer that requests changes"
		}
		r := it.PR.Requests[i]
		return ChangesRequestedMessage(it.PR, githubapp.Review{ID: r.Review, Login: r.Login, URL: r.URL}, h.GitHubWeb), ""
	case records.EventChecksFailed:
		return checksMessage(it), ""
	case records.EventWorkflowFailed:
		i := slices.IndexFunc(it.PR.Runs, func(r records.FailedRun) bool { return r.ID == it.Entry.Run })
		if i < 0 {
			return chat.Message{}, "the record does not have the workflow run"
		}
		r := it.PR.Runs[i]
		return WorkflowFailedMessage(it.PR, githubapp.WorkflowRunEvent{Name: r.Workflow, URL: r.URL, HeadBranch: r.Branch, HeadSHA: r.Commit}), ""
	case records.EventOffer:
		return settings.OfferMessage(it.Entry.Account, it.PR, h.GitHubWeb), ""
	}
	return chat.Message{}, "there is no message for this event"
}

// checksMessage is the DM that lists an item's checks.
func checksMessage(it queue.Item) chat.Message {
	failed := make([]githubapp.Check, len(it.Checks))
	for i, c := range it.Checks {
		failed[i] = githubapp.Check(c)
	}
	return ChecksFailedMessage(it.PR, failed)
}

// offerLimit is how long noting an offer's message may take. It has its own
// time, because the message has gone and the job's time may be up.
const offerLimit = 5 * time.Second

// noteOffer writes an offer's message to the person's record for the repository,
// so that the offer is not sent again and can be edited once it is answered. If
// the person has answered already, there is nothing to write.
func (h *handling) noteOffer(ctx context.Context, e records.Entry, ref chat.MessageRef) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), offerLimit)
	defer cancel()
	for {
		r, found, err := h.Records.PersonRepo(ctx, e.Account, e.PR.Repository)
		if err != nil || !found || r.State != records.RepoOffered || r.Offer != "" {
			return err
		}
		r.Offer = ref
		if _, err = h.Records.PutPersonRepo(ctx, r); !errors.Is(err, records.ErrConflict) {
			return err
		}
	}
}
