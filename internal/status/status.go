// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

// Package status serves PullCue's status page and its health check, and
// judges from the same facts what is wrong with the deployment. It uses
// no other PullCue package but legal: app hands it a function that gathers the facts
// each time the page is drawn, and tells it when this copy's socket connects
// and loses its connection.
package status

import (
	"context"
	"embed"
	"html/template"
	"net/http"
	"sync"
	"time"

	"github.com/pullcue/pullcue/internal/legal"
)

// Path is the status page's path.
const Path = "/status"

// Healthz answers the health check with 200 while PullCue is serving.
func Healthz(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte("ok\n"))
}

// Facts is what the status page shows of the whole deployment, read from
// GitHub, Slack and the store when the page is drawn. Each part has an Err,
// set when it could not be read. One part's failure leaves the others
// whole.
type Facts struct {
	App           App
	Installations Installations
	Webhooks      Webhooks
	Slack         Slack
	Queue         Queue
	FirstStart    FirstStart
	Rounds        Rounds
	Alerts        AlertsTo
	Access        Access
}

// App is the GitHub App's registration.
type App struct {
	Err error
	// Refused is whether Err is GitHub refusing the app's credentials, as
	// opposed to not being reached or failing, and NoSuchApp whether it did
	// because it knows no app with the app ID.
	Refused   bool
	NoSuchApp bool

	Name  string
	Slug  string
	Owner string
	// Differences are the ways the registration falls short of what this
	// release needs, as sentences.
	Differences []string
	// Excess is the notice, as sentences, that the app has more permissions
	// than this release needs. It is empty when it has no more.
	Excess []string
	// Public is the notice, as sentences, that anyone can install the app.
	// It is empty when nobody else can. PublicErr is why that could not be
	// found out.
	Public    []string
	PublicErr error
}

// Installations are the GitHub App's installations.
type Installations struct {
	Err error
	// Host is the host of GitHub's web address, such as github.com.
	Host string
	// List are the installations PullCue serves.
	List []Installation
	// Ignored are the other accounts the app is installed on, which do not
	// own it. PullCue uninstalls itself from them.
	Ignored []string
}

// Installation is one installation of the GitHub App.
type Installation struct {
	// Account is the organisation's or user's login.
	Account   string
	Suspended bool
	// Repositories is how many repositories the installation covers.
	// RepositoriesErr is why they could not be counted.
	Repositories    int
	RepositoriesErr error
}

// Webhooks sums up the first page of GitHub's delivery log, its most recent
// webhooks.
type Webhooks struct {
	Err error
	// Sent is how many webhooks the page holds, each counted once however
	// often it was sent, and Accepted how many of them PullCue answered
	// with success at least once.
	Sent     int
	Accepted int
	// Proven is whether one of those accepted is of an event that PullCue
	// handles, so not a ping. Without one, nothing failing may only mean
	// that GitHub no longer lists the failures.
	Proven bool
	// Newest is the most recent attempt. It is the zero value when Sent is
	// zero.
	Newest Delivery
	// Failing is how many webhooks were never accepted, with nothing
	// accepted since they were first sent. It counts only those that sending
	// again could help, so not a ping. FailingSince is the earliest attempt
	// among them, and FailingNewest the most recent. Both are zero when
	// Failing is.
	Failing       int
	FailingSince  time.Time
	FailingNewest Delivery
	// Lasting is whether the failures say that GitHub does not reach PullCue
	// now: one of the failing webhooks was sent again and failed again, or
	// nothing on the page was accepted and the log goes on after it.
	Lasting bool
}

// Delivery is one attempt GitHub made to send a webhook.
type Delivery struct {
	At     time.Time
	Event  string
	Action string
	// Accepted is whether PullCue answered with success. Outcome is GitHub's
	// own summary of the answer, such as "OK" or "Service Unavailable", and
	// Code its HTTP status, zero if there was none.
	Accepted bool
	Outcome  string
	Code     int
	// AskedAfterSetup is whether PullCue asks for a webhook like this one again
	// after its first start, however old it is.
	AskedAfterSetup bool
}

// Slack is what the bot token says about the Slack App's install.
type Slack struct {
	Err error
	// Reason says, when Slack refused the bot token, what is likely wrong.
	Reason string
	// OrgLevel is true for an org-level install, and Grid for an install to
	// one workspace of a Grid organisation.
	OrgLevel  bool
	Grid      bool
	Workspace string
	Bot       string
	// Problems are the ways the install falls short, as sentences.
	Problems []string
	// Workspaces are the workspaces an org-level install has been added
	// to, read only for one. WorkspacesErr is why they could not be read.
	Workspaces    []string
	WorkspacesErr error
}

// Queue is the queue of notifications to tell people, as this copy last read it,
// and how this copy's sends go. It is read from the copy's memory, so nothing
// keeps it from being read.
type Queue struct {
	// ReadAt is when this copy last read the queue, or zero if it has not yet.
	ReadAt time.Time
	// Waiting is how many entries were waiting, for how many Destinations, and
	// Oldest when the one that had waited longest was queued.
	Waiting      int
	Destinations int
	Oldest       time.Time
	// Held is how many late entries were waiting for more to come, until HeldUntil
	// at the latest.
	Held      int
	HeldUntil time.Time
	// Troubles are the services to which this copy's sends fail.
	Troubles []Trouble
	// Refused and Expired count the entries this copy has dropped since it started:
	// those that a service refused, and those that waited too long.
	Refused int
	Expired int
}

// Trouble is a service to which every send has failed for a while.
type Trouble struct {
	// Service is its name, and Since when the first of those sends failed.
	Service string
	Since   time.Time
	// Answer is its last answer, and Diagnosis what was found out about it, which
	// is empty until it is known.
	Answer    string
	Diagnosis string
}

// FirstStart is PullCue's first normal start with its data store.
type FirstStart struct {
	// At is when it was, or zero if that is not known.
	At time.Time
	// SetupPending is whether PullCue has still to ask for the webhooks that setup mode
	// refused before it.
	SetupPending bool
}

// Rounds are how PullCue gets on with asking GitHub, account by account, what changed.
type Rounds struct {
	Err error
	// Listed is whether this copy has learned since it started which accounts there are.
	Listed   bool
	Accounts []Account
	// Told is how many notifications this copy has sent because of what a round found.
	Told int
}

// Account is an account that PullCue serves and asks GitHub about.
type Account struct {
	// Login is the organisation's or user's.
	Login string
	// Suspended is whether the installation there is suspended, so that PullCue cannot
	// ask.
	Suspended bool
	// Resumed is when a suspension of it was over, or zero. PullCue could do nothing there
	// before, so what the account is judged by counts from then at the earliest.
	Resumed time.Time
	// Since is when PullCue last finished asking. If it never has, NotYet is set, and Since
	// is when it began to serve the account.
	Since  time.Time
	NotYet bool
	// HeldUntil is until when PullCue does not ask, because GitHub limits its calls. It is
	// zero if this copy knows of no such wait.
	HeldUntil time.Time
	// Failing is how many pull requests PullCue fails to bring up to date, and
	// FailingSince since when the first of them has failed.
	Failing      int
	FailingSince time.Time
}

// refusedInSetup reports whether setup mode refused the attempt, so that its
// failure says nothing about whether GitHub can reach PullCue. Setup mode
// answers 503 until PullCue's first start. If PullCue has accepted any webhook, it
// was set up before, and only the store is new.
func (w Webhooks) refusedInSetup(d Delivery, first FirstStart) bool {
	return w.Accepted == 0 && d.Code == http.StatusServiceUnavailable && d.At.Before(first.At)
}

// AlertsTo is where alerts go: to a channel or to a user, by ID. With
// neither, alerts are off.
type AlertsTo struct {
	ChannelID string
	UserID    string
	// ChannelName is the channel's name, without its #. It is empty when
	// Slack did not give it.
	ChannelName string
	// InChannel is whether the bot is in the channel.
	InChannel bool
	// UserHandle is the user's name in Slack, such as "@dana", or their ID if
	// they have none. It is empty when Slack did not give it. UserKnown is
	// whether Slack knows the user, and UserDeactivated whether it says that
	// their account has been deactivated.
	UserHandle      string
	UserKnown       bool
	UserDeactivated bool
	// Err is why Slack could not be asked about the channel or the user.
	Err error
}

// Access is who can read the status page, on each of PullCue's two ports.
type Access struct {
	// LocalAddr is the local port's address, as configured, and Loopback
	// whether only the same machine or pod can reach it. The page there has
	// no sign-in.
	LocalAddr string
	Loopback  bool
	// URL is the page's address on the main port, whether or not the page
	// is served there.
	URL string
	// BehindProxy is whether the main port serves the page too, without
	// sign-in, because something in front of PullCue protects it.
	BehindProxy bool
	// SignIn is who can see the page on the main port by signing in with
	// GitHub. It is nil if the main port does not ask for that.
	SignIn *SignIn
}

// SignIn is who can sign in with GitHub to see the status page: the members of
// a team, or everyone in the accounts PullCue serves.
type SignIn struct {
	// Err is why it could not be read.
	Err error
	// Org and Team name the team, and are empty for everyone. Installed is
	// whether PullCue serves an installation on Org, and Found whether it can
	// see the team there.
	Org       string
	Team      string
	Installed bool
	Found     bool
	// Accounts are, for everyone, the accounts of the installations PullCue
	// serves. Personal is whether that is one personal account, whose owner
	// alone can sign in.
	Accounts []string
	Personal bool
}

// Status serves the status page. The facts about the whole deployment are
// gathered each time the page is drawn, with nothing cached. It keeps only
// what belongs to this copy of PullCue: its name, its version, when it
// started, and its socket's state. It is safe for concurrent use.
type Status struct {
	// AlertFailure, if set, returns what kept this copy from posting an
	// alert the last time it tried, and false if nothing did. It is set
	// before the Status is used.
	AlertFailure func() (f AlertFailure, failed bool)

	gather  func(context.Context) Facts
	now     func() time.Time
	version string
	name    string
	started time.Time

	mu sync.Mutex
	// connected is the socket's state, and since when it has been in it.
	// since is zero until the socket first reports.
	connected bool
	since     time.Time
}

// New returns the status page, which calls gather each time it is drawn.
// now is the clock, and the copy's start is taken from it. version is the
// version this copy runs, and name tells this copy from the others.
func New(gather func(context.Context) Facts, now func() time.Time, version, name string) *Status {
	return &Status{gather: gather, now: now, version: version, name: name, started: now()}
}

// SetSocket records whether this copy's socket is connected. A report that
// does not change the state keeps the time it changed.
func (s *Status) SetSocket(connected bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.since.IsZero() || s.connected != connected {
		s.connected, s.since = connected, s.now()
	}
}

// ThisCopy returns what belongs to this copy.
func (s *Status) ThisCopy() Copy {
	s.mu.Lock()
	c := Copy{Name: s.name, Version: s.version, Started: s.started, Connected: s.connected, Since: s.since}
	s.mu.Unlock()
	if s.AlertFailure != nil {
		c.AlertFailure, c.AlertFailed = s.AlertFailure()
	}
	return c
}

// Copy is what belongs to this copy of PullCue.
type Copy struct {
	// Name is the copy's hostname. The page does not show it.
	Name    string
	Version string
	Started time.Time
	// Connected is whether the socket is connected, and Since when it
	// became so, or stopped being so. Since is zero before the socket has
	// reported.
	Connected bool
	Since     time.Time
	// AlertFailed is whether the copy's last attempt to post an alert
	// failed, and AlertFailure when and why.
	AlertFailed  bool
	AlertFailure AlertFailure
}

// AlertFailure is a failure to post an alert, with the reason as it is
// shown.
type AlertFailure struct {
	At     time.Time
	Reason string
}

// Page serves the status page, gathering the facts afresh.
func (s *Status) Page(w http.ResponseWriter, r *http.Request) {
	p := view(s.gather(r.Context()), s.ThisCopy(), s.now())
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'none'; base-uri 'none'; frame-ancestors 'none'")
	w.WriteHeader(http.StatusOK)
	_ = pageTemplate.Execute(w, p)
}

//go:embed page.html
var pageFS embed.FS

var pageTemplate = template.Must(template.New("page.html").Funcs(template.FuncMap{
	"rich":  rich,
	"legal": func() template.HTML { return legal.HTML },
}).ParseFS(pageFS, "page.html"))
