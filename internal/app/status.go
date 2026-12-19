package app

import (
	"context"
	"errors"
	"sync"
	"time"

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
		return status.App{Err: c.Err},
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

// webhookFacts sums up the first page of GitHub's delivery log, which is
// newest first. Each attempt names its webhook by GUID, and a webhook sent
// again is counted once. It counts as accepted if any of its attempts was,
// the rule catch-up uses, so one that failed and was then redelivered
// counts as accepted, and one that failed every time does not.
func webhookFacts(attempts []githubapp.Attempt, _ string, err error) status.Webhooks {
	if err != nil {
		return status.Webhooks{Err: err}
	}
	var w status.Webhooks
	accepted := make(map[string]bool, len(attempts))
	for _, at := range attempts {
		ok, seen := accepted[at.GUID]
		switch {
		case at.GUID == "" || !seen:
			w.Sent++
			if at.OK() {
				w.Accepted++
			}
		case at.OK() && !ok:
			w.Accepted++
		}
		if at.GUID != "" {
			accepted[at.GUID] = ok || at.OK()
		}
	}
	if len(attempts) > 0 {
		d := attempts[0]
		w.Newest = status.Delivery{At: d.DeliveredAt, Event: d.Event, Action: d.Action,
			Accepted: d.OK(), Outcome: d.Status, Code: d.StatusCode}
	}
	return w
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
