// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

// Package app wires PullCue together and runs it.
package app

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pullcue/pullcue/internal/alerts"
	"github.com/pullcue/pullcue/internal/catchup"
	"github.com/pullcue/pullcue/internal/config"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/linking"
	"github.com/pullcue/pullcue/internal/metrics"
	"github.com/pullcue/pullcue/internal/notify"
	"github.com/pullcue/pullcue/internal/pass"
	"github.com/pullcue/pullcue/internal/peopleleft"
	"github.com/pullcue/pullcue/internal/poll"
	"github.com/pullcue/pullcue/internal/queue"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/router"
	"github.com/pullcue/pullcue/internal/rules"
	"github.com/pullcue/pullcue/internal/settings"
	"github.com/pullcue/pullcue/internal/setup"
	"github.com/pullcue/pullcue/internal/signin"
	"github.com/pullcue/pullcue/internal/slackapp"
	"github.com/pullcue/pullcue/internal/slackui"
	"github.com/pullcue/pullcue/internal/status"
	"github.com/pullcue/pullcue/internal/store"
)

// shutdownWait is how long a shutdown waits for requests in flight.
const shutdownWait = 30 * time.Second

// App is every object PullCue is built from.
type App struct {
	Config   config.Config
	Store    store.Store
	Records  *records.DB
	GitHub   *githubapp.App
	Webhooks *githubapp.Webhooks
	Slack    *slackapp.Client
	// Linker links GitHub accounts to chat users, and serves the pages for it.
	Linker *linking.Linker
	// Passes handles GitHub's webhooks about pull requests, and puts what people
	// are to be told in the queue. Worker tells them.
	Passes *pass.Runner
	Worker *queue.Worker
	// Rules lists, adds, changes and deletes channel rules.
	Rules *rules.Service
	// Settings reads and changes what people have chosen to be told.
	Settings *settings.Service
	// UI handles Slack's commands, interactions and events.
	UI *slackui.UI
	// Socket receives Slack's commands, interactions and events.
	Socket *slackapp.Socket
	// CatchUp finds the webhooks PullCue missed, records the repositories to look at
	// and asks GitHub again for the others.
	CatchUp *catchup.Runner
	// Looker looks at what changed in the repositories that missed webhooks.
	Looker *catchup.Looker
	// Poller asks GitHub every few minutes which pull requests changed.
	Poller *poll.Poller
	// PeopleLeft removes what is stored about people who have left.
	PeopleLeft *peopleleft.Runner
	// Status serves the status page.
	Status *status.Status
	// Alerts tells whoever runs PullCue what is wrong with the deployment.
	// It is nil if alerts are off.
	Alerts *alerts.Runner
	// SignIn asks for a sign-in with GitHub in front of the status page on the
	// main port. It is nil unless the configuration says who can sign in.
	SignIn *signin.Gate
	// Handler serves the main port, and StatusHandler the local port, which
	// has the status page alone.
	Handler       http.Handler
	StatusHandler http.Handler
	// statusAddr is the address the local port listens on, set when it is
	// opened and before anything is served.
	statusAddr net.Addr

	// told counts the changes that people were told of because a round found them.
	told atomic.Int64
	// uninstall removes the GitHub App from the accounts that do not own it.
	uninstall *uninstaller
	// installedAsks and installedReads limit how often the page after installing asks
	// GitHub and reads the store.
	installedAsks, installedReads perMinute
	// signIns limits how often a sign-in to the status page asks GitHub.
	signIns perMinute

	now func() time.Time
	// log has no component. What uses it adds one.
	log *slog.Logger
}

// Build constructs every object from the configuration. Close releases what
// it opened. Its status page and alerts name the version "dev".
func Build(ctx context.Context, cfg config.Config, log *slog.Logger) (*App, error) {
	st, err := openStore(ctx, cfg, storeOptions(cfg, log.With("component", "store")))
	if err != nil {
		return nil, fmt.Errorf("opening the store: %w", err)
	}
	a, err := build(cfg, log, "dev", st, NewGitHubApp(cfg), NewSlackClient(cfg), metrics.New("dev"))
	if err != nil {
		return nil, errors.Join(err, st.Close())
	}
	return a, nil
}

// build constructs every object around the store and the two clients, which
// Run has already used for the startup checks. version is shown on the status
// page and in alerts. What the objects do is counted in m; the caller has the two
// clients do the same. GitHub's limits are the exception, because build has them
// reported to the looks and the rounds as well. The App closes the store, unless build
// fails.
//
// Each object gets a logger that names its part of PullCue as the component, which
// docs/implementation.md lists.
func build(cfg config.Config, log *slog.Logger, version string, st store.Store, gh *githubapp.App, slack *slackapp.Client, m *metrics.Metrics) (*App, error) {
	st = store.Observed(st, m.StoreOperation)
	signer, err := linking.NewSigner(cfg.GitHub.ClientSecret.Reveal())
	if err != nil {
		return nil, fmt.Errorf("the linking signer needs %s: %w", config.VarGitHubClientSecret, err)
	}
	signInSigner, err := signin.NewSigner(cfg.GitHub.ClientSecret.Reveal())
	if err != nil {
		return nil, fmt.Errorf("the sign-in's signer needs %s: %w", config.VarGitHubClientSecret, err)
	}
	db := records.New(st)
	oauth := githubapp.NewOAuth(cfg.GitHub.ClientID, cfg.GitHub.ClientSecret.Reveal(),
		cfg.GitHub.WebURL, cfg.GitHub.APIURL, cfg.ConnectURL())
	oauth.Observe = m.GitHubCall
	linker := linking.NewLinker(linking.Deps{
		Records:   db,
		OAuth:     oauth,
		Signer:    signer,
		Sender:    slack,
		Directory: slack,
		GitHub:    installations{gh},
		Now:       time.Now,
		Log:       log.With("component", "linking"),
		Platform:  "Slack",
		GitHubWeb: cfg.GitHub.WebURL,
		Address:   cfg.ConnectURL(),
	})
	places := deliveries(db)
	slackDelivery := notify.NewDelivery(notify.DeliveryDeps{
		Name:      SlackDelivery,
		Records:   db,
		Sender:    slack,
		Directory: slack,
		Reactions: notify.Reactions{
			Approved: cfg.Reactions.Approved,
			ReReview: cfg.Reactions.ReReview,
			Merged:   cfg.Reactions.Merged,
			Closed:   cfg.Reactions.Closed,
		},
		GitHubWeb: cfg.GitHub.WebURL,
		Diagnose:  slack.Diagnose,
		Now:       time.Now,
		Log:       log.With("component", "notify"),
	})
	// The poller is made last of the three, because it makes passes, which wake the worker.
	var poller *poll.Poller
	worker := queue.NewWorker(queue.Deps{
		Records:    db,
		Deliveries: []queue.Delivery{slackDelivery},
		Name:       copyName(),
		Now:        time.Now,
		Log:        log.With("component", "queue"),
		Count: func(e records.Entry, outcome string) {
			m.Notification(string(e.Event), string(e.Delivery), outcome)
		},
		Behind: func(ctx context.Context, before time.Time) (bool, error) { return poller.Behind(ctx, before) },
	})
	passes := pass.NewRunner(pass.Deps{
		Records:    db,
		GitHub:     installations{gh},
		Deliveries: []pass.Delivery{slackDelivery},
		Settings:   places,
		Channels:   SlackDelivery,
		Wake:       worker.Wake,
		Now:        time.Now,
		Log:        log.With("component", "pass"),
	})
	allowances := poll.NewAllowances()
	poller = poll.NewPoller(poll.Deps{Records: db, GitHub: installations{gh}, Passes: passes, Allowances: allowances, App: cfg.GitHub.AppID,
		UpToDate: m.CaughtUp, Now: time.Now, Log: log.With("component", "poll")})
	looker := catchup.NewLooker(catchup.LookerDeps{
		Records:    db,
		GitHub:     installations{gh},
		Passes:     passes,
		Allowances: allowances,
		Now:        time.Now,
		Log:        log.With("component", "look"),
	})
	gh.ObserveLimit = func(l githubapp.Limit) {
		m.GitHubLimit(l.Installation, l.Resource, l.Remaining, l.Reset)
		allowances.Observe(l)
	}
	ruleService := rules.NewService(rules.Deps{
		Records:   db,
		GitHub:    installations{gh},
		Directory: slack,
		Sender:    slack,
		Now:       time.Now,
		Log:       log.With("component", "rules"),
		Platform:  "Slack",
	})
	settingsService := settings.NewService(settings.Deps{
		Records:    db,
		GitHub:     installations{gh},
		Sender:     slack,
		Deliveries: places,
		Now:        time.Now,
		Log:        log.With("component", "settings"),
		GitHubWeb:  cfg.GitHub.WebURL,
	})
	uninstall := &uninstaller{gh: gh, db: db, now: time.Now, log: log.With("component", "uninstall")}
	hooks := log.With("component", "webhooks")
	a := &App{
		Config:   cfg,
		Store:    st,
		Records:  db,
		GitHub:   gh,
		Webhooks: githubapp.NewWebhooks(cfg.GitHub.WebhookSecret.Reveal(), receive(hooks, db, servedOnly(uninstall.log, gh, uninstall, handleEvent(hooks, linker, passes)), time.Now), hooks),
		Slack:    slack,
		Linker:   linker,
		Passes:   passes,
		Worker:   worker,
		Rules:    ruleService,
		Settings: settingsService,
		CatchUp:  catchup.NewRunner(catchup.Deps{Records: db, GitHub: gh, Now: time.Now, Log: log.With("component", "catchup"), Wake: looker.Wake}),
		Looker:   looker,
		Poller:   poller,
		PeopleLeft: peopleleft.NewRunner(peopleleft.Deps{Records: db, GitHub: installations{gh}, Linker: linker, Chat: slackPeople{slack}, Rules: ruleService,
			AlertsTo: alertsUser(cfg, slack), Platform: "Slack", Now: time.Now, Log: log.With("component", "peopleleft")}),
		uninstall: uninstall,
		now:       time.Now,
		log:       log,
	}
	a.Webhooks.Observe = m.Webhook
	a.Passes.ToldByRound = func() {
		a.told.Add(1)
		m.CaughtUpChange()
	}
	a.UI = slackui.New(slackui.Deps{Linker: linker, Records: db, Rules: ruleService, Settings: settingsService,
		Delivery: SlackDelivery, PeopleLeft: a.PeopleLeft, Views: slack, Sender: slack, Log: log.With("component", "slackui"), GitHubWeb: cfg.GitHub.WebURL})
	a.Status = status.New(a.statusFacts, a.now, version, copyName())
	a.Socket = slackapp.NewSocket(cfg.Slack.AppToken.Reveal(), slack.APIURL(), a.UI, log.With("component", "socket"))
	a.Socket.Observe(m.SlackCall)
	a.Socket.OnConnection = func(connected bool) {
		a.Status.SetSocket(connected)
		m.SlackSocket(connected)
	}
	m.SlackSocket(false)
	a.Alerts = a.newAlerts(version)
	a.Status.AlertFailure = a.alertFailure
	if cfg.StatusTeam.IsSet() {
		signInLog := log.With("component", "signin")
		who := &viewers{gh: installations{gh}, team: cfg.StatusTeam, now: func() time.Time { return a.now() }, log: signInLog}
		a.SignIn = signin.NewGate(signin.Deps{
			OAuth:  signInOAuth{oauth},
			Signer: signInSigner,
			May:    who.maySee,
			Allow:  func() bool { return a.signIns.allow(a.now(), signInsPerMinute) },
			Secure: isHTTPS(cfg.BaseURL),
			Now:    time.Now,
			Log:    signInLog,
		})
	}
	a.Handler = normalMux(a)
	a.StatusHandler = statusMux(a)
	return a, nil
}

// openStore opens the store the configuration names. It fails with a
// *records.NewerError if a later version of PullCue has converted the store, and
// with records.ErrEarlier if a build from before the first release wrote it.
func openStore(ctx context.Context, cfg config.Config, opts store.Options) (store.Store, error) {
	st, err := store.Open(ctx, cfg.StoreURL, opts)
	if err != nil {
		return nil, err
	}
	if err := records.New(st).OpenFormat(ctx); err != nil {
		return nil, errors.Join(err, st.Close())
	}
	return st, nil
}

// storeOptions are the options the store is opened with in both modes.
func storeOptions(cfg config.Config, log *slog.Logger) store.Options {
	return store.Options{GoogleCredentialsFile: cfg.Firestore.CredentialsFile, Log: log}
}

// NewGitHubApp returns the client that calls GitHub as the app. It opens
// nothing, so the development tool can use it beside a running PullCue.
func NewGitHubApp(cfg config.Config) *githubapp.App {
	return githubapp.NewApp(cfg.GitHub.AppID, cfg.GitHub.PrivateKey.Reveal(), cfg.GitHub.APIURL, cfg.GitHub.GraphQLURL, time.Now)
}

// NewSlackClient returns the client that calls Slack with the bot token.
func NewSlackClient(cfg config.Config) *slackapp.Client {
	return slackapp.NewClient(cfg.Slack.BotToken.Reveal(), "")
}

// validateTimeout bounds the startup validation.
const validateTimeout = 30 * time.Second

// validateGitHub reads the app's registration and logs each way it differs
// from what this release expects. It fails only if GitHub refuses the app's
// credentials. Any other failure is logged, and PullCue starts anyway.
func validateGitHub(ctx context.Context, log *slog.Logger, gh *githubapp.App) error {
	return reportGitHub(log, checkGitHub(ctx, gh, false))
}

// checkGitHub checks the GitHub App's credentials and registration and,
// with installations, lists the installations and counts their
// repositories. That is a token and a call for each installation, so it is
// done only when the setup page may show them.
func checkGitHub(ctx context.Context, gh *githubapp.App, installations bool) githubapp.AppCheck {
	ctx, cancel := context.WithTimeout(ctx, validateTimeout)
	defer cancel()
	if !installations {
		return gh.CheckRegistration(ctx, githubapp.CurrentSpec())
	}
	return gh.Check(ctx, githubapp.CurrentSpec())
}

// reportGitHub logs what checkGitHub found, as validateGitHub describes.
func reportGitHub(log *slog.Logger, c githubapp.AppCheck) error {
	if c.NoSuchApp() {
		return fmt.Errorf("GitHub knows no GitHub App with the ID in %s, so check it: %w", config.VarGitHubAppID, c.Err)
	}
	if c.Refused() {
		return fmt.Errorf("GitHub refused the GitHub App's credentials, so check %s and %s: %w",
			config.VarGitHubAppID, config.VarGitHubPrivateKey, c.Err)
	}
	if c.Err != nil {
		log.Warn("could not read the GitHub App's registration to check it", "err", c.Err)
		return nil
	}
	reg := c.Registration
	for _, d := range c.Differences {
		log.Warn("the GitHub App's registration differs from what this release needs", "github_app", reg.Slug, "difference", d)
	}
	if len(c.Differences) == 0 {
		log.Info("GitHub App checked, it has every permission that PullCue needs", "github_app", reg.Slug, "owner", reg.Owner.Login)
	}
	return nil
}

// reportPublic warns if anyone on GitHub can install the app. It is logged
// in both modes, since the app is as open in either.
func reportPublic(log *slog.Logger, web string, c githubapp.AppCheck) {
	switch {
	case c.Public:
		log.Warn(strings.Join(c.Registration.PublicWarning(web).Lines(), " "), "github_app", c.Registration.Slug)
	case c.PublicErr != nil:
		log.Info("could not check whether the GitHub App is public", "err", c.PublicErr)
	}
}

// reportExcess warns if the app has more permissions than this release needs.
// It is logged in both modes, as reportPublic is.
func reportExcess(log *slog.Logger, web string, c githubapp.AppCheck) {
	if w := c.Registration.ExcessWarning(web, c.Excess); w != nil {
		log.Warn(strings.Join(w, " "), "github_app", c.Registration.Slug)
	}
}

// validateSlack checks the two tokens. The bot token's check keeps the
// install model and the app's ID in the client, and both are logged. It
// fails if Slack refuses either token, so that a refused app-level token is
// reported before the socket starts. Any other failure is logged, and
// PullCue starts anyway. Without the app's ID, messages name the App Home
// tab without linking to it.
func validateSlack(ctx context.Context, log *slog.Logger, c *slackapp.Client, appToken string) error {
	return reportSlack(log, checkSlack(ctx, c, appToken))
}

// checkSlack checks the bot token and the app-level token. The client keeps
// what the bot token's check finds.
func checkSlack(ctx context.Context, c *slackapp.Client, appToken string) slackapp.Check {
	ctx, cancel := context.WithTimeout(ctx, validateTimeout)
	defer cancel()
	return c.Check(ctx, appToken, slackapp.CurrentSpec())
}

// reportSlack logs what checkSlack found, as validateSlack describes.
func reportSlack(log *slog.Logger, res slackapp.Check) error {
	if res.Bot.Refused {
		return fmt.Errorf("the Slack bot token was refused, so check %s. %s: %w", config.VarSlackBotToken, res.Bot.Reason, res.Bot.Err)
	}
	if res.App.Refused {
		return fmt.Errorf("the Slack app-level token was refused, so check %s. %s: %w", config.VarSlackAppToken, res.App.Reason, res.App.Err)
	}
	if res.App.Err != nil {
		log.Warn("could not check the Slack app-level token", "err", res.App.Err)
	}
	if res.Bot.Err != nil {
		log.Warn("could not check the Slack install model", "err", res.Bot.Err)
		return nil
	}
	if res.AppIDErr != nil {
		// Messages of an org-level install never link to the Home tab, so
		// only the check of the two tokens is lost there.
		msg := "could not read the Slack App's ID, so messages will not link to its Home tab, and PullCue cannot tell whether both Slack tokens are from the same Slack App"
		if res.Install.OrgLevel {
			msg = "could not read the Slack App's ID, so PullCue cannot tell whether both Slack tokens are from the same Slack App"
		}
		log.Warn(msg, "err", res.AppIDErr)
	}
	for _, p := range res.Problems() {
		log.Warn("the Slack App's tokens are not as this release needs", "problem", p)
	}
	inst := res.Install
	log.Info("Slack App checked, bot token accepted", "model", inst.Model(), "workspace_id", inst.TeamID,
		"enterprise", inst.EnterpriseID, "bot_user", inst.BotUserID, "slack_app", res.AppID)
	return nil
}

// Close releases what Build opened.
func (a *App) Close() error { return a.Store.Close() }

// eventHandler handles a webhook that took place at a time.
type eventHandler func(ctx context.Context, d githubapp.Delivery, happened time.Time) error

// receive receives every verified webhook of an event PullCue uses, and passes it
// on with the time it took place. That is GitHub's first attempt if PullCue asked
// for the webhook again, which the retried-delivery record holds. Once the webhook
// has been handled or ignored, receive deletes the record, so that those that are
// left are of the webhooks still to come.
//
// If the record cannot be read the webhook fails, and catch-up takes it up. One
// that cannot be deleted holds late notifications for a few minutes at most, and
// is logged.
func receive(log *slog.Logger, db *records.DB, next eventHandler, now func() time.Time) githubapp.HandlerFunc {
	return func(ctx context.Context, d githubapp.Delivery) error {
		received := now()
		first, asked, err := db.Retry(ctx, d.GUID)
		if err != nil {
			return fmt.Errorf("reading when the webhook was first sent: %w", err)
		}
		err = next(ctx, d, router.Happened(first, d.Event, received))
		if asked && (err == nil || errors.Is(err, githubapp.ErrIgnored)) {
			if derr := db.DeleteRetry(ctx, d.GUID); derr != nil {
				log.Warn("could not delete the record of a webhook that was asked for again", "github_delivery", d.GUID, "err", derr)
			}
		}
		return err
	}
}

// servedOnly passes on the webhooks that come from an installation PullCue
// serves, and the ping, which comes from none. So does one that says an
// installation was removed, whoever's it was: PullCue may have served it before the
// app was transferred, and what it stored for it has to go. Any other is ignored,
// whatever it says. If GitHub cannot say who owns the app, the webhook fails, and
// catch-up takes it up.
//
// A webhook that says the app was installed on an account PullCue does not serve
// makes PullCue uninstall it from there. If that fails, the webhook is ignored all
// the same. The timer tries again, and a webhook that fails would hold back late
// notifications and count as one that PullCue cannot receive.
func servedOnly(log *slog.Logger, gh *githubapp.App, uninstall *uninstaller, next eventHandler) eventHandler {
	return func(ctx context.Context, d githubapp.Delivery, happened time.Time) error {
		if _, ping := d.Event.(githubapp.PingEvent); ping {
			return next(ctx, d, happened)
		}
		e, isInstallation := d.Event.(githubapp.InstallationEvent)
		if isInstallation && e.Action == "deleted" {
			return next(ctx, d, happened)
		}
		ok, err := gh.Serves(ctx, d.From.ID)
		if err != nil {
			return fmt.Errorf("reading who owns the GitHub App: %w", err)
		}
		if ok {
			return next(ctx, d, happened)
		}
		if !isInstallation || e.InstallationID == 0 {
			return githubapp.ErrIgnored
		}
		_, o, err := uninstall.remove(ctx, e.InstallationID)
		switch {
		case o == served:
			// The app has another owner than when it was last read.
			return next(ctx, d, happened)
		case o == nothing && err != nil:
			return err
		case err != nil:
			log.Warn("could not uninstall the GitHub App from an account that does not own it; trying again soon",
				"next_in", uninstallInterval, "err", err)
		}
		return githubapp.ErrIgnored
	}
}

// handleEvent notes a ping, tells the linker of a member who left an
// organisation, and passes everything else on to the passes. The webhook's log
// line already names the event's fields.
func handleEvent(log *slog.Logger, linker *linking.Linker, passes *pass.Runner) eventHandler {
	return func(ctx context.Context, d githubapp.Delivery, happened time.Time) error {
		switch e := d.Event.(type) {
		case githubapp.PingEvent:
			log.Info("GitHub ping received", "github_delivery", d.GUID)
			return nil
		case githubapp.OrganizationEvent:
			if e.Action == "member_removed" && e.Member.ID > 0 {
				return linker.MemberRemoved(ctx, records.GitHubUserID(e.Member.ID), e.Member.Login)
			}
			return nil
		}
		return passes.Handle(ctx, d, happened)
	}
}

// slackPeople is what the check for people who have left asks Slack.
type slackPeople struct{ *slackapp.Client }

// Workspaces gives the IDs of the workspaces that an org-level install covers. The
// one workspace of any other install needs no ID to be asked about.
func (s slackPeople) Workspaces(ctx context.Context) ([]string, error) {
	if !s.Install().OrgLevel {
		return []string{""}, nil
	}
	all, err := s.Client.Workspaces(ctx)
	ids := make([]string, len(all))
	for i, w := range all {
		ids[i] = w.ID
	}
	return ids, err
}

// installations makes the GitHub calls of the linker, the passes, the looks, the rounds,
// the rule service, the check for people who have left and the sign-in, each as the
// installation it names, or as the app. An installation PullCue does not serve is
// to them one that does not exist, but for InstallationExists.
type installations struct{ app *githubapp.App }

func (g installations) PullRequest(ctx context.Context, installation int64, owner, name string, number int) (githubapp.PullRequest, bool, error) {
	return g.app.Client(installation).PullRequest(ctx, owner, name, number)
}

func (g installations) PullRequestsUpdatedSince(ctx context.Context, installation int64, owner, name string, since time.Time) (githubapp.UpdatedPullRequests, bool, error) {
	return g.app.Client(installation).PullRequestsUpdatedSince(ctx, owner, name, since)
}

func (g installations) SearchPullRequests(ctx context.Context, installation int64, account string, since time.Time) (githubapp.PullRequestSearch, error) {
	return g.app.Client(installation).SearchPullRequests(ctx, account, since)
}

func (g installations) FinishedRuns(ctx context.Context, installation int64, owner, name, sha, etag string) (githubapp.FinishedRuns, bool, error) {
	return g.app.Client(installation).FinishedRuns(ctx, owner, name, sha, etag)
}

func (g installations) Installations(ctx context.Context) ([]githubapp.Installation, error) {
	all, err := g.app.Installations(ctx)
	if err != nil {
		return nil, err
	}
	var served []githubapp.Installation
	for _, inst := range all {
		ok, err := g.app.Serves(ctx, inst.Account.ID)
		if err != nil {
			return nil, err
		}
		if ok {
			served = append(served, inst)
		}
	}
	return served, nil
}

// served passes on the answer of a lookup, if it is an installation PullCue
// serves.
func (g installations) served(ctx context.Context, inst githubapp.Installation, ok bool, err error) (githubapp.Installation, bool, error) {
	if err != nil || !ok {
		return githubapp.Installation{}, false, err
	}
	if ok, err := g.app.Serves(ctx, inst.Account.ID); err != nil || !ok {
		return githubapp.Installation{}, false, err
	}
	return inst, true, nil
}

func (g installations) UserByID(ctx context.Context, installation, id int64) (githubapp.Account, bool, error) {
	return g.app.Client(installation).UserByID(ctx, id)
}

func (g installations) Membership(ctx context.Context, installation int64, org, login string) (bool, int64, error) {
	return g.app.Client(installation).Membership(ctx, org, login)
}

func (g installations) Members(ctx context.Context, installation int64, org string) ([]githubapp.Account, error) {
	return g.app.Client(installation).Members(ctx, org)
}

// InstallationExists reports whether the app has an installation with the given ID, also
// on an account that PullCue does not serve. What is stored about one that has none is
// deleted, so false is only GitHub's answer that there is none.
func (g installations) InstallationExists(ctx context.Context, id int64) (bool, error) {
	_, ok, err := g.app.Installation(ctx, id)
	return ok, err
}

func (g installations) Repositories(ctx context.Context, installation int64) ([]githubapp.Repository, error) {
	return g.app.Client(installation).Repositories(ctx)
}

func (g installations) InternalRepository(ctx context.Context, installation int64) (githubapp.Repository, bool, error) {
	return g.app.Client(installation).InternalRepository(ctx)
}

func (g installations) RepositoryInstallation(ctx context.Context, owner, name string) (githubapp.Installation, bool, error) {
	inst, ok, err := g.app.RepositoryInstallation(ctx, owner, name)
	return g.served(ctx, inst, ok, err)
}

func (g installations) RepositoryInstallationByID(ctx context.Context, id int64) (githubapp.Installation, bool, error) {
	inst, ok, err := g.app.RepositoryInstallationByID(ctx, id)
	return g.served(ctx, inst, ok, err)
}

func (g installations) Repository(ctx context.Context, installation int64, owner, name string) (githubapp.Repository, bool, error) {
	return g.app.Client(installation).Repository(ctx, owner, name)
}

func (g installations) RepositoryByID(ctx context.Context, installation, id int64) (githubapp.Repository, bool, error) {
	return g.app.Client(installation).RepositoryByID(ctx, id)
}

func (g installations) Team(ctx context.Context, installation int64, org, slug string) (githubapp.Team, bool, error) {
	return g.app.Client(installation).Team(ctx, org, slug)
}

func (g installations) TeamByID(ctx context.Context, installation, org, id int64) (githubapp.Team, bool, error) {
	return g.app.Client(installation).TeamByID(ctx, org, id)
}

func (g installations) TeamMember(ctx context.Context, installation int64, org, slug, login string) (bool, error) {
	return g.app.Client(installation).TeamMember(ctx, org, slug, login)
}

func (g installations) Permission(ctx context.Context, installation int64, owner, name, login string) (string, int64, error) {
	return g.app.Client(installation).Permission(ctx, owner, name, login)
}

// Run loads the configuration from configDir and environ and runs PullCue
// until ctx is done or something fails. version is PullCue's own, which is
// logged at start and shown on the status page and in alerts.
func Run(ctx context.Context, log *slog.Logger, version, configDir string, environ []string) error {
	cfg, warnings, err := loadConfig(configDir, environ)
	if err != nil {
		return fmt.Errorf("loading the configuration: %w", err)
	}
	for _, w := range warnings {
		log.Warn(w)
	}
	return start(ctx, log, version, cfg, NewGitHubApp(cfg), NewSlackClient(cfg))
}

// loadConfig loads the configuration. With the setup token set, a credential
// that is set but cannot be used is kept beside it, for the setup page to
// show. Without the setup token there is no setup mode, so it is an error,
// as any other invalid value is.
func loadConfig(dir string, environ []string) (config.Config, []string, error) {
	cfg, warnings, err := config.LoadWith(dir, environ, config.Options{KeepInvalidCredentials: true})
	if err != nil || cfg.SetupToken.IsSet() || len(cfg.Invalid) == 0 {
		return cfg, warnings, err
	}
	names := slices.Sorted(maps.Keys(cfg.Invalid))
	errs := make([]error, len(names))
	for i, name := range names {
		errs[i] = cfg.Invalid[name]
	}
	return config.Config{}, nil, errors.Join(errs...)
}

// The variables of each half, in the order of their blocks.
var (
	githubVars = []string{config.VarGitHubAppID, config.VarGitHubClientID, config.VarGitHubClientSecret,
		config.VarGitHubPrivateKey, config.VarGitHubWebhookSec}
	slackVars = []string{config.VarSlackBotToken, config.VarSlackAppToken}
)

// half returns what the configuration holds of the half whose variables are
// names.
func half(cfg config.Config, names []string) setup.Half {
	h := setup.Half{Names: names}
	missing := cfg.MissingCredentials()
	for _, name := range names {
		if slices.Contains(missing, name) {
			h.Missing = append(h.Missing, name)
		}
		if err, ok := cfg.Invalid[name]; ok {
			h.Invalid = append(h.Invalid, err.Error())
		}
	}
	return h
}

// start chooses the mode and runs PullCue in it. The setup token alone
// decides: while it is set PullCue is in setup mode, whatever else is
// configured. Without it every variable must be set and every credential
// accepted, or PullCue exits.
func start(ctx context.Context, log *slog.Logger, version string, cfg config.Config, gh *githubapp.App, slack *slackapp.Client) (err error) {
	defer func() {
		// What stops PullCue with an error is logged by main.
		if err == nil {
			log.Info("PullCue has stopped")
		}
	}()
	inSetup := cfg.SetupToken.IsSet()
	switch {
	case inSetup && cfg.BaseURL == "":
		return fmt.Errorf("these variables must be set: %s", config.VarBaseURL)
	case !inSetup:
		if missing := cfg.Missing(); len(missing) > 0 {
			return fmt.Errorf("these variables must be set: %s", strings.Join(missing, ", "))
		}
	}
	log.Info("PullCue is starting, configuration loaded", "version", version, "base_url", cfg.BaseURL)

	m := metrics.New(version)
	if !inSetup {
		m.StartCounts()
		gh.Observe = m.GitHubCall
		slack.Observe(m.SlackCall)
	}

	// The store is opened before GitHub and Slack are called. A copy that
	// stops because the store is newer is started again and again by what runs
	// it, and each start would otherwise use up calls that the later version's
	// copies need: Slack allows few new connections a minute.
	var st store.Store
	if !inSetup {
		if st, err = openStore(ctx, cfg, storeOptions(cfg, log.With("component", "store"))); err != nil {
			return fmt.Errorf("opening the store: %w", err)
		}
		defer func() {
			if cerr := st.Close(); cerr != nil {
				err = errors.Join(err, fmt.Errorf("closing the store: %w", cerr))
			}
		}()
	}

	ghHalf, slackHalf := half(cfg, githubVars), half(cfg, slackVars)
	appToken := cfg.Slack.AppToken.Reveal()
	// A check is nil if its half is not complete, which only setup mode allows.
	var ghCheck *githubapp.AppCheck
	var slackCheck *slackapp.Check
	if ghHalf.Complete() {
		r := checkGitHub(ctx, gh, inSetup)
		ghCheck = &r
		reportPublic(log, cfg.GitHub.WebURL, r)
		reportExcess(log, cfg.GitHub.WebURL, r)
	}
	if slackHalf.Complete() {
		r := checkSlack(ctx, slack, appToken)
		slackCheck = &r
	}
	if inSetup {
		st := newSetupStore(cfg, log.With("component", "store"))
		defer func() {
			if cerr := st.close(); cerr != nil {
				err = errors.Join(err, fmt.Errorf("closing the store: %w", cerr))
			}
		}()
		storeErr := st.openAtStart(ctx, validateTimeout)
		wiz := setup.New(ctx, setup.Deps{
			BaseURL:       cfg.BaseURL,
			Owner:         cfg.GitHub.Owner,
			GitHubWeb:     cfg.GitHub.WebURL,
			GitHubAPI:     cfg.GitHub.APIURL,
			Token:         cfg.SetupToken.Reveal(),
			GitHubSpec:    githubapp.CurrentSpec(),
			SlackSpec:     slackapp.CurrentSpec(),
			GitHub:        ghHalf,
			Slack:         slackHalf,
			GitHubCheck:   ghCheck,
			SlackCheck:    slackCheck,
			RecheckGitHub: func(ctx context.Context) githubapp.AppCheck { return gh.Check(ctx, githubapp.CurrentSpec()) },
			RecheckSlack:  func(ctx context.Context) slackapp.Check { return slack.Check(ctx, appToken, slackapp.CurrentSpec()) },
			NewApp: func(appID int64, pem string) (*githubapp.App, error) {
				key, err := config.ParsePrivateKey(pem)
				if err != nil {
					return nil, err
				}
				return githubapp.NewApp(appID, key, cfg.GitHub.APIURL, cfg.GitHub.GraphQLURL, time.Now), nil
			},
			Store: setup.Store{Name: st.name, InFile: st.kind == store.KindFile, InMemory: st.kind == store.KindMemory,
				Open: st.progress, Err: storeErr},
			Now: time.Now,
			Log: log.With("component", "setup"),
		})
		return runSetup(ctx, log, cfg, wiz, storeErr == nil, m.Handler())
	}

	if err := reportGitHub(log, *ghCheck); err != nil {
		return err
	}
	if err := reportSlack(log, *slackCheck); err != nil {
		return err
	}

	a, err := build(cfg, log, version, st, gh, slack, m)
	if err != nil {
		return err
	}
	a.Linker.ReadOnly = ghCheck.Registration.ReadOnly()

	srv, ln, err := openListener(log, cfg, a.Handler)
	if err != nil {
		return err
	}
	statusSrv, statusLn, err := openStatusListener(log, cfg, a.StatusHandler)
	if err != nil {
		_ = ln.Close()
		return err
	}
	a.statusAddr = statusLn.Addr()
	sides := []sidePort{{"status page", "the status page's local port", statusSrv, statusLn}}
	metricsPort, err := openMetricsListener(log, cfg, m.Handler())
	if err != nil {
		_, _ = ln.Close(), statusLn.Close()
		return err
	}
	sides = append(sides, metricsPort...)

	// The local port, the metrics' port, the socket, the queue's worker and the
	// timers run beside the HTTP server. If either port fails, Slack refuses the
	// app-level token, or a later version of PullCue converts the store, everything
	// stops. The first catch-up pass runs now that the listener is open, so the
	// webhooks it asks for can be received.
	//
	// The worker stops as the requests in flight do, and within their time. What
	// they queue meanwhile waits for another copy, or for the next start.
	ctx, stop := context.WithCancelCause(ctx)
	cancel := func() { stop(nil) }
	defer cancel()
	waitTimers := startTimers(ctx, log, realTicker, append(a.timers(), formatTimer(a.Records, stop)))
	var working sync.WaitGroup
	working.Go(func() { a.Worker.Run(ctx) })
	socketErr := make(chan error, 1)
	go func() {
		err := a.Socket.Run(ctx)
		if slackapp.IsRefused(err) {
			err = fmt.Errorf("the Slack app-level token was refused, so check %s: %w", config.VarSlackAppToken, err)
		}
		socketErr <- err
		cancel()
	}()
	waitSides := serveSides(ctx, log, cancel, sides)
	err = serve(ctx, log, srv, ln, shutdownWait, func() { log.Info("PullCue is shutting down", "wait", shutdownWait) })
	cancel()
	waitTimers()
	working.Wait()
	err = errors.Join(<-socketErr, waitSides(), err)
	if newer, ok := errors.AsType[*records.NewerError](context.Cause(ctx)); ok {
		err = errors.Join(newer, err)
	}
	return err
}

// runSetup serves the setup page and the paths setup mode answers until
// ctx is done, and the metrics on their port if there is one. It starts no socket, no
// worker and no timer. storeOpen is whether the data store could be opened, which is
// only logged.
func runSetup(ctx context.Context, log *slog.Logger, cfg config.Config, wiz *setup.Wizard, storeOpen bool, metricsHandler http.Handler) error {
	gh, sl := wiz.States()
	storeState := "open"
	if !storeOpen {
		storeState = "not open"
	}
	log.Info("PullCue is in setup mode", "setup_page", cfg.BaseURL+setup.Path, "github", gh.State, "slack", sl.State,
		"reason", config.VarSetupToken+" is set", "store_state", storeState)
	for _, h := range []struct {
		name  string
		state setup.HalfState
	}{{"GitHub", gh}, {"Slack", sl}} {
		for _, r := range h.state.Reasons {
			log.Warn("a half of the setup is wrong", "half", h.name, "reason", r)
		}
	}
	srv, ln, err := openListener(log, cfg, SetupMux(wiz))
	if err != nil {
		return err
	}
	sides, err := openMetricsListener(log, cfg, metricsHandler)
	if err != nil {
		_ = ln.Close()
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	waitSides := serveSides(ctx, log, cancel, sides)
	err = serve(ctx, log, srv, ln, shutdownWait, func() { log.Info("PullCue is shutting down", "wait", shutdownWait) })
	cancel()
	return errors.Join(waitSides(), err)
}

// sidePort is a port served beside the main one.
type sidePort struct {
	// name names the port in the log, and what in an error.
	name, what string
	srv        *http.Server
	ln         net.Listener
}

// serveSides serves each port until ctx is done, and calls cancel when one stops, so
// that one that fails stops everything. wait returns once all have stopped, with
// their errors.
func serveSides(ctx context.Context, log *slog.Logger, cancel func(), ports []sidePort) (wait func() error) {
	errs := make([]error, len(ports))
	var serving sync.WaitGroup
	for i, p := range ports {
		serving.Go(func() {
			defer cancel()
			if err := serve(ctx, log.With("port", p.name), p.srv, p.ln, shutdownWait, func() {}); err != nil {
				errs[i] = fmt.Errorf("%s: %w", p.what, err)
			}
		})
	}
	return func() error {
		serving.Wait()
		return errors.Join(errs...)
	}
}

// openListener opens the listener and returns the server for h.
func openListener(log *slog.Logger, cfg config.Config, h http.Handler) (*http.Server, net.Listener, error) {
	ln, err := net.Listen("tcp", cfg.ListenAddr)
	if err != nil {
		return nil, nil, fmt.Errorf("listening: %w", err)
	}
	srv := newServer(h, cfg.TLS.Reveal(), log)
	log.Info("web server is listening", "addr", ln.Addr().String(), "tls", srv.TLSConfig != nil)
	return srv, ln, nil
}

// openStatusListener opens the local port and returns the server for h, which
// is the status page. It is always plain HTTP. The page has no sign-in, so an
// address that other machines can reach is worth a warning.
func openStatusListener(log *slog.Logger, cfg config.Config, h http.Handler) (*http.Server, net.Listener, error) {
	ln, err := net.Listen("tcp", cfg.StatusListenAddr)
	if err != nil {
		return nil, nil, fmt.Errorf("listening for the status page, so check %s: %w", config.VarStatusListenAddr, err)
	}
	addr := ln.Addr().String()
	mainPort := "not served"
	switch {
	case cfg.StatusBehindProxy:
		mainPort = "behind a proxy"
	case cfg.StatusTeam.IsSet():
		mainPort = "sign in with GitHub"
	}
	log.Info("status page is being served", "addr", addr, "main_port", mainPort)
	if !isLoopback(ln.Addr()) {
		log.Warn("the status page has no sign-in and its address is not loopback, so anyone who can reach that port can read it",
			"addr", addr, "variable", config.VarStatusListenAddr)
	}
	return newServer(h, nil, log), ln, nil
}

// openMetricsListener opens the port that serves h, which is the metrics. It returns
// none if the configuration names no address for it. It is always plain HTTP.
func openMetricsListener(log *slog.Logger, cfg config.Config, h http.Handler) ([]sidePort, error) {
	if cfg.MetricsListenAddr == "" {
		return nil, nil
	}
	ln, err := net.Listen("tcp", cfg.MetricsListenAddr)
	if err != nil {
		return nil, fmt.Errorf("listening for the metrics, so check %s: %w", config.VarMetricsListenAddr, err)
	}
	log.Info("Prometheus metrics are being served", "addr", ln.Addr().String())
	return []sidePort{{"metrics", "the metrics' port", newServer(h, nil, log), ln}}, nil
}

// newServer returns a server for h, with HTTPS if cert is not nil. Its write
// timeout lets a webhook's handler run to its own limit.
func newServer(h http.Handler, cert *tls.Certificate, log *slog.Logger) *http.Server {
	srv := &http.Server{
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       time.Minute,
		WriteTimeout:      githubapp.HandlerTimeout + 30*time.Second,
		IdleTimeout:       2 * time.Minute,
		// A request's headers are held while its body is waited for, and
		// anyone can send them. Go's default is 1 MB.
		MaxHeaderBytes: 64 << 10,
		ErrorLog:       slog.NewLogLogger(log.With("component", "http").Handler(), slog.LevelWarn),
	}
	if cert != nil {
		srv.TLSConfig = &tls.Config{Certificates: []tls.Certificate{*cert}, MinVersion: tls.VersionTLS12}
	}
	return srv
}

// serve runs srv on ln until ctx is done, then stops accepting requests and
// waits up to wait for those in flight. It calls stopping in between.
func serve(ctx context.Context, log *slog.Logger, srv *http.Server, ln net.Listener, wait time.Duration, stopping func()) error {
	errc := make(chan error, 1)
	go func() {
		if srv.TLSConfig != nil {
			errc <- srv.ServeTLS(ln, "", "")
		} else {
			errc <- srv.Serve(ln)
		}
	}()
	select {
	case err := <-errc:
		return fmt.Errorf("serving HTTP: %w", err)
	case <-ctx.Done():
	}

	stopping()
	sctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	if err := srv.Shutdown(sctx); err != nil {
		log.Warn("requests still running at shutdown were cut off", "err", err)
		_ = srv.Close()
	}
	if err := <-errc; !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("serving HTTP: %w", err)
	}
	return nil
}
