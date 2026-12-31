// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

// Package config loads PullCue's configuration from the process environment
// and from settings.env and secrets.env in the config directory.
package config

import (
	"crypto/rsa"
	"crypto/tls"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The variables PullCue reads.
const (
	VarBaseURL            = "PULLCUE_BASE_URL"
	VarGitHubHost         = "PULLCUE_GITHUB_HOST"
	VarGitHubOwner        = "PULLCUE_GITHUB_OWNER"
	VarStoreURL           = "PULLCUE_STORE_URL"
	VarFirestoreCredFile  = "PULLCUE_FIRESTORE_CREDENTIALS_FILE"
	VarPostgresPassword   = "PULLCUE_POSTGRES_PASSWORD"
	VarPostgresAuth       = "PULLCUE_POSTGRES_AUTH"
	VarPostgresCredFile   = "PULLCUE_POSTGRES_GOOGLE_CREDENTIALS_FILE"
	VarListenAddr         = "PULLCUE_LISTEN_ADDR"
	VarStatusListenAddr   = "PULLCUE_STATUS_LISTEN_ADDR"
	VarMetricsListenAddr  = "PULLCUE_METRICS_LISTEN_ADDR"
	VarStatusBehindProxy  = "PULLCUE_STATUS_BEHIND_PROXY"
	VarStatusGitHubTeam   = "PULLCUE_STATUS_GITHUB_TEAM"
	VarTLSCertFile        = "PULLCUE_TLS_CERT_FILE"
	VarTLSKeyFile         = "PULLCUE_TLS_KEY_FILE"
	VarSetupToken         = "PULLCUE_SETUP_TOKEN"
	VarGitHubAppID        = "PULLCUE_GITHUB_APP_ID"
	VarGitHubClientID     = "PULLCUE_GITHUB_CLIENT_ID"
	VarGitHubClientSecret = "PULLCUE_GITHUB_CLIENT_SECRET"
	VarGitHubPrivateKey   = "PULLCUE_GITHUB_PRIVATE_KEY"
	VarGitHubWebhookSec   = "PULLCUE_GITHUB_WEBHOOK_SECRET"
	VarSlackBotToken      = "PULLCUE_SLACK_BOT_TOKEN"
	VarSlackAppToken      = "PULLCUE_SLACK_APP_TOKEN"
	VarReactionsApproved  = "PULLCUE_REACTIONS_APPROVED"
	VarReactionsReReview  = "PULLCUE_REACTIONS_RE_REVIEW"
	VarReactionsMerged    = "PULLCUE_REACTIONS_MERGED"
	VarReactionsClosed    = "PULLCUE_REACTIONS_CLOSED"
	VarAlertsTo           = "PULLCUE_ALERTS_TO"
	VarLogFormat          = "PULLCUE_LOG_FORMAT"
	VarLogLevel           = "PULLCUE_LOG_LEVEL"
)

// The two files read from the config directory.
const (
	SettingsFile = "settings.env"
	SecretsFile  = "secrets.env"
)

// fileSuffix names the variant of a secret variable that holds a path to a
// file containing the value.
const fileSuffix = "_FILE"

const (
	defaultListenAddr       = ":8080"
	defaultStatusListenAddr = "127.0.0.1:8081"
	defaultGitHubAPI        = "https://api.github.com"
	defaultGitHubGQL        = "https://api.github.com/graphql"
	defaultGitHubWeb        = "https://github.com"
)

// MinSetupToken is the fewest characters a setup token may have.
const MinSetupToken = 20

// credentialVars are the variables that the setup wizard produces. Without
// all of them PullCue cannot run normally.
var credentialVars = []string{
	VarGitHubAppID,
	VarGitHubClientID,
	VarGitHubClientSecret,
	VarGitHubPrivateKey,
	VarGitHubWebhookSec,
	VarSlackBotToken,
	VarSlackAppToken,
}

// LogFormat is how PullCue writes its log.
type LogFormat string

const (
	// LogText is lines of text on stderr, and the default.
	LogText LogFormat = "text"
	// LogJSON is one JSON object per line on stdout.
	LogJSON LogFormat = "json"
)

// Config is every resolved setting.
type Config struct {
	// BaseURL is the address PullCue is served at, with no trailing slash.
	BaseURL string
	// ListenAddr is the address and port to listen on.
	ListenAddr string
	// StatusListenAddr is the address and port of the local port, which
	// serves the status page and nothing else.
	StatusListenAddr string
	// MetricsListenAddr is the address and port that serves the metrics for
	// Prometheus and nothing else. Empty means that they are not served.
	MetricsListenAddr string
	// StatusBehindProxy says that something in front of PullCue protects the
	// status page, so the main port serves it too, without sign-in.
	StatusBehindProxy bool
	// StatusTeam says who can sign in with GitHub to see the status page on
	// the main port. Unset, nobody can. It is never set together with
	// StatusBehindProxy.
	StatusTeam StatusTeam
	// TLS is the certificate and key to serve HTTPS with. Unset means plain
	// HTTP.
	TLS Secret[*tls.Certificate]
	// StoreURL names the storage backend. Empty means the default file.
	StoreURL string
	// Firestore holds the settings of the Firestore store.
	Firestore Firestore
	// Postgres holds the settings of the Postgres store.
	Postgres Postgres
	// SetupToken puts PullCue in setup mode while it is set, and is what
	// signing in to the setup page asks for.
	SetupToken Secret[string]
	GitHub     GitHub
	Slack      Slack
	Reactions  Reactions
	AlertsTo   AlertsTo
	// LogFormat is LogText unless the configuration asks for JSON.
	LogFormat LogFormat
	// LogLevel is the least severe level that is logged, slog.LevelInfo
	// unless the configuration names another.
	LogLevel slog.Level
	// Invalid maps each credential variable that is set but cannot be used,
	// such as a private key that does not parse, to the reason, which names
	// the variable. The variable is left unset in the configuration. Only LoadWith with
	// KeepInvalidCredentials fills it: Load fails instead. No reason holds
	// any part of the value.
	Invalid map[string]error
}

// StatusTeam is who can sign in with GitHub to see the status page: the
// members of one team, or everyone in the organisations PullCue serves.
type StatusTeam struct {
	// Org and Slug name the team. Both are empty with Everyone.
	Org      string
	Slug     string
	Everyone bool
}

// IsSet reports whether anyone can sign in.
func (t StatusTeam) IsSet() bool { return t != StatusTeam{} }

// GitHub holds the GitHub host's URLs and the GitHub App's credentials.
type GitHub struct {
	// Owner is the organisation or personal account that owns the app.
	Owner string
	// APIURL is the REST API's root, GraphQLURL the GraphQL endpoint, and
	// WebURL the site users visit. None has a trailing slash.
	APIURL     string
	GraphQLURL string
	WebURL     string

	AppID         int64
	ClientID      string
	ClientSecret  Secret[string]
	PrivateKey    Secret[*rsa.PrivateKey]
	WebhookSecret Secret[string]
}

// Firestore holds the settings of the Firestore store.
type Firestore struct {
	// CredentialsFile is the path of a Google credentials file, relative
	// to the config directory unless it is absolute. Empty means Google's
	// standard discovery.
	CredentialsFile string
}

// Postgres holds the settings of the Postgres store.
type Postgres struct {
	// Password is the database user's password. It is never set together with
	// GoogleIAM.
	Password Secret[string]
	// GoogleIAM signs in with a Google access token in place of a password.
	GoogleIAM bool
	// GoogleCredentialsFile is the path of a Google credentials file for that
	// token, relative to the config directory unless it is absolute. Empty means
	// Google's standard discovery.
	GoogleCredentialsFile string
}

// Slack holds the Slack App's tokens.
type Slack struct {
	BotToken Secret[string]
	AppToken Secret[string]
}

// Reactions are the emoji names, without colons, added to a channel post for
// each follow-up in the reaction mode.
type Reactions struct {
	Approved []string
	ReReview []string
	Merged   []string
	Closed   []string
}

// AlertsTo is where PullCue posts what is wrong with the deployment: a Slack
// channel or a Slack user, by ID. At most one is set. With neither, alerts
// are off.
type AlertsTo struct {
	ChannelID string
	UserID    string
}

// WebhookURL is where GitHub sends webhooks.
func (c Config) WebhookURL() string { return c.BaseURL + "/github/webhook" }

// ConnectURL is where a user starts linking an account, and where GitHub sends
// them back after authorising.
func (c Config) ConnectURL() string { return c.BaseURL + "/github/connect" }

// MissingCredentials returns the names of the credential variables that are
// not set. A variable in Invalid is set, so it is not among them.
func (c Config) MissingCredentials() []string {
	set := map[string]bool{
		VarGitHubAppID:        c.GitHub.AppID != 0,
		VarGitHubClientID:     c.GitHub.ClientID != "",
		VarGitHubClientSecret: c.GitHub.ClientSecret.IsSet(),
		VarGitHubPrivateKey:   c.GitHub.PrivateKey.IsSet(),
		VarGitHubWebhookSec:   c.GitHub.WebhookSecret.IsSet(),
		VarSlackBotToken:      c.Slack.BotToken.IsSet(),
		VarSlackAppToken:      c.Slack.AppToken.IsSet(),
	}
	var missing []string
	for _, name := range credentialVars {
		if _, invalid := c.Invalid[name]; !set[name] && !invalid {
			missing = append(missing, name)
		}
	}
	return missing
}

// IsCredential reports whether name is one of the credential variables: the
// GitHub App's and the Slack App's.
func IsCredential(name string) bool { return slices.Contains(credentialVars, name) }

// Missing returns the names of every variable PullCue needs to run normally
// that is not set: the base URL and the credentials.
func (c Config) Missing() []string {
	var missing []string
	if c.BaseURL == "" {
		missing = append(missing, VarBaseURL)
	}
	return append(missing, c.MissingCredentials()...)
}

// Options change how LoadWith treats what it reads.
type Options struct {
	// KeepInvalidCredentials makes a credential variable that is set but
	// cannot be used a reason in Config.Invalid, not a failure. Any other
	// invalid value still fails.
	KeepInvalidCredentials bool
	// StoreURLsElsewhere is for a command that is given its store URLs as
	// arguments, as copy-store is. A Firestore credentials file and
	// Postgres's variables are then accepted whatever PULLCUE_STORE_URL names.
	StoreURLsElsewhere bool
}

// Load reads the configuration, as LoadWith does with no options.
func Load(dir string, environ []string) (Config, []string, error) {
	return LoadWith(dir, environ, Options{})
}

// LoadWith reads the configuration. Each variable is taken from the process
// environment (given as environ, in os.Environ's form), then secrets.env,
// then settings.env, both in dir. A variable with an empty value counts as
// unset, and variables PullCue does not know are ignored. A secret's _FILE
// variant, and the TLS files, are paths relative to dir.
//
// Load checks every value that is set. It does not require any: use Missing
// for that. The warnings are for the operator to read.
func LoadWith(dir string, environ []string, opts Options) (Config, []string, error) {
	var warnings []string

	settings, err := ReadEnvFile(dir, SettingsFile)
	if err != nil {
		return Config{}, nil, err
	}
	secrets, err := ReadEnvFile(dir, SecretsFile)
	if err != nil {
		return Config{}, nil, err
	}
	if w, err := checkSecretsMode(dir); err != nil {
		return Config{}, nil, err
	} else if w != "" {
		warnings = append(warnings, w)
	}

	l := loader{dir: dir, sources: []map[string]string{envMap(environ), secrets, settings}, keepInvalid: opts.KeepInvalidCredentials, anyStoreURL: opts.StoreURLsElsewhere}
	cfg := l.load()
	if len(l.errs) > 0 {
		return Config{}, nil, errors.Join(l.errs...)
	}
	cfg.Invalid = l.invalid
	return cfg, warnings, nil
}

// envMap is the process environment as a map.
func envMap(environ []string) map[string]string {
	env := make(map[string]string)
	for _, kv := range environ {
		if k, v, ok := strings.Cut(kv, "="); ok {
			env[k] = v
		}
	}
	return env
}

// ReadLog returns the log's format and level alone, for the logger that
// reports what is wrong with the rest of the configuration. It looks where
// LoadWith does. It never fails: a file that cannot be read or parsed is passed
// over, and a value that is not a format or a level gives the default. LoadWith
// then reports both.
func ReadLog(dir string, environ []string) (LogFormat, slog.Level) {
	secrets, _ := ReadEnvFile(dir, SecretsFile)
	settings, _ := ReadEnvFile(dir, SettingsFile)
	l := loader{dir: dir, sources: []map[string]string{envMap(environ), secrets, settings}}
	return l.logFormat(), l.logLevel()
}

// loader resolves variables from its sources in order and collects every
// problem it finds, so that one run reports them all.
type loader struct {
	dir     string
	sources []map[string]string
	errs    []error
	// keepInvalid puts a credential's problem in invalid, not in errs.
	keepInvalid bool
	invalid     map[string]error
	// anyStoreURL accepts a Firestore credentials file and Postgres's variables
	// with any store URL.
	anyStoreURL bool
}

func (l *loader) fail(format string, args ...any) {
	l.errs = append(l.errs, fmt.Errorf(format, args...))
}

// failVar records err, a problem with the variable name that names it. With
// keepInvalid, a credential's problem is kept beside the configuration
// instead.
func (l *loader) failVar(name string, err error) {
	if l.keepInvalid && IsCredential(name) {
		if l.invalid == nil {
			l.invalid = make(map[string]error)
		}
		l.invalid[name] = err
		return
	}
	l.errs = append(l.errs, err)
}

// get returns the value of name from the first source that sets it to
// something other than the empty string.
func (l *loader) get(name string) string {
	for _, src := range l.sources {
		if v := src[name]; v != "" {
			return v
		}
	}
	return ""
}

// secret returns a secret's value from the variable itself or from the file
// its _FILE variant names. Setting both is an error.
func (l *loader) secret(name string) (string, bool) {
	value := l.get(name)
	path := l.get(name + fileSuffix)
	switch {
	case value != "" && path != "":
		l.failVar(name, fmt.Errorf("%s and %s%s are both set: set one of them", name, name, fileSuffix))
		return "", false
	case path != "":
		data, err := os.ReadFile(l.path(path))
		if err != nil {
			l.failVar(name, fmt.Errorf("%s%s: %w", name, fileSuffix, err))
			return "", false
		}
		s := string(data)
		if t, ok := strings.CutSuffix(s, "\n"); ok {
			s = strings.TrimSuffix(t, "\r")
		}
		if s == "" {
			return "", false
		}
		return s, true
	default:
		return value, value != ""
	}
}

func (l *loader) secretString(name string) Secret[string] {
	if v, ok := l.secret(name); ok {
		return NewSecret(v)
	}
	return Secret[string]{}
}

// path makes p relative to the config directory unless it is absolute.
func (l *loader) path(p string) string {
	if filepath.IsAbs(p) {
		return p
	}
	return filepath.Join(l.dir, p)
}

func (l *loader) load() Config {
	cfg := Config{
		BaseURL:    l.baseURL(),
		ListenAddr: l.get(VarListenAddr),
		TLS:        l.tls(),
		StoreURL:   l.get(VarStoreURL),
		Firestore:  l.firestore(),
		Postgres:   l.postgres(),
		SetupToken: l.setupToken(),
		Slack: Slack{
			BotToken: l.secretString(VarSlackBotToken),
			AppToken: l.secretString(VarSlackAppToken),
		},
		Reactions: Reactions{
			Approved: l.reactions(VarReactionsApproved, "white_check_mark"),
			ReReview: l.reactions(VarReactionsReReview, "arrows_counterclockwise"),
			Merged:   l.reactions(VarReactionsMerged, "tada"),
			Closed:   l.reactions(VarReactionsClosed, "x"),
		},
		AlertsTo:  l.alertsTo(),
		LogFormat: l.logFormat(),
		LogLevel:  l.logLevel(),
	}
	if cfg.ListenAddr == "" {
		cfg.ListenAddr = defaultListenAddr
	}
	cfg.StatusListenAddr = l.statusListenAddr()
	cfg.MetricsListenAddr = l.metricsListenAddr()
	cfg.StatusBehindProxy = l.statusBehindProxy()
	cfg.StatusTeam = l.statusTeam(cfg.StatusBehindProxy)

	gh := GitHub{
		Owner:         l.get(VarGitHubOwner),
		ClientID:      l.get(VarGitHubClientID),
		ClientSecret:  l.secretString(VarGitHubClientSecret),
		WebhookSecret: l.secretString(VarGitHubWebhookSec),
	}
	gh.APIURL, gh.GraphQLURL, gh.WebURL = l.githubURLs()
	if v := l.get(VarGitHubAppID); v != "" {
		id, err := strconv.ParseInt(v, 10, 64)
		if err != nil || id <= 0 {
			l.failVar(VarGitHubAppID, fmt.Errorf("%s must be a positive whole number", VarGitHubAppID))
		} else {
			gh.AppID = id
		}
	}
	if v, ok := l.secret(VarGitHubPrivateKey); ok {
		key, err := ParsePrivateKey(v)
		if err != nil {
			l.failVar(VarGitHubPrivateKey, fmt.Errorf("%s: %w", VarGitHubPrivateKey, err))
		} else {
			gh.PrivateKey = NewSecret(key)
		}
	}
	cfg.GitHub = gh
	return cfg
}

// firestore reads the Firestore store's settings. A credentials file with a
// store URL that is not Firestore's means the URL was forgotten, unless the
// command names its stores itself.
func (l *loader) firestore() Firestore {
	file := l.get(VarFirestoreCredFile)
	if file == "" {
		return Firestore{}
	}
	if !l.anyStoreURL && !strings.HasPrefix(l.get(VarStoreURL), "firestore://") {
		l.fail("%s is set, but %s does not name a Firestore database: set %s to firestore://<project>, or unset %s",
			VarFirestoreCredFile, VarStoreURL, VarStoreURL, VarFirestoreCredFile)
		return Firestore{}
	}
	return Firestore{CredentialsFile: l.path(file)}
}

// The names that PULLCUE_POSTGRES_AUTH takes.
const (
	postgresAuthPassword  = "password"
	postgresAuthGoogleIAM = "google-iam"
)

// postgres reads the Postgres store's settings. One of them with a store URL
// that is not Postgres's means the URL was forgotten, unless the command names
// its stores itself.
func (l *loader) postgres() Postgres {
	password, auth, file := l.secretString(VarPostgresPassword), l.get(VarPostgresAuth), l.get(VarPostgresCredFile)
	url := l.get(VarStoreURL)
	if !l.anyStoreURL && !strings.HasPrefix(url, "postgres://") && !strings.HasPrefix(url, "postgresql://") {
		for _, v := range []struct {
			name string
			set  bool
		}{{VarPostgresPassword, password.IsSet()}, {VarPostgresAuth, auth != ""}, {VarPostgresCredFile, file != ""}} {
			if v.set {
				l.fail("%s is set, but %s does not name a Postgres database: set %s to postgres://<user>@<host>:<port>/<database>, or unset %s",
					v.name, VarStoreURL, VarStoreURL, v.name)
			}
		}
	}
	p := Postgres{Password: password, GoogleIAM: auth == postgresAuthGoogleIAM}
	switch auth {
	case "", postgresAuthPassword:
		if file != "" {
			l.fail("%s is set, but PullCue does not sign in to Postgres with a Google token: set %s to %s, or unset %s",
				VarPostgresCredFile, VarPostgresAuth, postgresAuthGoogleIAM, VarPostgresCredFile)
		}
	case postgresAuthGoogleIAM:
		if password.IsSet() {
			l.fail("%s is set, but with %s=%s PullCue signs in to Postgres with a Google token: unset one of the two",
				VarPostgresPassword, VarPostgresAuth, postgresAuthGoogleIAM)
		}
		if file != "" {
			p.GoogleCredentialsFile = l.path(file)
		}
	default:
		l.fail("%s must be %s or %s", VarPostgresAuth, postgresAuthPassword, postgresAuthGoogleIAM)
	}
	return p
}

// setupToken reads the setup token, which must be long enough not to be
// guessed.
func (l *loader) setupToken() Secret[string] {
	token := l.secretString(VarSetupToken)
	if token.IsSet() && utf8.RuneCountInString(token.Reveal()) < MinSetupToken {
		l.fail("%s must be at least %d characters long", VarSetupToken, MinSetupToken)
		return Secret[string]{}
	}
	return token
}

// statusListenAddr reads the local port's address, which must name a port.
func (l *loader) statusListenAddr() string {
	v := l.get(VarStatusListenAddr)
	if v == "" {
		return defaultStatusListenAddr
	}
	if _, port, err := net.SplitHostPort(v); err != nil || port == "" {
		l.fail("%s must be an address and port, such as 127.0.0.1:8081, or a port alone, such as :8081", VarStatusListenAddr)
		return ""
	}
	return v
}

// metricsListenAddr reads the address of the metrics' port, if there is to be
// one.
func (l *loader) metricsListenAddr() string {
	v := l.get(VarMetricsListenAddr)
	if v == "" {
		return ""
	}
	if _, port, err := net.SplitHostPort(v); err != nil || port == "" {
		l.fail("%s must be a port, such as :9090, or an address and port, such as 127.0.0.1:9090", VarMetricsListenAddr)
		return ""
	}
	return v
}

// statusBehindProxy reads whether something in front of PullCue protects the
// status page. Only the two words are taken, so that a slip does not decide
// who can read the page.
func (l *loader) statusBehindProxy() bool {
	switch l.get(VarStatusBehindProxy) {
	case "true":
		return true
	case "", "false":
		return false
	}
	l.fail("%s must be true or false", VarStatusBehindProxy)
	return false
}

// statusTeam reads who can sign in with GitHub to see the status page.
// behindProxy is whether something in front of PullCue protects the page
// instead: the main port serves it in one way only.
func (l *loader) statusTeam(behindProxy bool) StatusTeam {
	v := l.get(VarStatusGitHubTeam)
	if v == "" {
		return StatusTeam{}
	}
	if behindProxy {
		l.fail("%s and %s are both set: set one of them", VarStatusBehindProxy, VarStatusGitHubTeam)
		return StatusTeam{}
	}
	if v == "*" {
		return StatusTeam{Everyone: true}
	}
	org, slug, _ := strings.Cut(v, "/")
	if org == "" || slug == "" || strings.Contains(slug, "/") || strings.ContainsFunc(v, unicode.IsSpace) {
		l.fail("%s must be a team, such as acme/platform, or * for everyone in the organisation", VarStatusGitHubTeam)
		return StatusTeam{}
	}
	return StatusTeam{Org: org, Slug: slug}
}

func (l *loader) baseURL() string {
	v := l.get(VarBaseURL)
	if v == "" {
		return ""
	}
	u, err := url.Parse(v)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" ||
		u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		l.fail("%s must be an http or https URL with a host and no query", VarBaseURL)
		return ""
	}
	return strings.TrimRight(v, "/")
}

func (l *loader) githubURLs() (api, graphql, web string) {
	host := l.get(VarGitHubHost)
	if host == "" {
		return defaultGitHubAPI, defaultGitHubGQL, defaultGitHubWeb
	}
	if strings.ContainsAny(host, "/ ") {
		l.fail("%s must be a host name, such as github.example.com, with no scheme or path", VarGitHubHost)
		return "", "", ""
	}
	web = "https://" + host
	return web + "/api/v3", web + "/api/graphql", web
}

func (l *loader) tls() Secret[*tls.Certificate] {
	certFile := l.get(VarTLSCertFile)
	keyFile := l.get(VarTLSKeyFile)
	switch {
	case certFile == "" && keyFile == "":
		return Secret[*tls.Certificate]{}
	case certFile == "" || keyFile == "":
		l.fail("%s and %s must be set together", VarTLSCertFile, VarTLSKeyFile)
		return Secret[*tls.Certificate]{}
	}
	cert, err := tls.LoadX509KeyPair(l.path(certFile), l.path(keyFile))
	if err != nil {
		l.fail("%s and %s: %w", VarTLSCertFile, VarTLSKeyFile, err)
		return Secret[*tls.Certificate]{}
	}
	return NewSecret(&cert)
}

// reactions reads a comma-separated list of emoji names.
func (l *loader) reactions(name, def string) []string {
	v := l.get(name)
	if v == "" {
		return []string{def}
	}
	var names []string
	for part := range strings.SplitSeq(v, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if strings.ContainsAny(part, ": \t") {
			l.fail("%s must be emoji names separated by commas, without colons", name)
			return nil
		}
		names = append(names, part)
	}
	if len(names) == 0 {
		return []string{def}
	}
	return names
}

// alertsTo reads the Slack ID that alerts go to. Its first letter tells a
// channel, C or G, from a user, U or W. Any other kind of ID, and a name, is
// refused.
func (l *loader) alertsTo() AlertsTo {
	v := l.get(VarAlertsTo)
	if v == "" {
		return AlertsTo{}
	}
	if len(v) > 1 && strings.Trim(v, "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789") == "" {
		switch v[0] {
		case 'C', 'G':
			return AlertsTo{ChannelID: v}
		case 'U', 'W':
			return AlertsTo{UserID: v}
		}
	}
	l.fail("%s must be a Slack channel ID, such as C0123456789, or a user ID, such as U0123456789", VarAlertsTo)
	return AlertsTo{}
}

// logFormat reads how the log is written.
func (l *loader) logFormat() LogFormat {
	switch f := LogFormat(l.get(VarLogFormat)); f {
	case LogText, LogJSON:
		return f
	case "":
		return LogText
	}
	l.fail("%s must be text or json", VarLogFormat)
	return LogText
}

// logLevel reads the least severe level that is logged.
func (l *loader) logLevel() slog.Level {
	switch l.get(VarLogLevel) {
	case "debug":
		return slog.LevelDebug
	case "", "info":
		return slog.LevelInfo
	case "warn":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	}
	l.fail("%s must be debug, info, warn or error", VarLogLevel)
	return slog.LevelInfo
}

// ReadEnvFile reads and parses the file name in dir, in the format of
// settings.env and secrets.env. A file that does not exist gives no
// variables.
func ReadEnvFile(dir, name string) (map[string]string, error) {
	path := filepath.Join(dir, name)
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return parseEnvFile(path, data)
}

// checkSecretsMode returns a warning if secrets.env can be read by anyone but
// its owner.
func checkSecretsMode(dir string) (string, error) {
	path := filepath.Join(dir, SecretsFile)
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if info.Mode().Perm()&0o044 != 0 {
		return fmt.Sprintf("%s can be read by users other than its owner: run chmod 600 %s", path, path), nil
	}
	return "", nil
}
