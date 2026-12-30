// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package metrics

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/pullcue/pullcue/internal/installpages"
)

// labels is every metric of PullCue's own, with its labels in order. A label is
// added here only when it can hold no name of a repository, a person, a channel or
// a pull request, and only a few values.
var labels = map[string][]string{
	"pullcue_build_info":                             {"version"},
	"pullcue_webhooks_total":                         {"event", "outcome"},
	"pullcue_webhook_duration_seconds":               {"event"},
	"pullcue_notifications_total":                    {"delivery", "kind", "outcome"},
	"pullcue_github_requests_total":                  {"operation", "outcome"},
	"pullcue_github_request_duration_seconds":        {"operation", "outcome"},
	"pullcue_github_rate_limit_remaining":            {"installation", "resource"},
	"pullcue_slack_requests_total":                   {"method", "outcome"},
	"pullcue_slack_request_duration_seconds":         {"method", "outcome"},
	"pullcue_slack_socket_connected":                 nil,
	"pullcue_store_operations_total":                 {"operation", "outcome"},
	"pullcue_store_operation_duration_seconds":       {"operation", "outcome"},
	"pullcue_catchup_last_success_timestamp_seconds": nil,
	"pullcue_catchup_notifications_total":            nil,
}

// descParts takes the name, the fixed labels and the others from the text of a
// description, which gives them in no other way.
var descParts = regexp.MustCompile(`fqName: "([^"]*)".*constLabels: \{([^}]*)\}, variableLabels: \{([^}]*)\}`)

// full returns metrics that have each been given a value.
func full() *Metrics {
	m := New("1.2.3")
	m.Webhook("pull_request", "handled", time.Second)
	m.Notification("approved", "slack", "told")
	m.GitHubCall("get_app", "ok", time.Second)
	m.GitHubLimit(7, "core", 4999, time.Now().Add(time.Hour))
	m.SlackCall("chat.postMessage", "ok", time.Second)
	m.SlackSocket(true)
	m.StoreOperation("get", "ok", time.Millisecond)
	m.CaughtUp(time.Unix(1700000000, 0))
	m.CaughtUpNotification()
	return m
}

// PullCue's metrics have the labels agreed on, and no others. The page for the
// people who run PullCue lists the same.
func TestLabels(t *testing.T) {
	families, err := full().registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	got := map[string][]string{}
	for _, f := range families {
		if !strings.HasPrefix(f.GetName(), "pullcue_") {
			if !strings.HasPrefix(f.GetName(), "go_") && !strings.HasPrefix(f.GetName(), "process_") {
				t.Errorf("%s is neither PullCue's own nor one of Go or the process", f.GetName())
			}
			continue
		}
		var names []string
		for _, l := range f.GetMetric()[0].GetLabel() {
			names = append(names, l.GetName())
		}
		got[f.GetName()] = names
	}
	if !maps.EqualFunc(got, labels, slices.Equal) {
		t.Errorf("the metrics and their labels are\n%v, want\n%v", got, labels)
	}

	// Gather leaves out a metric that has no value, and full may have missed one.
	descs := make(chan *prometheus.Desc)
	go func() {
		full().registry.Describe(descs)
		close(descs)
	}()
	described := map[string][]string{}
	for d := range descs {
		p := descParts.FindStringSubmatch(d.String())
		if p == nil {
			t.Fatalf("cannot read %s", d)
		}
		if !strings.HasPrefix(p[1], "pullcue_") {
			continue
		}
		var names []string
		if p[3] != "" {
			names = strings.Split(p[3], ",")
		}
		if p[2] != "" {
			t.Errorf("%s has fixed labels: %s", p[1], p[2])
		}
		slices.Sort(names)
		described[p[1]] = names
	}
	if !maps.EqualFunc(described, labels, slices.Equal) {
		t.Errorf("the metrics that can be served are\n%v, want\n%v", described, labels)
	}

	page := installpages.Read(t, "metrics.md")
	onPage := map[string][]string{}
	for _, table := range page.TablesHeaded("Metric") {
		for _, r := range table.Rows {
			names := installpages.CodeSpans(r[1])
			slices.Sort(names)
			for _, name := range installpages.CodeSpans(r[0]) {
				onPage[name] = names
			}
		}
	}
	if !maps.EqualFunc(onPage, labels, slices.Equal) {
		t.Errorf("%s lists\n%v, want\n%v", page.Path(), onPage, labels)
	}
}

// The Grafana dashboard that grafana.md offers asks only for metrics that PullCue
// has. A histogram is asked for by its buckets.
func TestDashboard(t *testing.T) {
	const file = "grafana/pullcue-dashboard.json"
	if page := installpages.Read(t, "grafana.md"); !strings.Contains(page.Text, "]("+file+")") {
		t.Errorf("%s does not link %s", page.Path(), file)
	}
	text := installpages.Read(t, file).Text
	if !json.Valid([]byte(text)) {
		t.Fatalf("%s is not JSON", file)
	}
	names := regexp.MustCompile(`pullcue_[a-z_]+`).FindAllString(text, -1)
	if len(names) == 0 {
		t.Fatalf("%s names no metric", file)
	}
	slices.Sort(names)
	for _, name := range slices.Compact(names) {
		if _, ok := labels[strings.TrimSuffix(name, "_bucket")]; !ok {
			t.Errorf("%s asks for %s, which PullCue does not have", file, name)
		}
	}
}

// The dashboard for the log that grafana-logs.md offers is one that anyone can
// import: it asks for its data source, and has nothing of the Grafana it was made
// in. It finds the log by the label that every example on the page sets.
func TestLogsDashboard(t *testing.T) {
	const file = "grafana/pullcue-logs-dashboard.json"
	page := installpages.Read(t, "grafana-logs.md")
	if !strings.Contains(page.Text, "]("+file+")") {
		t.Errorf("%s does not link %s", page.Path(), file)
	}
	type source struct{ Type, UID string }
	var dashboard struct {
		UID    string
		Panels []struct {
			Title      string
			Datasource source
			Targets    []struct {
				Datasource source
				Expr       string
			}
		}
		Templating struct {
			List []struct{ Name, Type, Query string }
		}
	}
	if err := json.Unmarshal([]byte(installpages.Read(t, file).Text), &dashboard); err != nil {
		t.Fatalf("%s: %v", file, err)
	}
	if dashboard.UID != "pullcue-logs" || len(dashboard.Panels) == 0 {
		t.Errorf("%s has the uid %q and %d panels", file, dashboard.UID, len(dashboard.Panels))
	}
	want := source{"loki", "${datasource}"}
	for _, p := range dashboard.Panels {
		if p.Datasource != want || len(p.Targets) == 0 {
			t.Errorf("the panel %q has the data source %v and %d queries", p.Title, p.Datasource, len(p.Targets))
		}
		for _, q := range p.Targets {
			if q.Datasource != want || !strings.Contains(q.Expr, `{service_name="pullcue"}`) {
				t.Errorf("the panel %q asks %v for %s", p.Title, q.Datasource, q.Expr)
			}
		}
	}
	if !slices.ContainsFunc(dashboard.Templating.List, func(v struct{ Name, Type, Query string }) bool {
		return v.Name == "datasource" && v.Type == "datasource" && v.Query == "loki"
	}) {
		t.Errorf("%s does not let people choose their Loki", file)
	}
}

func get(t *testing.T, m *Metrics, method, path string) (int, string) {
	t.Helper()
	w := httptest.NewRecorder()
	m.Handler().ServeHTTP(w, httptest.NewRequest(method, path, nil))
	return w.Code, w.Body.String()
}

func TestHandler(t *testing.T) {
	code, body := get(t, full(), http.MethodGet, "/metrics")
	if code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	for _, want := range []string{
		`pullcue_build_info{version="1.2.3"} 1`,
		`pullcue_webhooks_total{event="pull_request",outcome="handled"} 1`,
		`pullcue_webhook_duration_seconds_sum{event="pull_request"} 1`,
		`pullcue_notifications_total{delivery="slack",kind="approved",outcome="told"} 1`,
		`pullcue_github_requests_total{operation="get_app",outcome="ok"} 1`,
		`pullcue_github_rate_limit_remaining{installation="7",resource="core"} 4999`,
		`pullcue_slack_requests_total{method="chat.postMessage",outcome="ok"} 1`,
		"pullcue_slack_socket_connected 1",
		`pullcue_store_operations_total{operation="get",outcome="ok"} 1`,
		"pullcue_catchup_last_success_timestamp_seconds 1.7e+09",
		"pullcue_catchup_notifications_total 1",
		"go_goroutines ",
		"process_start_time_seconds ",
	} {
		if !strings.Contains(body, "\n"+want) {
			t.Errorf("no line begins %q", want)
		}
	}
	for path, want := range map[string]int{"/": 404, "/status": 404, "/healthz": 404, "/metrics/x": 404} {
		if code, _ := get(t, full(), http.MethodGet, path); code != want {
			t.Errorf("%s: status %d, want %d", path, code, want)
		}
	}
	if code, _ := get(t, full(), http.MethodPost, "/metrics"); code != http.StatusMethodNotAllowed {
		t.Errorf("POST: status %d", code)
	}
}

// Before the counts are started and anything has happened there is nothing of it to
// read, which is what setup mode serves.
func TestNothingReported(t *testing.T) {
	_, body := get(t, New("1.2.3"), http.MethodGet, "/metrics")
	for line := range strings.Lines(body) {
		if strings.HasPrefix(line, "pullcue_") && !strings.HasPrefix(line, "pullcue_build_info") {
			t.Errorf("served before anything was reported: %s", line)
		}
	}
}

// A webhook without a name counts as other, and one that was not handled has no
// duration.
func TestWebhookOther(t *testing.T) {
	m := New("1.2.3")
	m.Webhook("", "refused", 0)
	_, body := get(t, m, http.MethodGet, "/metrics")
	if !strings.Contains(body, `pullcue_webhooks_total{event="other",outcome="refused"} 1`) || strings.Contains(body, "pullcue_webhook_duration") {
		t.Errorf("served:\n%s", body)
	}
}

// What GitHub said of a limit is served until the limit's count starts again.
// Within one count, an answer that arrives late does not raise the number.
func TestLimits(t *testing.T) {
	now := time.Unix(1700000000, 0)
	m := New("1.2.3")
	m.limits.now = func() time.Time { return now }
	const core = `pullcue_github_rate_limit_remaining{installation="7",resource="core"} `
	want := func(when, value string) {
		t.Helper()
		_, body := get(t, m, http.MethodGet, "/metrics")
		if value == "" && strings.Contains(body, core) || value != "" && !strings.Contains(body, core+value+"\n") {
			t.Errorf("%s: want %q in\n%s", when, value, body)
		}
	}
	reset := now.Add(time.Hour)
	m.GitHubLimit(7, "core", 100, reset)
	m.GitHubLimit(7, "graphql", 5, reset)
	want("the first answer", "100")
	m.GitHubLimit(7, "core", 98, reset)
	m.GitHubLimit(7, "core", 99, reset)
	want("answers out of order", "98")
	now = reset
	want("after the reset", "")
	m.GitHubLimit(7, "core", 5000, reset.Add(time.Hour))
	want("the next count", "5000")
	m.GitHubLimit(7, "core", 1, reset)
	want("an answer about the count before", "5000")
}
