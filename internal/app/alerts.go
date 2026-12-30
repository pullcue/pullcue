// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package app

import (
	"context"
	"net/url"
	"slices"
	"time"

	"github.com/pullcue/pullcue/internal/alerts"
	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/config"
	"github.com/pullcue/pullcue/internal/slackapp"
	"github.com/pullcue/pullcue/internal/status"
)

// newAlerts returns what checks for problems and tells of them, or nil if
// alerts are off.
func (a *App) newAlerts(version string) *alerts.Runner {
	to := a.Config.AlertsTo
	if to.ChannelID == "" && to.UserID == "" {
		return nil
	}
	dest := alerts.Destination{Channel: chat.Channel{ID: to.ChannelID}}
	if to.UserID != "" {
		dest = alerts.Destination{User: alertsUser(a.Config, a.Slack)}
	}
	host := ""
	if u, err := url.Parse(a.Config.BaseURL); err == nil {
		host = u.Host
	}
	me := a.Status.ThisCopy()
	return alerts.NewRunner(alerts.Deps{
		Records:   a.Records,
		Sender:    a.Slack,
		Directory: a.Slack,
		To:        dest,
		Deployment: func(ctx context.Context) alerts.Reading {
			f := a.alertFacts(ctx)
			return reading(f, me.Started, a.now())
		},
		Socket: func() (alerts.Problem, bool) {
			p, ok := status.SocketAlert(a.Status.ThisCopy(), a.now())
			return problem(p), ok
		},
		Name:    me.Name,
		Started: me.Started,
		Version: version,
		Host:    host,
		Now:     a.now,
		Log:     a.log.With("component", "alerts"),
	})
}

// alertsUser is the Slack user that alerts go to, or zero if they go to a channel
// or are off.
func alertsUser(cfg config.Config, slack *slackapp.Client) chat.User {
	if cfg.AlertsTo.UserID == "" {
		return chat.User{}
	}
	return chat.User{Tenant: slack.Install().Tenant(), ID: cfg.AlertsTo.UserID}
}

// reading judges the facts for a check. started is when this copy started.
//
// A key is unknown if a fact it needs could not be read, and then another copy may
// learn more. So it may when catch-up is unknown only because this copy is young.
// Catch-up rests on two facts. If one of them shows a problem, catch-up is present
// although the other could not be read, and the check counts as whole: another copy
// could at most give a second reason. If webhooks are unknown although the log was
// read, no copy can settle them, since all of them see the same log.
func reading(f status.Facts, started, now time.Time) alerts.Reading {
	present, unknown := status.Alerts(f, started, now)
	r := alerts.Reading{Unknown: unknown, Whole: !slices.ContainsFunc(unknown, func(key string) bool {
		return key != status.KeyWebhooks || f.Webhooks.Err != nil
	})}
	for _, p := range present {
		r.Present = append(r.Present, problem(p))
	}
	return r
}

// problem turns a judged problem into the form the checks take.
func problem(p status.Alert) alerts.Problem {
	return alerts.Problem{Key: p.Key, Level: string(p.Level), Title: p.Title, Lines: p.Lines, Wait: p.Wait}
}

// alertFailure gives the status page this copy's last failure to post an
// alert.
func (a *App) alertFailure() (status.AlertFailure, bool) {
	if a.Alerts == nil {
		return status.AlertFailure{}, false
	}
	f, failed := a.Alerts.LastFailure()
	return status.AlertFailure{At: f.At, Reason: f.Reason}, failed
}

// alertsTo says where alerts go and asks Slack about it: for a channel, its
// name and whether the bot is in it, and for a user, their name and whether
// their account has been deactivated.
func (a *App) alertsTo(ctx context.Context) status.AlertsTo {
	to := status.AlertsTo{ChannelID: a.Config.AlertsTo.ChannelID, UserID: a.Config.AlertsTo.UserID}
	switch {
	case to.ChannelID != "":
		to.ChannelName, to.InChannel, to.Err = a.Slack.Membership(ctx, chat.Channel{ID: to.ChannelID})
	case to.UserID != "":
		var account chat.Account
		account, to.UserKnown, to.Err = a.Slack.Account(ctx, chat.User{ID: to.UserID})
		to.UserHandle, to.UserDeactivated = account.Handle, account.Deactivated
	}
	return to
}
