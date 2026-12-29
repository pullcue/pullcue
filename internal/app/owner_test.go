// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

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
// fixtures' webhooks come from the organisation.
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
	// A removal is handled whoever it is from. A webhook that names no
	// account is not.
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
		{"another organisation's", otherOwner, org, false},
		{"another organisation's installation removed", otherOwner, removed, true},
		{"the owner's, for a personal app", personalOwner, githubapp.Delivery{From: githubapp.UserRef{ID: 98}, Event: githubapp.PullRequestEvent{}}, true},
		{"an organisation's, for a personal app", personalOwner, org, false},
		{"an enterprise's organisation's", enterpriseOwner, org, true},
		{"no account", orgOwner, nobody, false},
		{"a ping", orgOwner, ping, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			called := false
			gh := ownedApp(t, tt.owner, nil)
			h := servedOnly(quietLog(), gh, testUninstaller(t, gh), func(context.Context, githubapp.Delivery, time.Time) error {
				called = true
				return nil
			})
			err := h(t.Context(), tt.d, time.Now())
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
	h := servedOnly(quietLog(), gh, testUninstaller(t, gh), func(context.Context, githubapp.Delivery, time.Time) error { called++; return nil })
	d := githubapp.Delivery{From: githubapp.UserRef{ID: 370073078}, Event: githubapp.PullRequestEvent{}}
	if err := h(t.Context(), d, time.Now()); err == nil || errors.Is(err, githubapp.ErrIgnored) || called != 0 {
		t.Errorf("err %v, handler called %d times", err, called)
	}
	up = true
	for range 2 {
		if err := h(t.Context(), d, time.Now()); err != nil {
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
	a, err := buildOver(t, cfg, slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})), "dev", ownedApp(t, orgOwner, nil), NewSlackClient(cfg))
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
		{"an organisation's app", orgOwner, []int64{7}},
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
			[]string{"level=WARN", "The GitHub App pullcue is public", "should be private", "https://github.com/organizations/acme/settings/apps/pullcue"}},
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

// publicApp returns a client for an organisation's app that anyone can
// install, or, with a failing check, one GitHub will not say that of.
func publicApp(t *testing.T, checkFails bool) *githubapp.App {
	t.Helper()
	return ownedAppOn(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/apps/pullcue" && checkFails:
			w.WriteHeader(http.StatusForbidden)
		case r.URL.Path == "/app", r.URL.Path == "/apps/pullcue":
			_, _ = io.WriteString(w, strings.Replace(fullRegistration, `{"login":"pullcue"}`, orgOwner, 1))
		case r.URL.Path == "/app/hook/deliveries", r.URL.Path == "/app/installations":
			_, _ = io.WriteString(w, `[]`)
		default:
			t.Errorf("GitHub: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
}

// excessApp returns a client for an organisation's private app that has a
// permission PullCue does not need.
func excessApp(t *testing.T) *githubapp.App {
	t.Helper()
	return ownedAppOn(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/app":
			reg := strings.Replace(fullRegistration, `{"login":"pullcue"}`, orgOwner, 1)
			_, _ = io.WriteString(w, strings.Replace(reg, `"permissions":{`, `"permissions":{"contents":"write",`, 1))
		case "/app/hook/deliveries", "/app/installations":
			_, _ = io.WriteString(w, `[]`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
}

// An app with more permissions than PullCue needs is warned about when PullCue
// starts and on the status page, with the address of its settings.
func TestExcessPermissions(t *testing.T) {
	_, slack, _ := standIns(t, http.StatusOK)
	gh := excessApp(t)
	const web = "https://github.com"
	wants := []string{"Contents: Read and write, which PullCue does not need", "https://github.com/organizations/pullcue/settings/apps/pullcue"}

	var buf bytes.Buffer
	reportExcess(slog.New(slog.NewTextHandler(&buf, nil)), web, checkGitHub(t.Context(), gh, false))
	cfg := config.Config{StoreURL: "mem:"}
	cfg.GitHub.WebURL = web
	cfg.GitHub.WebhookSecret = config.NewSecret(testSecret)
	cfg.GitHub.ClientSecret = config.NewSecret("test-client-secret")
	a, err := buildOver(t, cfg, quietLog(), "dev", gh, slack)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close() })
	page := getStatus(t, a)
	for _, want := range wants {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("the log lacks %q: %s", want, buf.String())
		}
		if !strings.Contains(page, want) {
			t.Errorf("the status page lacks %q:\n%s", want, page)
		}
	}

	buf.Reset()
	reportExcess(slog.New(slog.NewTextHandler(&buf, nil)), web, checkGitHub(t.Context(), publicApp(t, false), false))
	if buf.Len() > 0 {
		t.Errorf("a warning about an app with the right permissions: %s", buf.String())
	}
}

// PullCue warns once when it starts, in either mode, about a public app and
// about one with more permissions than it needs.
func TestStartWarnings(t *testing.T) {
	_, slack, key := standIns(t, http.StatusOK)
	normal := fullConfig(t)
	normal.GitHub.PrivateKey = config.NewSecret(key)
	inSetup := normal
	inSetup.SetupToken = config.NewSecret(testSetupToken)
	inSetup.Slack = config.Slack{}
	for _, tt := range []struct {
		name string
		cfg  config.Config
		mode string
	}{
		{"normal mode", normal, "GitHub App checked, it has every permission that PullCue needs"},
		{"setup mode", inSetup, "in setup mode"},
	} {
		for _, app := range []struct {
			gh   *githubapp.App
			want string
		}{
			{publicApp(t, false), "The GitHub App pullcue is public"},
			{excessApp(t), "The GitHub App has more permissions than PullCue needs"},
		} {
			t.Run(tt.name+": "+app.want, func(t *testing.T) {
				log := runUntilListening(t, func(ctx context.Context, log *slog.Logger) error {
					return start(ctx, log, "dev", tt.cfg, app.gh, slack)
				})
				if !strings.Contains(log, tt.mode) || strings.Count(log, app.want) != 1 {
					t.Errorf("log:\n%s", log)
				}
			})
		}
	}
}

// The status page says that the app is public, with the address of its
// settings, and says when it could not find out.
func TestStatusPagePublicApp(t *testing.T) {
	_, slack, _ := standIns(t, http.StatusOK)
	cfg := config.Config{StoreURL: "mem:"}
	cfg.GitHub.WebURL = "https://github.com"
	cfg.GitHub.WebhookSecret = config.NewSecret(testSecret)
	cfg.GitHub.ClientSecret = config.NewSecret("test-client-secret")
	for _, tt := range []struct {
		checkFails bool
		want       string
	}{
		{false, "https://github.com/organizations/pullcue/settings/apps/pullcue and what to do"},
		{true, "PullCue could not check whether the GitHub App is public: "},
	} {
		a, err := buildOver(t, cfg, quietLog(), "dev", publicApp(t, tt.checkFails), slack)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = a.Close() })
		body := getStatus(t, a)
		if !strings.Contains(body, tt.want) || strings.Contains(body, "should be private") == tt.checkFails {
			t.Errorf("with a failing check %v:\n%s", tt.checkFails, body)
		}
	}
}
