// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package app

import (
	"context"
	"errors"
	"net/url"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/pullcue/pullcue/internal/catchup"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/queue"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/slackapp"
	"github.com/pullcue/pullcue/internal/status"
)

// statusLimit bounds the reading of each fact, for the status page and for a
// check for alerts.
const statusLimit = 5 * time.Second

// statusFacts reads what the status page shows of the whole deployment.
func (a *App) statusFacts(ctx context.Context) status.Facts { return a.readFacts(ctx, true) }

// alertFacts reads what problems are judged from. It leaves out the numbers
// of repositories, which take a call for each installation, where alerts go,
// and who can sign in to see the page.
func (a *App) alertFacts(ctx context.Context) status.Facts { return a.readFacts(ctx, false) }

// publicAlertOpen reports whether the alert that the GitHub App is public is
// open, so that the status page asks GitHub afresh: another copy may have
// raised it, and an answer kept from before would leave it off the page.
// When the alerts cannot be read it is not, since the status page would
// otherwise ask GitHub at each view.
func (a *App) publicAlertOpen(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, statusLimit)
	defer cancel()
	open, err := a.Records.Alerts(ctx)
	if err != nil {
		return false
	}
	return slices.ContainsFunc(open, func(r records.Alert) bool {
		return r.Key == status.KeyGitHubPublic && r.Resolution == ""
	})
}

// readFacts reads the facts from GitHub, Slack and the store, with those only
// the status page shows if forPage is set. They are read at once, each with
// its own limit, and one that fails leaves the others whole. Who can sign in
// comes last, since it is worked out from the installations.
func (a *App) readFacts(ctx context.Context, forPage bool) status.Facts {
	checkGitHub := a.GitHub.CheckForAlerts
	if forPage {
		fresh := a.publicAlertOpen(ctx)
		checkGitHub = func(ctx context.Context, spec githubapp.Spec) githubapp.AppCheck {
			return a.GitHub.CheckForPage(ctx, spec, fresh)
		}
	}
	var f status.Facts
	var check githubapp.AppCheck
	var wg sync.WaitGroup
	read := func(fn func(ctx context.Context)) {
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(ctx, statusLimit)
			defer cancel()
			fn(ctx)
		})
	}
	read(func(ctx context.Context) {
		check = checkGitHub(ctx, githubapp.CurrentSpec())
		f.App, f.Installations = githubFacts(check, a.Config.GitHub.WebURL)
	})
	read(func(ctx context.Context) { f.Webhooks = webhookFacts(a.GitHub.Deliveries(ctx, "")) })
	read(func(ctx context.Context) { f.Slack = slackFacts(ctx, a.Slack) })
	read(func(ctx context.Context) { f.CatchUp = catchUpFacts(a.Records.CatchUp(ctx)) })
	read(func(ctx context.Context) { f.Looks = a.lookFacts(ctx) })
	if forPage {
		read(func(ctx context.Context) { f.Alerts = a.alertsTo(ctx) })
	}
	wg.Wait()
	if forPage {
		f.Queue = queueFacts(a.Worker.Snapshot())
		f.Access = a.access(ctx, check)
	}
	return f
}

// githubFacts turns the GitHub check into the registration and the
// installations. web is GitHub's web address, whose host says where the
// installations are.
func githubFacts(c githubapp.AppCheck, web string) (status.App, status.Installations) {
	if c.Err != nil {
		return status.App{Err: c.Err, Refused: c.Refused(), NoSuchApp: c.NoSuchApp()},
			status.Installations{Err: errors.New("the GitHub App itself could not be read")}
	}
	reg := c.Registration
	app := status.App{Name: reg.Name, Slug: reg.Slug, Owner: reg.Owner.Login, Differences: c.Differences,
		Excess: reg.ExcessWarning(web, c.Excess), PublicErr: c.PublicErr}
	if c.Public {
		app.Public = reg.PublicWarning(web).Lines()
	}
	host := ""
	if u, err := url.Parse(web); err == nil {
		host = u.Host
	}
	if c.InstallationsErr != nil {
		return app, status.Installations{Err: c.InstallationsErr}
	}
	list := make([]status.Installation, 0, len(c.Installations))
	for _, i := range c.Installations {
		list = append(list, status.Installation{
			Account:         i.Account.Login,
			Suspended:       i.Suspended(),
			Repositories:    i.Repositories,
			RepositoriesErr: i.RepositoriesErr,
		})
	}
	ignored := make([]string, 0, len(c.Ignored))
	for _, i := range c.Ignored {
		ignored = append(ignored, i.Account.Name())
	}
	return app, status.Installations{Host: host, List: list, Ignored: ignored}
}

// webhook is one webhook in a page of GitHub's delivery log. A place is an
// attempt's index in the page, which is newest first, so it orders attempts
// made in the same second too.
type webhook struct {
	// newest and first are the latest and the earliest attempt to send it
	// on the page, and firstPlace the place of the earliest.
	newest, first githubapp.Attempt
	firstPlace    int
	// accepted is whether any of its attempts was accepted, the rule
	// catch-up uses, so one that failed and was then redelivered counts as
	// accepted, and one that failed every time does not. acceptedPlace is
	// the place of the latest accepted attempt.
	accepted      bool
	acceptedPlace int
	// redelivered is whether any of its attempts was GitHub sending it
	// again.
	redelivered bool
}

// webhooks gathers a page of GitHub's delivery log into webhooks, in the
// order of their newest attempts, newest first. Each attempt names its
// webhook by GUID, and one that names none is a webhook of its own.
func webhooks(attempts []githubapp.Attempt) []*webhook {
	byGUID := make(map[string]*webhook, len(attempts))
	var all []*webhook
	for place, at := range attempts {
		w := byGUID[at.GUID]
		if w == nil {
			w = &webhook{newest: at}
			all = append(all, w)
			if at.GUID != "" {
				byGUID[at.GUID] = w
			}
		}
		w.first, w.firstPlace = at, place
		if at.OK() && !w.accepted {
			w.accepted, w.acceptedPlace = true, place
		}
		w.redelivered = w.redelivered || at.Redelivery
	}
	return all
}

// webhookFacts sums up the first page of GitHub's delivery log, and the
// webhooks failing now. next is the cursor of the second page, empty if
// there is none.
func webhookFacts(attempts []githubapp.Attempt, next string, err error) status.Webhooks {
	if err != nil {
		return status.Webhooks{Err: err}
	}
	all := webhooks(attempts)
	w := status.Webhooks{Sent: len(all)}
	if len(attempts) > 0 {
		w.Newest = delivery(attempts[0])
	}
	for _, h := range all {
		if h.accepted {
			w.Accepted++
		}
	}
	addFailing(&w, all, next != "")
	return w
}

// addFailing sets what w says of the webhooks failing now: those never
// accepted, with nothing accepted since they were first sent. The ones
// that AsksAgain rules out are left out altogether. Counting from
// when a webhook was first sent, and not from its newest attempt, keeps one
// that PullCue can never handle from looking like an outage each time it is
// sent again, while others are accepted.
//
// The failures are lasting if one of the webhooks was sent again and failed
// again. On a deployment so busy that the attempts sent again have left the
// page, a page with nothing accepted counts too, if the log goes on after
// it, as more says.
func addFailing(w *status.Webhooks, all []*webhook, more bool) {
	var counted []*webhook
	// accepted is the place of the newest accepted attempt, if any is.
	anyAccepted, accepted := false, 0
	for _, h := range all {
		if !catchup.AsksAgain(h.newest) {
			continue
		}
		counted = append(counted, h)
		if h.accepted && (!anyAccepted || h.acceptedPlace < accepted) {
			anyAccepted, accepted = true, h.acceptedPlace
		}
	}
	w.Proven = anyAccepted
	for _, h := range counted {
		// One whose earliest attempt here is a redelivery was first sent
		// before the page begins, so before anything accepted on it.
		if h.accepted || anyAccepted && (h.first.Redelivery || h.firstPlace > accepted) {
			continue
		}
		if w.Failing == 0 {
			w.FailingNewest = delivery(h.newest)
		}
		if w.Failing == 0 || h.first.DeliveredAt.Before(w.FailingSince) {
			w.FailingSince = h.first.DeliveredAt
		}
		w.Failing++
		w.Lasting = w.Lasting || h.redelivered
	}
	if w.Failing > 0 && !anyAccepted && more {
		w.Lasting = true
	}
}

// delivery turns an attempt into the status page's form of it.
func delivery(at githubapp.Attempt) status.Delivery {
	return status.Delivery{At: at.DeliveredAt, Event: at.Event, Action: at.Action,
		Accepted: at.OK(), Outcome: at.Status, Code: at.StatusCode, AskedAfterSetup: catchup.AsksAfterSetup(at)}
}

// slackFacts reads the install model with the bot token and, for an
// org-level install, the workspaces the app has been added to.
func slackFacts(ctx context.Context, c *slackapp.Client) status.Slack {
	res := c.Check(ctx, "", slackapp.CurrentSpec())
	if !res.Bot.Accepted() {
		err := res.Bot.Err
		if err == nil {
			err = errors.New("there is no bot token")
		}
		return status.Slack{Err: err, Reason: res.Bot.Reason}
	}
	s := status.Slack{
		OrgLevel:  res.Install.OrgLevel,
		Grid:      res.Install.EnterpriseID != "",
		Workspace: res.Workspace,
		Bot:       res.BotName,
		Problems:  res.Problems(),
	}
	if s.OrgLevel {
		ws, err := c.Workspaces(ctx)
		s.WorkspacesErr = err
		for _, w := range ws {
			s.Workspaces = append(s.Workspaces, w.Name)
		}
	}
	return s
}

// queueFacts turns how the queue stands into what the page shows of it.
func queueFacts(s queue.Snapshot) status.Queue {
	q := status.Queue{ReadAt: s.At, Waiting: s.Entries, Destinations: s.Destinations, Oldest: s.Oldest, Held: s.Held, HeldUntil: s.HeldUntil}
	for _, sv := range s.Services {
		q.Refused += sv.Refused
		q.Expired += sv.Expired
		if !sv.Failing.IsZero() {
			q.Troubles = append(q.Troubles, status.Trouble{Service: deliveryLabels[sv.Delivery], Since: sv.Failing, Answer: sv.Answer, Diagnosis: sv.Diagnosis})
		}
	}
	return q
}

// catchUpFacts turns the catch-up record into its last finished pass.
func catchUpFacts(c records.CatchUp, found bool, err error) status.CatchUp {
	if err != nil {
		return status.CatchUp{Err: err}
	}
	return status.CatchUp{Found: found, FinishedAt: c.FinishedAt, FirstStart: c.FirstStart, SetupPending: c.SetupPending}
}

// lookFacts reads which repositories are still to be looked at. A damaged record is
// left out, as a damaged entry of the queue is: the repository is not looked at, the
// log has an error that says so, and nothing would take a line about it off the page
// until the repository misses another webhook.
func (a *App) lookFacts(ctx context.Context) status.Looks {
	looks, _, err := a.Records.Looks(ctx)
	if err != nil || len(looks) == 0 {
		return status.Looks{Err: err}
	}
	oldest := slices.MinFunc(looks, func(x, y records.Look) int { return x.WaitingSince.Compare(y.WaitingSince) })
	return status.Looks{Waiting: len(looks), Oldest: oldest.WaitingSince, HeldUntil: a.Looker.HeldUntil(oldest.Installation)}
}

// copyName is the name of this copy of PullCue: its hostname, which is the
// pod's name on Kubernetes.
func copyName() string {
	name, err := os.Hostname()
	if err != nil || name == "" {
		return "unknown"
	}
	return name
}
