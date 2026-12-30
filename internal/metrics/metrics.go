// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

// Package metrics keeps the numbers that PullCue gives to Prometheus, and serves
// them. The rest of PullCue reports what happens to its methods, and nothing is
// asked of GitHub, Slack or the data store when the numbers are read.
//
// No label holds the name of a repository, a person, a channel or a pull request.
// docs/installation/metrics.md lists every metric and label, and a test compares
// the list with this package.
package metrics

import (
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// Path is where the metrics are served.
const Path = "/metrics"

// otherEvent stands for every webhook that does not say, with a right signature,
// that it is of an event PullCue uses.
const otherEvent = "other"

// The upper bounds of the histograms' buckets, in seconds: a webhook's handling
// may take 2 minutes, a call 30 seconds, and the data file answers within a
// millisecond.
var (
	webhookBuckets = []float64{.05, .1, .25, .5, 1, 2.5, 5, 10, 30, 60, 120}
	callBuckets    = []float64{.025, .05, .1, .25, .5, 1, 2.5, 5, 10, 30}
	storeBuckets   = []float64{.0005, .001, .0025, .005, .01, .025, .05, .1, .25, .5, 1, 5, 10}
)

// Metrics is this copy's numbers. Its methods can be called at any time, from any
// goroutine. After StartCounts the counts are served from 0. Any other metric about
// something that has not happened is not served.
type Metrics struct {
	registry *prometheus.Registry

	webhooks              *prometheus.CounterVec
	webhookDuration       *prometheus.HistogramVec
	notifications         *prometheus.CounterVec
	github                calls
	limits                *limits
	slack                 calls
	socket                *prometheus.GaugeVec
	store                 calls
	caughtUp              *prometheus.GaugeVec
	caughtUpNotifications *prometheus.CounterVec
}

// New returns the metrics of a copy of the version. Until StartCounts is called or
// something is reported, they are the version and those of Go and the process.
func New(version string) *Metrics {
	m := &Metrics{
		registry: prometheus.NewRegistry(),
		webhooks: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "pullcue_webhooks_total",
			Help: "Requests to the webhook address, by GitHub event and by what came of them.",
		}, []string{"event", "outcome"}),
		webhookDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "pullcue_webhook_duration_seconds",
			Help:    "How long the handling of a webhook took.",
			Buckets: webhookBuckets,
		}, []string{"event"}),
		notifications: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "pullcue_notifications_total",
			Help: "Notifications that left the queue, by what came of them.",
		}, []string{"kind", "delivery", "outcome"}),
		github: newCalls("pullcue_github_request", "calls to GitHub's API", "operation", callBuckets),
		limits: &limits{now: time.Now, last: map[limitOf]limit{}},
		slack:  newCalls("pullcue_slack_request", "calls to Slack's Web API", "method", callBuckets),
		socket: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "pullcue_slack_socket_connected",
			Help: "Whether this copy's connection to Slack is open: 1 or 0.",
		}, nil),
		store: newCalls("pullcue_store_operation", "operations on the data store", "operation", storeBuckets),
		caughtUp: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "pullcue_catchup_last_success_timestamp_seconds",
			Help: "When PullCue last finished asking GitHub what changed, in seconds since 1970.",
		}, nil),
		caughtUpNotifications: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "pullcue_catchup_notifications_total",
			Help: "Notifications that were sent because PullCue asked GitHub what changed, and not because of a webhook.",
		}, nil),
	}
	build := prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "pullcue_build_info",
		Help: "Always 1. The label is PullCue's version.",
	}, []string{"version"})
	build.WithLabelValues(version).Set(1)
	m.registry.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
		build, m.webhooks, m.webhookDuration, m.notifications, m.limits, m.socket, m.caughtUp, m.caughtUpNotifications,
		m.github.total, m.github.duration, m.slack.total, m.slack.duration, m.store.total, m.store.duration,
	)
	return m
}

// Handler serves the metrics at Path, and nothing else.
func (m *Metrics) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET "+Path, promhttp.HandlerFor(m.registry, promhttp.HandlerOpts{}))
	return mux
}

// Webhook counts a request that the webhook address answered. An empty event is
// one that is not named. took is 0 if the webhook was not handled.
func (m *Metrics) Webhook(event, outcome string, took time.Duration) {
	if event == "" {
		event = otherEvent
	}
	m.webhooks.WithLabelValues(event, outcome).Inc()
	if took > 0 {
		m.webhookDuration.WithLabelValues(event).Observe(took.Seconds())
	}
}

// Notification counts a notification that has left the queue.
func (m *Metrics) Notification(kind, delivery, outcome string) {
	m.notifications.WithLabelValues(kind, delivery, outcome).Inc()
}

// GitHubCall counts a call to GitHub's API.
func (m *Metrics) GitHubCall(operation, outcome string, took time.Duration) {
	m.github.observe(operation, outcome, took)
}

// GitHubLimit notes how many calls GitHub says an installation has left of a
// resource, until reset.
func (m *Metrics) GitHubLimit(installation int64, resource string, remaining int, reset time.Time) {
	m.limits.set(limitOf{installation, resource}, limit{remaining, reset})
}

// SlackCall counts a call to Slack's Web API.
func (m *Metrics) SlackCall(method, outcome string, took time.Duration) {
	m.slack.observe(method, outcome, took)
}

// SlackSocket notes whether the connection to Slack is open.
func (m *Metrics) SlackSocket(connected bool) {
	v := 0.0
	if connected {
		v = 1
	}
	m.socket.WithLabelValues().Set(v)
}

// StoreOperation counts an operation on the data store.
func (m *Metrics) StoreOperation(operation, outcome string, took time.Duration) {
	m.store.observe(operation, outcome, took)
}

// CaughtUp notes when PullCue last finished asking GitHub what changed, in every account.
func (m *Metrics) CaughtUp(at time.Time) {
	m.caughtUp.WithLabelValues().Set(float64(at.Unix()))
}

// CaughtUpNotification counts a notification that was sent because PullCue asked GitHub what
// changed.
func (m *Metrics) CaughtUpNotification() { m.caughtUpNotifications.WithLabelValues().Inc() }

// calls counts calls of one sort and how long they take.
type calls struct {
	total    *prometheus.CounterVec
	duration *prometheus.HistogramVec
}

func newCalls(name, what, label string, buckets []float64) calls {
	labels := []string{label, "outcome"}
	return calls{
		total: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: name + "s_total",
			Help: "How many " + what + " were made, by what came of them.",
		}, labels),
		duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    name + "_duration_seconds",
			Help:    "How long " + what + " took.",
			Buckets: buckets,
		}, labels),
	}
}

func (c calls) observe(name, outcome string, took time.Duration) {
	c.total.WithLabelValues(name, outcome).Inc()
	c.duration.WithLabelValues(name, outcome).Observe(took.Seconds())
}

// limits are GitHub's last answers to how many calls each installation has left.
// An answer is served until the time it gives for the count to start again. After
// that it says nothing, and an installation that has gone leaves no number behind.
type limits struct {
	now  func() time.Time
	mu   sync.Mutex
	last map[limitOf]limit
}

type limitOf struct {
	installation int64
	resource     string
}

type limit struct {
	remaining int
	reset     time.Time
}

var limitDesc = prometheus.NewDesc("pullcue_github_rate_limit_remaining",
	"Calls that GitHub last said an installation has left, until its count starts again.",
	[]string{"installation", "resource"}, nil)

func (l *limits) set(of limitOf, v limit) {
	l.mu.Lock()
	defer l.mu.Unlock()
	// Answers can arrive out of order. Within one count the lowest is the last.
	if old, ok := l.last[of]; ok && (v.reset.Before(old.reset) || v.reset.Equal(old.reset) && v.remaining > old.remaining) {
		return
	}
	l.last[of] = v
}

// Describe implements prometheus.Collector.
func (l *limits) Describe(ch chan<- *prometheus.Desc) { ch <- limitDesc }

// Collect implements prometheus.Collector.
func (l *limits) Collect(ch chan<- prometheus.Metric) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	for of, v := range l.last {
		if !now.Before(v.reset) {
			delete(l.last, of)
			continue
		}
		ch <- prometheus.MustNewConstMetric(limitDesc, prometheus.GaugeValue, float64(v.remaining),
			strconv.FormatInt(of.installation, 10), of.resource)
	}
}
