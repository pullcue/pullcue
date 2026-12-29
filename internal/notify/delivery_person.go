// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package notify

import (
	"context"
	"errors"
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
	return h.tellPerson(ctx, to, left)
}

// tellPerson sends the DM for the items at left: the usual one if there is one
// item, and a list if there are several. An item that there is no DM to build for
// is refused.
func (h *handling) tellPerson(ctx context.Context, to chat.User, left []int) error {
	var m chat.Message
	var about []int
	for _, i := range left {
		one, why := h.personalMessage(h.job.Items[i])
		if why != "" {
			h.refuse(i, why)
			continue
		}
		m, about = one, append(about, i)
	}
	switch len(about) {
	case 0:
		return nil
	case 1:
		return h.dm(ctx, to, about[0], m)
	}
	_, sent, err := h.send(ctx, about, func() (chat.MessageRef, error) { return h.Sender.DM(ctx, to, h.personalList(about)) })
	if err != nil || !sent {
		return err
	}
	for _, i := range about {
		if e := h.job.Items[i].Entry; e.Event == records.EventChecksFailed {
			// A line of a list cannot be edited, so the next check that fails has a
			// DM of its own.
			h.prs[e.PR].notes = nil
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
			m = lateMessage(m)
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

// dm sends the usual DM for an item, m, which says that it is late if it is.
func (h *handling) dm(ctx context.Context, to chat.User, i int, m chat.Message) error {
	it := h.job.Items[i]
	if it.Late {
		m = lateMessage(m)
	}
	ref, sent, err := h.send(ctx, []int{i}, func() (chat.MessageRef, error) { return h.Sender.DM(ctx, to, m) })
	if err != nil || !sent {
		return err
	}
	switch it.Entry.Event {
	case records.EventChecksFailed:
		notes := map[string]string{noteChecks: string(ref), noteHead: it.Entry.Head}
		if it.Late {
			notes[noteLate] = "yes"
		}
		h.prs[it.Entry.PR].notes = notes
	case records.EventOffer:
		if err := h.noteOffer(ctx, it.Entry, ref); err != nil {
			h.Log.Warn("could not record an offer's message, so the repository may be offered again", queue.PRAttr(it.Entry.PR, it.PR.Repository), "to", h.job.Destination, "err", err)
		}
	}
	return nil
}

// personalMessage builds the DM for an item from the pull request's record. why
// says why it cannot.
func (h *handling) personalMessage(it queue.Item) (m chat.Message, why string) {
	switch it.Entry.Event {
	case records.EventReviewsComplete:
		return ReviewsCompleteMessage(it.PR, h.GitHubWeb), ""
	case records.EventChangesRequested:
		r, found := requestOf(it)
		if !found {
			return chat.Message{}, "the record has no review by the reviewer that requests changes"
		}
		return ChangesRequestedMessage(it.PR, r, h.GitHubWeb), ""
	case records.EventChecksFailed:
		return checksMessage(it), ""
	case records.EventWorkflowFailed:
		r, found := runOf(it)
		if !found {
			return chat.Message{}, "the record does not have the workflow run"
		}
		return WorkflowFailedMessage(it.PR, r), ""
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
