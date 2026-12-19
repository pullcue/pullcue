package app

import (
	"context"
	"errors"
	"os"
	"sync"
	"time"

	"github.com/pullcue/pullcue/internal/catchup"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/slackapp"
	"github.com/pullcue/pullcue/internal/status"
)

// statusLimit bounds the reading of each fact on the status page.
const statusLimit = 5 * time.Second

// statusFacts reads what the status page shows of the whole deployment from
// GitHub, Slack and the store. The facts are read at once, each with its own
// limit, and one that fails leaves the others whole.
func (a *App) statusFacts(ctx context.Context) status.Facts {
	var f status.Facts
	var wg sync.WaitGroup
	read := func(fn func(ctx context.Context)) {
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(ctx, statusLimit)
			defer cancel()
			fn(ctx)
		})
	}
	read(func(ctx context.Context) {
		f.App, f.Installations = githubFacts(a.GitHub.Check(ctx, githubapp.CurrentSpec()), a.Config.GitHub.WebURL)
	})
	read(func(ctx context.Context) { f.Webhooks = webhookFacts(a.GitHub.Deliveries(ctx, "")) })
	read(func(ctx context.Context) { f.Slack = slackFacts(ctx, a.Slack) })
	read(func(ctx context.Context) { f.CatchUp = catchUpFacts(a.Records.CatchUp(ctx)) })
	wg.Wait()
	return f
}

// githubFacts turns the GitHub check into the registration and the
// installations. web is GitHub's web address.
func githubFacts(c githubapp.AppCheck, web string) (status.App, status.Installations) {
	if c.Err != nil {
		return status.App{Err: c.Err, Refused: c.Refused(), NoSuchApp: c.NoSuchApp()},
			status.Installations{Err: errors.New("not listed, since the GitHub App's registration could not be read")}
	}
	reg := c.Registration
	app := status.App{Name: reg.Name, Slug: reg.Slug, Owner: reg.Owner.Login, Differences: c.Differences, PublicErr: c.PublicErr}
	if c.Public {
		app.Danger = reg.PublicWarning(web).Lines()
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
		ignored = append(ignored, i.Account.Login)
	}
	return app, status.Installations{List: list, Ignored: ignored}
}

// webhook is one webhook in GitHub's delivery log.
type webhook struct {
	// newest is the latest attempt to send it, and first when the earliest
	// was made.
	newest githubapp.Attempt
	first  time.Time
	// accepted is whether any of its attempts was accepted, the rule
	// catch-up uses, so one that failed and was then redelivered counts as
	// accepted, and one that failed every time does not.
	accepted bool
}

// webhooks gathers a page of GitHub's delivery log, which is newest first,
// into webhooks, in the order of their newest attempts. Each attempt names
// its webhook by GUID, and one that names none is a webhook of its own.
func webhooks(attempts []githubapp.Attempt) []*webhook {
	byGUID := make(map[string]*webhook, len(attempts))
	var all []*webhook
	for _, at := range attempts {
		w := byGUID[at.GUID]
		if w == nil {
			w = &webhook{newest: at, first: at.DeliveredAt}
			all = append(all, w)
			if at.GUID != "" {
				byGUID[at.GUID] = w
			}
		}
		if at.DeliveredAt.Before(w.first) {
			w.first = at.DeliveredAt
		}
		w.accepted = w.accepted || at.OK()
	}
	return all
}

// webhookFacts sums up the first page of GitHub's delivery log, and the
// webhooks failing now: those from the newest back to the first accepted
// one, leaving out the ones catch-up would not ask for again.
func webhookFacts(attempts []githubapp.Attempt, _ string, err error) status.Webhooks {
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
	for _, h := range all {
		if !catchup.AsksAgain(h.newest) {
			continue
		}
		if h.accepted {
			break
		}
		if w.Failing == 0 {
			w.FailingNewest = delivery(h.newest)
		}
		if w.Failing == 0 || h.first.Before(w.FailingSince) {
			w.FailingSince = h.first
		}
		w.Failing++
	}
	return w
}

// delivery turns an attempt into the status page's form of it.
func delivery(at githubapp.Attempt) status.Delivery {
	return status.Delivery{At: at.DeliveredAt, Event: at.Event, Action: at.Action,
		Accepted: at.OK(), Outcome: at.Status, Code: at.StatusCode}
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
		Model:     res.Install.Model(),
		OrgLevel:  res.Install.OrgLevel,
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

// catchUpFacts turns the catch-up record into its last finished pass.
func catchUpFacts(c records.CatchUp, found bool, err error) status.CatchUp {
	if err != nil {
		return status.CatchUp{Err: err}
	}
	return status.CatchUp{Found: found, FinishedAt: c.FinishedAt}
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
