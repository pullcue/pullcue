package notify

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/queue"
	"github.com/pullcue/pullcue/internal/records"
)

// Delivery tells people about the queue's entries on the chat platform. It is a
// queue.Delivery. A person's destination is their chat user, and a channel's is
// the channel's ID.
//
// It keeps what it has to remember of a message in the notes that the queue
// keeps for it. In memory it has only the waits that the platform asked for.
type Delivery struct {
	DeliveryDeps

	mu sync.Mutex
	// held is until when the platform asked for no more calls of a method.
	held map[method]time.Time
}

// DeliveryDeps is what a Delivery is built from.
type DeliveryDeps struct {
	// Name is what the delivery is stored as.
	Name    records.DeliveryName
	Records *records.DB
	Sender  chat.Sender
	// Directory gives the names channel posts show for authors.
	Directory chat.Directory
	// Reactions are what the reaction mode adds to a channel post.
	Reactions Reactions
	// GitHubWeb is the GitHub site users visit, with no trailing slash, which
	// messages link to. Empty, they have no such links.
	GitHubWeb string
	// Diagnose says in a few words why the platform takes no messages.
	Diagnose func(context.Context) string
	Now      func() time.Time
	Log      *slog.Logger
}

var _ queue.Delivery = (*Delivery)(nil)

// NewDelivery returns a Delivery.
func NewDelivery(d DeliveryDeps) *Delivery {
	return &Delivery{DeliveryDeps: d, held: map[method]time.Time{}}
}

// Name is the name the delivery is stored as.
func (d *Delivery) Name() records.DeliveryName { return d.DeliveryDeps.Name }

// Diagnose says in a few words why the platform takes no messages.
func (d *Delivery) Diagnose(ctx context.Context) string { return d.DeliveryDeps.Diagnose(ctx) }

// Destination is the chat user that a GitHub account is linked to, if it is.
func (d *Delivery) Destination(ctx context.Context, account records.GitHubUserID) (string, bool, error) {
	link, linked, err := d.Records.Link(ctx, account)
	if err != nil || !linked {
		return "", false, err
	}
	return userName(link.Chat), true, nil
}

// userName names a chat user in one text, as "<tenant>/<ID>".
func userName(u chat.User) string { return url.PathEscape(u.Tenant) + "/" + url.PathEscape(u.ID) }

// parseUser reads back a text that userName gave.
func parseUser(s string) (chat.User, error) {
	tenant, id, _ := strings.Cut(s, "/")
	tenant, terr := url.PathUnescape(tenant)
	id, ierr := url.PathUnescape(id)
	if err := errors.Join(terr, ierr); err != nil || id == "" {
		return chat.User{}, fmt.Errorf("%q names no chat user", s)
	}
	return chat.User{Tenant: tenant, ID: id}, nil
}

// method is a kind of call to the platform, which limits how often each may be
// made.
type method string

// The methods. A DM, a post and a reply are all new messages.
const (
	callMessage method = "message"
	callEdit    method = "edit"
	callReact   method = "react"
	callName    method = "name"
)

// answer is what the platform made of a call.
type answer int

const (
	// answerTaken is a call that was carried out.
	answerTaken answer = iota
	// answerRefused is a call that the platform will never take, and was not
	// carried out.
	answerRefused
	// answerUnclear is a call that failed inside the platform. It may have been
	// carried out, and is not made again.
	answerUnclear
	// answerWait is a call that was not made, or that was not taken because there
	// were too many. The job is tried again.
	answerWait
	// answerLost is a call that failed in another way or got no answer. It may have
	// been carried out. The job is tried again.
	answerLost
)

// errAgain ends the work on a job that has to be tried again. The job's result
// says why.
var errAgain = errors.New("the job has to be tried again")

// heldFor says how long the platform still asks for no call of a method.
func (d *Delivery) heldFor(m method) time.Duration {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.held[m].Sub(d.Now())
}

// hold keeps this copy from calling a method for a while.
func (d *Delivery) hold(m method, wait time.Duration) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if until := d.Now().Add(wait); until.After(d.held[m]) {
		d.held[m] = until
	}
}

// Handle shows a job's entries to their destination. It makes the calls that can
// be repeated without effect first, which are the edits and the reactions, and
// the one that sends a new message last. So a job that is tried again because of
// one of the first has sent nothing yet.
func (d *Delivery) Handle(ctx context.Context, job queue.Job) queue.Result {
	h := &handling{Delivery: d, job: job, prs: map[records.PRRef]*standing{}, names: map[chat.User]string{}}
	h.res.Items = make([]queue.ItemResult, len(job.Items))
	for _, it := range job.Items {
		h.prs[it.Entry.PR] = &standing{notes: it.Notes, state: it.Shows}
	}
	work := h.channel
	if len(job.Items) > 0 && job.Items[0].Entry.Account != 0 {
		work = h.person
	}
	if err := work(ctx); err != nil && !errors.Is(err, errAgain) {
		h.res.Err = err
	}
	for i, it := range job.Items {
		s := h.prs[it.Entry.PR]
		h.res.Items[i].Notes, h.res.Items[i].State = s.notes, s.state
	}
	return h.res
}

// handling is the work on one job.
type handling struct {
	*Delivery
	job queue.Job
	res queue.Result
	prs map[records.PRRef]*standing

	// rules are every rule, once they have been read.
	rules []records.Rule
	// names are the chat users' names that were read, and noNames is set once
	// reading one failed in a way that the next would too.
	names   map[chat.User]string
	noNames bool
}

// standing is what the destination shows of one pull request, as the work goes
// on.
type standing struct {
	notes map[string]string
	state records.PostState
	// checked is set once the post's state has been looked at, and refused says why
	// the edit of the post was refused, if it was.
	checked bool
	refused string
}

// The delivery's notes about a pull request.
const (
	// notePost is the reference of the channel's post, and noteMentions whom it
	// mentions, as mentionNote gives it.
	notePost     = "post"
	noteMentions = "mentions"
	// noteChecks is the reference of the last checks failed DM, and noteHead the
	// head commit it is about.
	noteChecks = "checks"
	noteHead   = "head"
	// noteLate is there if the post or the DM says that it is late.
	noteLate = "late"
)

// call makes one call, unless the platform has asked for no more of its method.
// The error of an answer after which the job is tried again is errAgain. Any
// other says why the call was refused.
func (h *handling) call(ctx context.Context, m method, send func() error) (answer, error) {
	if err := ctx.Err(); err != nil {
		return answerWait, h.again(0, "there was no time left for the job")
	}
	if wait := h.heldFor(m); wait > 0 {
		return answerWait, h.again(wait, "the platform asked for a wait")
	}
	err := send()
	if err == nil {
		h.res.Reached = true
		return answerTaken, nil
	}
	wait, limited := chat.IsRateLimited(err)
	switch {
	case limited:
		h.hold(m, wait)
		return answerWait, h.again(wait, err.Error())
	case chat.IsUnclear(err):
		return answerUnclear, err
	case chat.IsPermanent(err), m == callReact && chat.LacksAccess(err):
		return answerRefused, err
	}
	return answerLost, h.again(0, err.Error())
}

func (h *handling) again(wait time.Duration, why string) error {
	h.res.Again, h.res.Wait, h.res.Why = true, wait, why
	return errAgain
}

// send makes the call that sends the job's new message for the item i. sent is
// false if the message was refused.
func (h *handling) send(ctx context.Context, i int, send func() (chat.MessageRef, error)) (ref chat.MessageRef, sent bool, err error) {
	_, err = h.call(ctx, callMessage, func() (err error) { ref, err = send(); return err })
	switch {
	case errors.Is(err, errAgain):
		return "", false, err
	case err != nil:
		h.refuse(i, err.Error())
		return "", false, nil
	}
	h.res.Sent = true
	h.told(i)
	return ref, true, nil
}

func (h *handling) told(i int) { h.res.Items[i].Outcome = queue.Told }

func (h *handling) refuse(i int, why string) {
	h.res.Items[i].Outcome, h.res.Items[i].Why = queue.Refused, why
}

// logRefused logs a call that was refused for an item which something else was
// done for, so that the item itself is not refused.
func (h *handling) logRefused(it queue.Item, what, why string) {
	h.Log.Warn("notification", "event", string(it.Entry.Event), "pr", refAttr(it.Entry.PR), "delivery", string(h.Name()), "to", h.job.Destination,
		"outcome", what+" refused", "err", why)
}
