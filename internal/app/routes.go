// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package app

import (
	"net/http"

	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/setup"
	"github.com/pullcue/pullcue/internal/signin"
	"github.com/pullcue/pullcue/internal/status"
)

// Who reaches a path, in the words of the path table in
// docs/installation/network.md, which a test compares with this table.
const (
	byGitHub       = "GitHub"
	byUsers        = "Your users' browsers"
	bySetup        = "The browsers of the people doing the install"
	byOrchestrator = "Your orchestrator or load balancer"
	byOperator     = "Whoever runs PullCue"
)

// route is one path PullCue serves, with its methods, who reaches it, and
// its handler in each mode. With no handler, whether the function is nil or
// returns nil, the path is not served in that mode, so it answers 404.
type route struct {
	// pattern is the method and path, as http.ServeMux takes them.
	pattern string
	who     string
	normal  func(*App) http.HandlerFunc
	setup   func(*setup.Wizard) http.HandlerFunc
}

// routes is every path PullCue serves, in both modes. Only the paths under
// /github/ and /setup, and the status page's when PullCue itself asks for a
// sign-in, are meant to be reachable from outside without anything in front
// that asks for one. The handlers are the main port's, which has the status
// page only behind that sign-in or when something in front protects it.
// statusMux always serves it, on the local port.
var routes = []route{
	{"POST " + githubapp.WebhookPath, byGitHub,
		func(a *App) http.HandlerFunc { return a.Webhooks.ServeHTTP },
		func(w *setup.Wizard) http.HandlerFunc { return w.Webhook }},
	{"GET " + githubapp.ConnectPath, byUsers,
		(*App).connect,
		func(w *setup.Wizard) http.HandlerFunc { return w.Callback }},
	{"POST " + githubapp.ConnectPath, byUsers,
		func(a *App) http.HandlerFunc { return a.Linker.Confirm },
		func(w *setup.Wizard) http.HandlerFunc { return w.Callback }},
	{"GET " + githubapp.InstalledPath, bySetup,
		func(a *App) http.HandlerFunc { return a.installed },
		func(w *setup.Wizard) http.HandlerFunc { return w.Installed }},
	{"GET " + setup.Path, bySetup,
		nil,
		func(w *setup.Wizard) http.HandlerFunc { return w.Page }},
	{"GET " + setup.Path + "/{$}", bySetup,
		nil,
		func(*setup.Wizard) http.HandlerFunc { return setup.ToPage }},
	{"GET " + setup.AssetsPath + "{name}", bySetup,
		nil,
		func(*setup.Wizard) http.HandlerFunc { return setup.Asset }},
	{"POST " + setup.Path + "/signin", bySetup,
		nil,
		func(w *setup.Wizard) http.HandlerFunc { return w.SignIn }},
	{"GET " + setup.GitHubPath, bySetup,
		nil,
		func(w *setup.Wizard) http.HandlerFunc { return w.GitHubPage }},
	{"GET " + setup.CreatedPath, bySetup,
		nil,
		func(w *setup.Wizard) http.HandlerFunc { return w.Created }},
	{"GET " + setup.SecretsPath, bySetup,
		nil,
		func(w *setup.Wizard) http.HandlerFunc { return w.SecretsPage }},
	{"POST " + setup.SavedPath, bySetup,
		nil,
		func(w *setup.Wizard) http.HandlerFunc { return w.Saved }},
	{"GET " + setup.InstallPath, bySetup,
		nil,
		func(w *setup.Wizard) http.HandlerFunc { return w.InstallPage }},
	{"GET " + setup.InstallationsPath, bySetup,
		nil,
		func(w *setup.Wizard) http.HandlerFunc { return w.InstallationsPage }},
	{"GET " + setup.ManualPath, bySetup,
		nil,
		func(w *setup.Wizard) http.HandlerFunc { return w.Manual }},
	{"POST " + setup.ByHandPath, bySetup,
		nil,
		func(w *setup.Wizard) http.HandlerFunc { return w.ByHand }},
	{"GET " + setup.HelpPath, bySetup,
		nil,
		func(w *setup.Wizard) http.HandlerFunc { return w.Help }},
	{"GET " + setup.SlackPath, bySetup,
		nil,
		func(w *setup.Wizard) http.HandlerFunc { return w.SlackPage }},
	{"POST " + setup.SlackCreatePath, bySetup,
		nil,
		func(w *setup.Wizard) http.HandlerFunc { return w.CreateSlack }},
	{"GET " + setup.SlackInstallPath, bySetup,
		nil,
		func(w *setup.Wizard) http.HandlerFunc { return w.SlackInstallPage }},
	{"GET " + setup.SlackInstalledPath, bySetup,
		nil,
		func(w *setup.Wizard) http.HandlerFunc { return w.SlackInstalled }},
	{"GET " + setup.SlackSecretsPath, bySetup,
		nil,
		func(w *setup.Wizard) http.HandlerFunc { return w.SlackSecretsPage }},
	{"POST " + setup.SlackSavedPath, bySetup,
		nil,
		func(w *setup.Wizard) http.HandlerFunc { return w.SlackSaved }},
	{"GET " + setup.SlackManualPath, bySetup,
		nil,
		func(w *setup.Wizard) http.HandlerFunc { return w.SlackManual }},
	{"POST " + setup.ManualSavedPath, bySetup,
		nil,
		func(w *setup.Wizard) http.HandlerFunc { return w.ManualSaved }},
	{"POST " + setup.CheckPath, bySetup,
		nil,
		func(w *setup.Wizard) http.HandlerFunc { return w.CheckSlack }},
	{"GET " + status.Path, byOperator,
		(*App).mainStatusPage,
		nil},
	{"GET " + signin.StartPath, byOperator,
		func(a *App) http.HandlerFunc {
			if a.SignIn == nil {
				return nil
			}
			return a.SignIn.Start
		},
		nil},
	{"GET /healthz", byOrchestrator,
		func(*App) http.HandlerFunc { return status.Healthz },
		func(*setup.Wizard) http.HandlerFunc { return status.Healthz }},
}

// connect serves the start of linking and GitHub's redirect after someone
// authorises there. The sign-in and the linker share the path, since it is the
// only callback address a GitHub App is registered with. The state says whose it
// is: the sign-in takes only a state of its own, and the linker everything else.
func (a *App) connect() http.HandlerFunc {
	if a.SignIn == nil {
		return a.Linker.Connect
	}
	return func(w http.ResponseWriter, r *http.Request) {
		if a.SignIn.Owns(r.URL.Query().Get("state")) {
			a.SignIn.Callback(w, r)
			return
		}
		a.Linker.Connect(w, r)
	}
}

// mainStatusPage serves the status page on the main port, or is nil if the
// configuration does not say how the page is protected there.
func (a *App) mainStatusPage() http.HandlerFunc {
	switch {
	case a.Config.StatusBehindProxy:
		return a.Status.Page
	case a.SignIn != nil:
		return a.SignIn.Protect(a.Status.Page)
	}
	return nil
}

// normalMux serves the main port's paths in normal mode.
func normalMux(a *App) *http.ServeMux {
	mux := http.NewServeMux()
	for _, rt := range routes {
		if rt.normal == nil {
			continue
		}
		if h := rt.normal(a); h != nil {
			mux.HandleFunc(rt.pattern, h)
		}
	}
	return mux
}

// statusMux serves the local port: the status page and nothing else.
func statusMux(a *App) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+status.Path, a.Status.Page)
	return mux
}

// SetupMux serves the paths of setup mode. It is exported for the browser tests
// of the setup pages, in setup.
func SetupMux(w *setup.Wizard) *http.ServeMux {
	mux := http.NewServeMux()
	for _, rt := range routes {
		if rt.setup != nil {
			mux.HandleFunc(rt.pattern, rt.setup(w))
		}
	}
	return mux
}
