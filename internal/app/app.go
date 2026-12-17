// Package app wires PullCue together and runs it.
package app

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/pullcue/pullcue/internal/catchup"
	"github.com/pullcue/pullcue/internal/config"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/linking"
	"github.com/pullcue/pullcue/internal/notify"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/rules"
	"github.com/pullcue/pullcue/internal/slackapp"
	"github.com/pullcue/pullcue/internal/slackui"
	"github.com/pullcue/pullcue/internal/status"
	"github.com/pullcue/pullcue/internal/store"
	"github.com/pullcue/pullcue/internal/subscriptions"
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
	// Linker links GitHub accounts to chat users, and serves the callback.
	Linker *linking.Linker
	// Engine turns GitHub events into notifications.
	Engine *notify.Engine
	// Rules lists, adds, changes and deletes channel rules.
	Rules *rules.Service
	// Subscriptions lists and changes the users' subscriptions.
	Subscriptions *subscriptions.Service
	// UI handles Slack's commands, interactions and events.
	UI *slackui.UI
	// Socket receives Slack's commands, interactions and events.
	Socket *slackapp.Socket
	// CatchUp asks GitHub again for the webhooks PullCue missed.
	CatchUp *catchup.Runner
	// Handler serves every HTTP path.
	Handler http.Handler

	now func() time.Time
	log *slog.Logger
}

// Build constructs every object from the configuration. Close releases what
// it opened.
func Build(cfg config.Config, log *slog.Logger) (*App, error) {
	signer, err := linking.NewSigner(cfg.GitHub.ClientSecret.Reveal())
	if err != nil {
		return nil, fmt.Errorf("the linking signer needs %s: %w", config.VarGitHubClientSecret, err)
	}
	st, err := store.Open(cfg.StoreURL)
	if err != nil {
		return nil, fmt.Errorf("opening the store: %w", err)
	}
	db := records.New(st)
	gh := NewGitHubApp(cfg)
	slack := slackapp.NewClient(cfg.Slack.BotToken.Reveal(), "")
	linker := linking.NewLinker(linking.Deps{
		Records: db,
		OAuth: githubapp.NewOAuth(cfg.GitHub.ClientID, cfg.GitHub.ClientSecret.Reveal(),
			cfg.GitHub.WebURL, cfg.GitHub.APIURL, cfg.CallbackURL()),
		Signer:    signer,
		Sender:    slack,
		Directory: slack,
		GitHub:    installations{gh},
		Now:       time.Now,
		Log:       log,
		Platform:  "Slack",
	})
	engine := notify.NewEngine(notify.Deps{
		Records: db,
		GitHub:  installations{gh},
		Sender:  slack,
		Reactions: notify.Reactions{
			Approved: cfg.Reactions.Approved,
			Merged:   cfg.Reactions.Merged,
			Closed:   cfg.Reactions.Closed,
		},
		GitHubWeb: cfg.GitHub.WebURL,
		Now:       time.Now,
		Log:       log,
	})
	ruleService := rules.NewService(rules.Deps{
		Records:   db,
		GitHub:    installations{gh},
		Directory: slack,
		Now:       time.Now,
		Log:       log,
	})
	subscriptionService := subscriptions.NewService(subscriptions.Deps{
		Records:   db,
		GitHub:    installations{gh},
		Sender:    slack,
		Now:       time.Now,
		Log:       log,
		GitHubWeb: cfg.GitHub.WebURL,
	})
	a := &App{
		Config:        cfg,
		Store:         st,
		Records:       db,
		GitHub:        gh,
		Webhooks:      githubapp.NewWebhooks(cfg.GitHub.WebhookSecret.Reveal(), handleEvent(log, linker, engine), log),
		Slack:         slack,
		Linker:        linker,
		Engine:        engine,
		Rules:         ruleService,
		Subscriptions: subscriptionService,
		CatchUp:       catchup.NewRunner(catchup.Deps{Records: db, GitHub: gh, Now: time.Now, Log: log}),
		now:           time.Now,
		log:           log,
	}
	a.UI = slackui.New(slackui.Deps{Linker: linker, Records: db, Rules: ruleService, Subscriptions: subscriptionService,
		Views: slack, Log: log, GitHubWeb: cfg.GitHub.WebURL})
	a.Socket = slackapp.NewSocket(cfg.Slack.AppToken.Reveal(), "", a.UI, log)
	mux := http.NewServeMux()
	mux.Handle(githubapp.WebhookPath, a.Webhooks)
	mux.HandleFunc("GET "+githubapp.CallbackPath, linker.Callback)
	mux.HandleFunc("POST "+githubapp.CallbackPath, linker.Confirm)
	mux.HandleFunc("GET /healthz", status.Healthz)
	a.Handler = mux
	return a, nil
}

// NewGitHubApp returns the client that calls GitHub as the app. It opens
// nothing, so the development tool can use it beside a running PullCue.
func NewGitHubApp(cfg config.Config) *githubapp.App {
	return githubapp.NewApp(cfg.GitHub.AppID, cfg.GitHub.PrivateKey.Reveal(), cfg.GitHub.APIURL, cfg.GitHub.GraphQLURL, time.Now)
}

// validateTimeout bounds the startup validation.
const validateTimeout = 30 * time.Second

// validateGitHub reads the app's registration and logs each way it differs
// from what this release expects. It fails only if GitHub refuses the app's
// credentials. Any other failure is logged, and PullCue starts anyway.
func validateGitHub(ctx context.Context, log *slog.Logger, gh *githubapp.App) error {
	ctx, cancel := context.WithTimeout(ctx, validateTimeout)
	defer cancel()
	c := gh.Check(ctx, githubapp.CurrentSpec())
	if c.Refused() {
		return fmt.Errorf("GitHub refused the app's credentials, so check %s and %s: %w",
			config.VarGitHubAppID, config.VarGitHubPrivateKey, c.Err)
	}
	if c.Err != nil {
		log.Warn("could not read the GitHub App's registration to check it", "err", c.Err)
		return nil
	}
	reg := c.Registration
	for _, d := range c.Differences {
		log.Warn("the GitHub App's registration differs from what this release needs", "app", reg.Slug, "difference", d)
	}
	if len(c.Differences) == 0 {
		log.Info("GitHub App registration checked", "app", reg.Slug, "owner", reg.Owner.Login)
	}
	return nil
}

// validateSlack checks the two tokens. The bot token's check keeps the
// install model and the app's ID in the client, and both are logged. It
// fails if Slack refuses either token, so that a refused app-level token is
// reported before the socket starts. Any other failure is logged, and
// PullCue starts anyway. Without the app's ID, messages name the App Home
// tab without linking to it.
func validateSlack(ctx context.Context, log *slog.Logger, c *slackapp.Client, appToken string) error {
	ctx, cancel := context.WithTimeout(ctx, validateTimeout)
	defer cancel()
	res := c.Check(ctx, appToken, slackapp.CurrentSpec())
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
		log.Warn("could not read the Slack App's ID, so messages will not link to its Home tab", "err", res.AppIDErr)
	}
	for _, p := range res.Problems() {
		log.Warn("the Slack App's tokens are not as this release needs", "problem", p)
	}
	inst := res.Install
	log.Info("Slack install checked", "model", inst.Model(), "team", inst.TeamID,
		"enterprise", inst.EnterpriseID, "bot_user", inst.BotUserID, "app", res.AppID)
	return nil
}

// Close releases what Build opened.
func (a *App) Close() error { return a.Store.Close() }

// handleEvent receives every verified webhook of an event PullCue uses. It
// notes a ping, passes events about a pull request, finished checks and
// workflow runs, and a removed installation or repository to the engine,
// and a member leaving an organization to the linker. The webhook's
// log line already names the event's fields.
func handleEvent(log *slog.Logger, linker *linking.Linker, engine *notify.Engine) githubapp.HandlerFunc {
	return func(ctx context.Context, d githubapp.Delivery) error {
		switch e := d.Event.(type) {
		case githubapp.PingEvent:
			log.Info("GitHub ping received", "delivery", d.GUID)
		case githubapp.PullRequestEvent:
			var hint notify.Hint
			if e.RequestedTeam != nil {
				hint.RequestedTeam = records.TeamID(e.RequestedTeam.ID)
			}
			return pullRequestChanged(ctx, engine, e.InstallationID, e.Repository, e.Number, hint)
		case githubapp.PullRequestReviewEvent:
			return pullRequestChanged(ctx, engine, e.InstallationID, e.Repository, e.Number, notify.Hint{})
		case githubapp.CheckRunEvent:
			return engine.CheckFinished(ctx, notify.CheckRun(e))
		case githubapp.StatusEvent:
			return engine.CheckFinished(ctx, notify.Status(e))
		case githubapp.WorkflowRunEvent:
			return engine.WorkflowRunFinished(ctx, e)
		case githubapp.InstallationEvent:
			if e.Action == "deleted" {
				return engine.InstallationRemoved(ctx, records.InstallationID(e.InstallationID))
			}
		case githubapp.InstallationRepositoriesEvent:
			if e.Action == "removed" {
				repos := make([]records.RepositoryID, 0, len(e.RemovedRepositoryIDs))
				for _, id := range e.RemovedRepositoryIDs {
					repos = append(repos, records.RepositoryID(id))
				}
				return engine.RepositoryRemoved(ctx, records.InstallationID(e.InstallationID), repos)
			}
		case githubapp.OrganizationEvent:
			if e.Action == "member_removed" && e.Member.ID > 0 {
				return linker.MemberRemoved(ctx, records.GitHubUserID(e.Member.ID), e.Member.Login)
			}
		}
		return nil
	}
}

// pullRequestChanged passes an event about a pull request to the engine. An
// event with no installation or no pull request names nothing to read.
func pullRequestChanged(ctx context.Context, engine *notify.Engine, inst int64, repo githubapp.RepoRef, number int, hint notify.Hint) error {
	if inst <= 0 || repo.ID <= 0 || number <= 0 {
		return nil
	}
	return engine.PullRequestChanged(ctx, notify.PR{
		Ref:   records.PRRef{Installation: records.InstallationID(inst), Repository: records.RepositoryID(repo.ID), Number: number},
		Owner: repo.Owner,
		Name:  repo.Name,
	}, hint)
}

// installations makes the GitHub calls of the linker, the engine and the rule
// service, each as the installation it names, or as the app.
type installations struct{ app *githubapp.App }

func (g installations) PullRequest(ctx context.Context, installation int64, owner, name string, number int, withChecks bool) (githubapp.PullRequest, bool, error) {
	return g.app.Client(installation).PullRequest(ctx, owner, name, number, withChecks)
}

func (g installations) Installations(ctx context.Context) ([]githubapp.Installation, error) {
	return g.app.Installations(ctx)
}

func (g installations) IsMember(ctx context.Context, installation int64, org, login string) (bool, error) {
	return g.app.Client(installation).IsMember(ctx, org, login)
}

func (g installations) Repositories(ctx context.Context, installation int64) ([]githubapp.Repository, error) {
	return g.app.Client(installation).Repositories(ctx)
}

func (g installations) RepositoryInstallation(ctx context.Context, owner, name string) (githubapp.Installation, bool, error) {
	return g.app.RepositoryInstallation(ctx, owner, name)
}

func (g installations) RepositoryInstallationByID(ctx context.Context, id int64) (githubapp.Installation, bool, error) {
	return g.app.RepositoryInstallationByID(ctx, id)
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

func (g installations) Permission(ctx context.Context, installation int64, owner, name, login string) (string, error) {
	return g.app.Client(installation).Permission(ctx, owner, name, login)
}

// Run loads the configuration from configDir and environ and runs PullCue
// until ctx is done or something fails.
func Run(ctx context.Context, log *slog.Logger, configDir string, environ []string) (err error) {
	cfg, warnings, err := config.Load(configDir, environ)
	if err != nil {
		return fmt.Errorf("loading the configuration: %w", err)
	}
	for _, w := range warnings {
		log.Warn(w)
	}
	// The setup wizard is not built, so every credential must be set.
	if missing := cfg.Missing(); len(missing) > 0 {
		return fmt.Errorf("these variables must be set: %s", strings.Join(missing, ", "))
	}
	log.Info("configuration loaded", "base_url", cfg.BaseURL)

	a, err := Build(cfg, log)
	if err != nil {
		return err
	}
	defer func() {
		if cerr := a.Close(); cerr != nil {
			err = errors.Join(err, fmt.Errorf("closing the store: %w", cerr))
		}
	}()
	if err := validateGitHub(ctx, log, a.GitHub); err != nil {
		return err
	}
	if err := validateSlack(ctx, log, a.Slack, cfg.Slack.AppToken.Reveal()); err != nil {
		return err
	}

	ln, err := net.Listen("tcp", cfg.ListenAddr)
	if err != nil {
		return fmt.Errorf("listening: %w", err)
	}
	srv := newServer(a.Handler, cfg.TLS.Reveal(), log)
	log.Info("listening", "addr", ln.Addr().String(), "tls", srv.TLSConfig != nil)

	// The socket and the timers run beside the HTTP server. If Slack refuses
	// the app-level token, everything stops. The first catch-up pass runs now
	// that the listener is open, so the webhooks it asks for can be received.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	waitTimers := startTimers(ctx, log, realTicker, a.timers())
	socketErr := make(chan error, 1)
	go func() {
		err := a.Socket.Run(ctx)
		if slackapp.IsRefused(err) {
			err = fmt.Errorf("the Slack app-level token was refused, so check %s: %w", config.VarSlackAppToken, err)
		}
		socketErr <- err
		cancel()
	}()
	err = serve(ctx, log, srv, ln, shutdownWait)
	cancel()
	waitTimers()
	return errors.Join(<-socketErr, err)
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
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}
	if cert != nil {
		srv.TLSConfig = &tls.Config{Certificates: []tls.Certificate{*cert}, MinVersion: tls.VersionTLS12}
	}
	return srv
}

// serve runs srv on ln until ctx is done, then stops accepting requests and
// waits up to wait for those in flight.
func serve(ctx context.Context, log *slog.Logger, srv *http.Server, ln net.Listener, wait time.Duration) error {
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

	log.Info("shutting down", "wait", wait)
	sctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	if err := srv.Shutdown(sctx); err != nil {
		log.Warn("requests still running at shutdown were cut off", "err", err)
		_ = srv.Close()
	}
	if err := <-errc; !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("serving HTTP: %w", err)
	}
	log.Info("stopped")
	return nil
}
