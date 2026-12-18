package app

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/config"
	"github.com/pullcue/pullcue/internal/githubapp"
)

// The owners an app can have, as GitHub's registration gives them. The
// fixtures' webhooks come from the organization.
const (
	orgOwner        = `{"login":"pullcue","id":370073078,"type":"Organization"}`
	otherOwner      = `{"login":"acme","id":99,"type":"Organization"}`
	personalOwner   = `{"login":"jane","id":98,"type":"User"}`
	enterpriseOwner = `{"id":5,"slug":"acme-ent","name":"Acme Enterprise"}`
)

// ownedApp returns a client for an app with the given owner. paths are
// GitHub's answers to any other call.
func ownedApp(t *testing.T, owner string, paths map[string]string) *githubapp.App {
	t.Helper()
	return ownedAppOn(t, func(w http.ResponseWriter, r *http.Request) {
		body, ok := paths[r.URL.Path]
		switch {
		case r.URL.Path == "/app":
			_, _ = io.WriteString(w, `{"slug":"pullcue","owner":`+owner+`}`)
		case ok:
			_, _ = io.WriteString(w, body)
		default:
			t.Errorf("GitHub: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
}

func ownedAppOn(t *testing.T, h http.HandlerFunc) *githubapp.App {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return githubapp.NewApp(1, key, srv.URL, srv.URL+"/graphql", time.Now)
}

// A webhook reaches the handler only from an account PullCue serves: the
// app's owner, or any account if an enterprise owns the app. The ping comes
// from no account.
func TestServedOnly(t *testing.T) {
	org := githubapp.Delivery{From: githubapp.UserRef{ID: 370073078}, Event: githubapp.PullRequestEvent{}}
	// Not even a removal is handled, and nor is a webhook that names no
	// account.
	removed := githubapp.Delivery{From: githubapp.UserRef{ID: 370073078}, Event: githubapp.InstallationEvent{Action: "deleted"}}
	nobody := githubapp.Delivery{Event: githubapp.StatusEvent{}}
	ping := githubapp.Delivery{Event: githubapp.PingEvent{}}
	for _, tt := range []struct {
		name   string
		owner  string
		d      githubapp.Delivery
		passed bool
	}{
		{"the owner's", orgOwner, org, true},
		{"the owner's installation removed", orgOwner, removed, true},
		{"another organization's", otherOwner, org, false},
		{"another organization's installation removed", otherOwner, removed, false},
		{"an organization's, for a personal app", personalOwner, org, false},
		{"an enterprise's organization's", enterpriseOwner, org, true},
		{"no account", orgOwner, nobody, false},
		{"a ping", orgOwner, ping, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			called := false
			h := servedOnly(ownedApp(t, tt.owner, nil), func(context.Context, githubapp.Delivery) error {
				called = true
				return nil
			})
			err := h(t.Context(), tt.d)
			if called != tt.passed || errors.Is(err, githubapp.ErrIgnored) == tt.passed || (tt.passed && err != nil) {
				t.Errorf("passed on %v, err %v", called, err)
			}
		})
	}
}

// While GitHub cannot say who owns the app, a webhook fails rather than
// being handled or dropped. Once it has, it is not asked again.
func TestServedOnlyOwnerUnknown(t *testing.T) {
	up, asked, called := false, 0, 0
	gh := ownedAppOn(t, func(w http.ResponseWriter, _ *http.Request) {
		asked++
		if !up {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_, _ = io.WriteString(w, `{"owner":`+orgOwner+`}`)
	})
	h := servedOnly(gh, func(context.Context, githubapp.Delivery) error { called++; return nil })
	d := githubapp.Delivery{From: githubapp.UserRef{ID: 370073078}, Event: githubapp.PullRequestEvent{}}
	if err := h(t.Context(), d); err == nil || errors.Is(err, githubapp.ErrIgnored) || called != 0 {
		t.Errorf("err %v, handler called %d times", err, called)
	}
	up = true
	for range 2 {
		if err := h(t.Context(), d); err != nil {
			t.Error(err)
		}
	}
	if asked != 2 || called != 2 {
		t.Errorf("asked GitHub %d times, want 2; handler called %d times, want 2", asked, called)
	}
}

// PullCue as it is built ignores another account's webhook, without reading
// the pull request, and answers 200.
func TestBuildIgnoresOtherAccounts(t *testing.T) {
	cfg := config.Config{StoreURL: "mem:"}
	cfg.GitHub.WebhookSecret = config.NewSecret(testSecret)
	cfg.GitHub.ClientSecret = config.NewSecret("test-client-secret")
	var buf bytes.Buffer
	a, err := build(t.Context(), cfg, slog.New(slog.NewTextHandler(&buf, nil)), "dev", ownedApp(t, orgOwner, nil), NewSlackClient(cfg))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close() })
	body := []byte(`{"action":"opened","number":7,"installation":{"id":3},"repository":{"id":5,"name":"r","owner":{"id":66,"login":"stranger","type":"User"}},"pull_request":{"user":{"id":9,"login":"x","type":"User"}}}`)
	w := httptest.NewRecorder()
	a.Handler.ServeHTTP(w, webhookRequest("pull_request", body))
	if w.Code != http.StatusOK || !strings.Contains(buf.String(), `msg="webhook ignored"`) || !strings.Contains(buf.String(), "account=stranger") {
		t.Errorf("status %d, log:\n%s", w.Code, buf.String())
	}
}

// To the features, an installation on another account does not exist.
func TestInstallationsServed(t *testing.T) {
	const own, other = `{"id":7,"account":` + orgOwner + `}`, `{"id":8,"account":{"login":"stranger","id":66,"type":"User"}}`
	paths := map[string]string{
		"/app/installations":            `[` + other + `,` + own + `]`,
		"/repos/pullcue/a/installation": own, "/repositories/1/installation": own,
		"/repos/stranger/b/installation": other, "/repositories/2/installation": other,
	}
	for _, tt := range []struct {
		name, owner string
		want        []int64
	}{
		{"an organization's app", orgOwner, []int64{7}},
		{"an enterprise's app", enterpriseOwner, []int64{8, 7}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := t.Context()
			g := installations{ownedApp(t, tt.owner, paths)}
			list, err := g.Installations(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var ids []int64
			for _, i := range list {
				ids = append(ids, i.ID)
			}
			if !slices.Equal(ids, tt.want) {
				t.Errorf("installations %v, want %v", ids, tt.want)
			}
			for _, r := range []struct {
				owner, name string
				repo, inst  int64
			}{{"pullcue", "a", 1, 7}, {"stranger", "b", 2, 8}} {
				want := slices.Contains(tt.want, r.inst)
				byName, ok, err := g.RepositoryInstallation(ctx, r.owner, r.name)
				if err != nil || ok != want || (ok && byName.ID != r.inst) || (!ok && byName.ID != 0) {
					t.Errorf("%s/%s: %+v, %v, %v", r.owner, r.name, byName, ok, err)
				}
				byID, ok, err := g.RepositoryInstallationByID(ctx, r.repo)
				if err != nil || ok != want || (ok && byID.ID != r.inst) || (!ok && byID.ID != 0) {
					t.Errorf("repository %d: %+v, %v, %v", r.repo, byID, ok, err)
				}
			}
		})
	}
}

// A public app is warned about, and a check that could not be made is only
// noted.
func TestReportPublic(t *testing.T) {
	reg := githubapp.Registration{Slug: "pullcue", Owner: githubapp.Account{Login: "acme", Type: "Organization"}}
	for _, tt := range []struct {
		name string
		c    githubapp.AppCheck
		want []string
	}{
		{"public", githubapp.AppCheck{Registration: reg, Public: true},
			[]string{"level=WARN", "DANGER", "Make it private now", "https://github.com/organizations/acme/settings/apps/pullcue"}},
		{"unknown", githubapp.AppCheck{Registration: reg, PublicErr: errors.New("rate limited")},
			[]string{"level=INFO", "could not check whether the GitHub App is public", "rate limited"}},
		{"private", githubapp.AppCheck{Registration: reg}, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			reportPublic(slog.New(slog.NewTextHandler(&buf, nil)), "https://github.com", tt.c)
			for _, want := range tt.want {
				if !strings.Contains(buf.String(), want) {
					t.Errorf("the log lacks %q: %s", want, buf.String())
				}
			}
			if tt.want == nil && buf.Len() > 0 {
				t.Errorf("log: %s", buf.String())
			}
		})
	}
}

// The warning reaches the status page.
func TestGitHubFactsPublic(t *testing.T) {
	c := githubapp.AppCheck{Registration: githubapp.Registration{Slug: "pullcue", Owner: githubapp.Account{Login: "acme", Type: "Organization"}}}
	if app, _ := githubFacts(c, "https://github.com"); app.Danger != nil {
		t.Errorf("a private app: %q", app.Danger)
	}
	c.Public = true
	if app, _ := githubFacts(c, "https://github.com"); len(app.Danger) == 0 || !strings.Contains(app.Danger[0], "DANGER") {
		t.Errorf("a public app: %q", app.Danger)
	}
}
