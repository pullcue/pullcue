// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package githubapp

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const checkRegistration = `{"id":7,"slug":"pullcue-acme","name":"PullCue acme","owner":{"login":"acme","type":"Organization"},
	"permissions":{"metadata":"read","pull_requests":"read","checks":"read","statuses":"read","actions":"read","members":"read"},
	"events":["check_run","organization","pull_request","pull_request_review","status","workflow_run"]}`

// checkFake serves a registration, the installations, and a repository
// count for each installation from counts. An installation not in counts
// fails to count.
func checkFake(t *testing.T, registration, installations string, counts map[string]int) *fakeGitHub {
	f := newFake(t)
	f.handle("GET /app", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, registration)
	})
	f.handle("GET /app/installations", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, installations)
	})
	f.handle("GET /installation/repositories", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("per_page") != "1" {
			t.Errorf("per_page = %q", r.URL.Query().Get("per_page"))
		}
		// The token is ghs_<installation>_<n>.
		inst := strings.Split(strings.TrimPrefix(r.Header.Get("Authorization"), "token ghs_"), "_")[0]
		n, ok := counts[inst]
		if !ok {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = fmt.Fprintf(w, `{"total_count":%d,"repositories":[{"id":1,"full_name":"acme/one"}]}`, n)
	})
	return f
}

func TestCheckWorking(t *testing.T) {
	f := checkFake(t, checkRegistration, `[
		{"id":1,"account":{"login":"acme","type":"Organization"},"repository_selection":"all","suspended_at":null},
		{"id":2,"account":{"login":"jane","type":"User"},"repository_selection":"selected"}]`,
		map[string]int{"1": 12, "2": 3})
	c := f.app().Check(context.Background(), CurrentSpec())
	if !c.Accepted() || c.Refused() || c.Err != nil {
		t.Fatalf("err %v, accepted %v, refused %v", c.Err, c.Accepted(), c.Refused())
	}
	if c.Registration.Slug != "pullcue-acme" || c.Registration.Name != "PullCue acme" || c.Registration.Owner.Login != "acme" {
		t.Errorf("registration %+v", c.Registration)
	}
	if len(c.Differences) != 0 || c.InstallationsErr != nil {
		t.Errorf("differences %q, installations err %v", c.Differences, c.InstallationsErr)
	}
	if len(c.Installations) != 2 {
		t.Fatalf("installations %+v", c.Installations)
	}
	first, second := c.Installations[0], c.Installations[1]
	if first.ID != 1 || first.Account.Login != "acme" || first.RepositorySelection != "all" || first.Suspended() ||
		first.Repositories != 12 || first.RepositoriesErr != nil {
		t.Errorf("first %+v", first)
	}
	if second.ID != 2 || second.Account.Type != "User" || second.RepositorySelection != "selected" ||
		second.Repositories != 3 || second.RepositoriesErr != nil {
		t.Errorf("second %+v", second)
	}
}

func TestCheckRefused(t *testing.T) {
	f := newFake(t)
	f.handle("GET /app", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"message":"A JSON web token could not be decoded"}`)
	})
	f.handle("GET /app/installations", func(http.ResponseWriter, *http.Request) {
		t.Error("installations listed after the credentials were refused")
	})
	c := f.app().Check(context.Background(), CurrentSpec())
	if c.Accepted() || !c.Refused() || c.Registration.Slug != "" || c.Installations != nil {
		t.Errorf("check %+v", c)
	}
}

// An app ID that names no app is answered 404 "Integration not found", which
// is a refusal of the credentials, not a failure to reach GitHub.
func TestCheckNoSuchApp(t *testing.T) {
	f := newFake(t)
	f.handle("GET /app", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"Integration not found"}`)
	})
	f.handle("GET /app/installations", func(http.ResponseWriter, *http.Request) {
		t.Error("installations listed after the app ID was refused")
	})
	c := f.app().Check(context.Background(), CurrentSpec())
	if c.Accepted() || !c.Refused() || !c.NoSuchApp() || c.Installations != nil || c.AppID != f.app().id || c.AppID == 0 {
		t.Errorf("check %+v", c)
	}
}

// Only GitHub saying no to the credentials is a refusal. A server error, a
// rate limit, a timeout or a lost connection is not.
func TestCheckFailedIsNotRefused(t *testing.T) {
	for _, status := range []int{http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusForbidden, http.StatusTooManyRequests} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			f := newFake(t)
			f.handle("GET /app", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) })
			c := f.app().Check(context.Background(), CurrentSpec())
			if c.Accepted() || c.Refused() || c.NoSuchApp() || c.Err == nil {
				t.Errorf("check %+v", c)
			}
		})
	}
	t.Run("timeout", func(t *testing.T) {
		f := newFake(t)
		f.handle("GET /app", func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		c := f.app().Check(ctx, CurrentSpec())
		if c.Accepted() || c.Refused() || c.NoSuchApp() || c.Err == nil {
			t.Errorf("check %+v", c)
		}
	})
}

func TestCheckUnreachable(t *testing.T) {
	f := newFake(t)
	a := f.app()
	f.srv.Close()
	c := a.Check(context.Background(), CurrentSpec())
	if c.Accepted() || c.Refused() || c.Err == nil {
		t.Errorf("check %+v", c)
	}
}

func TestCheckMissingPermission(t *testing.T) {
	reg := strings.Replace(checkRegistration, `"members":"read"`, `"administration":"read"`, 1)
	f := checkFake(t, reg, `[]`, nil)
	c := f.app().Check(context.Background(), CurrentSpec())
	if !c.Accepted() || len(c.Differences) != 1 || !strings.Contains(c.Differences[0], "members") {
		t.Errorf("err %v, differences %q", c.Err, c.Differences)
	}
}

func TestCheckNoInstallations(t *testing.T) {
	f := checkFake(t, checkRegistration, `[]`, nil)
	c := f.app().Check(context.Background(), CurrentSpec())
	if !c.Accepted() || c.InstallationsErr != nil || c.Installations == nil || len(c.Installations) != 0 {
		t.Errorf("installations %+v, err %v", c.Installations, c.InstallationsErr)
	}
}

func TestCheckSuspendedInstallation(t *testing.T) {
	f := checkFake(t, checkRegistration, `[
		{"id":1,"account":{"login":"acme","type":"Organization"},"repository_selection":"all","suspended_at":"2026-12-01T10:00:00Z"},
		{"id":2,"account":{"login":"globex","type":"Organization"},"repository_selection":"all"}]`,
		map[string]int{"2": 4})
	c := f.app().Check(context.Background(), CurrentSpec())
	if len(c.Installations) != 2 {
		t.Fatalf("installations %+v, err %v", c.Installations, c.InstallationsErr)
	}
	suspended := c.Installations[0]
	if !suspended.Suspended() || !suspended.SuspendedAt.Equal(time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)) ||
		suspended.Repositories != 0 || suspended.RepositoriesErr != nil {
		t.Errorf("suspended %+v", suspended)
	}
	if f.tokenCount("1") != 0 {
		t.Error("a token was asked for a suspended installation")
	}
	if c.Installations[1].Suspended() || c.Installations[1].Repositories != 4 {
		t.Errorf("second %+v", c.Installations[1])
	}
}

func TestCheckCountFails(t *testing.T) {
	f := checkFake(t, checkRegistration, `[
		{"id":1,"account":{"login":"acme","type":"Organization"}},
		{"id":2,"account":{"login":"globex","type":"Organization"}}]`,
		map[string]int{"2": 5})
	c := f.app().Check(context.Background(), CurrentSpec())
	if len(c.Installations) != 2 || c.Installations[0].RepositoriesErr == nil || c.Installations[1].Repositories != 5 {
		t.Errorf("installations %+v", c.Installations)
	}
}

// The installations are counted at the same time, so that many of them fit
// in a short limit, and no more than countsAtOnce at once.
func TestCheckCountsAtOnce(t *testing.T) {
	const installs = countsAtOnce + 4
	var list []string
	for i := 1; i <= installs; i++ {
		list = append(list, fmt.Sprintf(`{"id":%d,"account":{"login":"org%d","type":"Organization"}}`, i, i))
	}
	f := checkFake(t, checkRegistration, "["+strings.Join(list, ",")+"]", nil)
	var mu sync.Mutex
	inFlight, most := 0, 0
	full := make(chan struct{})
	f.handle("GET /installation/repositories", func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		inFlight++
		most = max(most, inFlight)
		if inFlight == countsAtOnce {
			close(full)
		}
		mu.Unlock()
		// Hold each answer until countsAtOnce are waiting together, which
		// counting one after another never reaches.
		select {
		case <-full:
		case <-time.After(5 * time.Second):
		}
		mu.Lock()
		inFlight--
		mu.Unlock()
		_, _ = io.WriteString(w, `{"total_count":2,"repositories":[{"id":1}]}`)
	})
	c := f.app().Check(context.Background(), CurrentSpec())
	if len(c.Installations) != installs {
		t.Fatalf("installations %+v, err %v", c.Installations, c.InstallationsErr)
	}
	for n, ic := range c.Installations {
		if ic.Account.Login != fmt.Sprintf("org%d", n+1) || ic.Repositories != 2 || ic.RepositoriesErr != nil {
			t.Errorf("installation %d: %+v", n, ic)
		}
	}
	select {
	case <-full:
	default:
		t.Error("the installations were not counted at the same time")
	}
	if most > countsAtOnce {
		t.Errorf("%d counted at once, more than %d", most, countsAtOnce)
	}
}

// CheckForAlerts finds what Check does, but for the numbers of repositories,
// and asks for nothing as an installation.
func TestCheckForAlerts(t *testing.T) {
	reg := strings.Replace(checkRegistration, `"owner":{`, `"owner":{"id":5,`, 1)
	reg = strings.Replace(reg, `"members":"read"`, `"administration":"read"`, 1)
	f := newFake(t)
	for path, body := range map[string]string{
		"GET /app":               reg,
		"GET /apps/pullcue-acme": reg,
		"GET /app/installations": `[
			{"id":1,"account":{"id":5,"login":"acme","type":"Organization"}},
			{"id":2,"account":{"id":5,"login":"acme","type":"Organization"},"suspended_at":"2026-12-01T10:00:00Z"},
			{"id":3,"account":{"id":6,"login":"stranger","type":"User"}}]`,
	} {
		f.handle(path, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, body) })
	}
	f.handle("GET /installation/repositories", func(http.ResponseWriter, *http.Request) {
		t.Error("the repositories were counted")
	})
	c := f.app().CheckForAlerts(context.Background(), CurrentSpec())
	if !c.Accepted() || !c.Public || c.PublicErr != nil || len(c.Differences) != 1 || c.InstallationsErr != nil {
		t.Errorf("check %+v", c)
	}
	if len(c.Installations) != 2 || c.Installations[0].Suspended() || !c.Installations[1].Suspended() {
		t.Errorf("installations %+v", c.Installations)
	}
	for _, ic := range c.Installations {
		if ic.Repositories != 0 || ic.RepositoriesErr != nil {
			t.Errorf("installation %+v", ic)
		}
	}
	if len(c.Ignored) != 1 || c.Ignored[0].Account.Login != "stranger" {
		t.Errorf("ignored %+v", c.Ignored)
	}
	if n := f.tokenCount("1"); n != 0 {
		t.Errorf("%d tokens asked for", n)
	}
}

func TestCheckInstallationsFail(t *testing.T) {
	f := newFake(t)
	f.handle("GET /app", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, checkRegistration)
	})
	f.handle("GET /app/installations", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	})
	c := f.app().Check(context.Background(), CurrentSpec())
	if !c.Accepted() || c.InstallationsErr == nil || c.Installations != nil {
		t.Errorf("check %+v", c)
	}
}

func TestCheckRegistration(t *testing.T) {
	reg := strings.Replace(checkRegistration, `"members":"read"`, `"administration":"read"`, 1)
	f := newFake(t)
	f.handle("GET /app", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, reg)
	})
	f.handle("GET /app/installations", func(http.ResponseWriter, *http.Request) {
		t.Error("the installations were listed")
	})
	c := f.app().CheckRegistration(context.Background(), CurrentSpec())
	if !c.Accepted() || c.Registration.Slug != "pullcue-acme" || len(c.Differences) != 1 || c.Installations != nil || c.InstallationsErr != nil {
		t.Errorf("check %+v", c)
	}
}

// An app that an enterprise owns has an owner with a slug and a name, and no
// login or type, as GitHub's GET /app gives it.
func TestCheckEnterpriseOwner(t *testing.T) {
	reg := strings.Replace(checkRegistration, `"owner":{"login":"acme","type":"Organization"}`,
		`"owner":{"id":5,"slug":"acme-ent","name":"Acme Enterprise","html_url":"https://github.com/enterprises/acme-ent"}`, 1)
	f := checkFake(t, reg, `[]`, nil)
	c := f.app().Check(context.Background(), CurrentSpec())
	if o := c.Registration.Owner; !c.Accepted() || o.Slug != "acme-ent" || o.Login != "" || o.Type != "" || o.ID != 5 {
		t.Errorf("err %v, owner %+v", c.Err, c.Registration.Owner)
	}
}

// reposFake serves an app whose owner has no ID, as the accounts it serves
// have none, the installations, and for each installation in names
// its repositories' full names, and a total of names plus more. An
// installation not in names fails to list.
func reposFake(t *testing.T, installations string, names map[string][]string, more map[string]int) *fakeGitHub {
	f := newFake(t)
	f.handle("GET /app", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, checkRegistration)
	})
	f.handle("GET /app/installations", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, installations)
	})
	f.handle("GET /installation/repositories", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("per_page") != "100" || r.URL.Query().Has("page") {
			t.Errorf("query %q", r.URL.RawQuery)
		}
		// The token is ghs_<installation>_<n>.
		inst := strings.Split(strings.TrimPrefix(r.Header.Get("Authorization"), "token ghs_"), "_")[0]
		list, ok := names[inst]
		if !ok {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		var repos []string
		for i, name := range list {
			repos = append(repos, fmt.Sprintf(`{"id":%d,"full_name":%q}`, i+1, name))
		}
		// GitHub links to the next page past 100, which is not followed.
		w.Header().Set("Link", `<`+f.srv.URL+`/installation/repositories?per_page=100&page=2>; rel="next"`)
		_, _ = fmt.Fprintf(w, `{"total_count":%d,"repositories":[%s]}`, len(list)+more[inst], strings.Join(repos, ","))
	})
	return f
}

func TestInstalledRepositories(t *testing.T) {
	f := reposFake(t, `[
		{"id":1,"account":{"login":"acme","type":"Organization"},"repository_selection":"selected"},
		{"id":2,"account":{"login":"jane","type":"User"},"repository_selection":"all"},
		{"id":3,"account":{"login":"globex","type":"Organization"},"repository_selection":"all","suspended_at":"2026-12-01T10:00:00Z"},
		{"id":4,"account":{"login":"initech","type":"Organization"},"repository_selection":"all"}]`,
		map[string][]string{"1": {"acme/api", "acme/web"}, "2": {}}, map[string]int{"1": 1140})
	found, _, err := f.app().InstalledRepositories(context.Background())
	if err != nil || len(found) != 4 {
		t.Fatalf("found %+v, err %v", found, err)
	}
	acme, jane, globex, initech := found[0], found[1], found[2], found[3]
	if acme.ID != 1 || acme.Account.Login != "acme" || acme.RepositorySelection != "selected" ||
		!slices.Equal(acme.Names, []string{"acme/api", "acme/web"}) || acme.Total != 1142 || acme.Err != nil {
		t.Errorf("acme %+v", acme)
	}
	if jane.Account.Type != "User" || jane.RepositorySelection != "all" || len(jane.Names) != 0 || jane.Total != 0 || jane.Err != nil {
		t.Errorf("jane %+v", jane)
	}
	if !globex.Suspended() || globex.Names != nil || globex.Total != 0 || globex.Err != nil || f.tokenCount("3") != 0 {
		t.Errorf("suspended %+v, %d tokens", globex, f.tokenCount("3"))
	}
	if initech.Err == nil || initech.Names != nil || initech.Total != 0 {
		t.Errorf("failed list %+v", initech)
	}
}

func TestInstalledRepositoriesFail(t *testing.T) {
	f := newFake(t)
	f.handle("GET /app/installations", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	})
	f.handle("GET /installation/repositories", func(http.ResponseWriter, *http.Request) {
		t.Error("repositories read without the installations")
	})
	if found, _, err := f.app().InstalledRepositories(context.Background()); err == nil || found != nil {
		t.Errorf("found %+v, err %v", found, err)
	}
	f = reposFake(t, `[]`, nil, nil)
	if found, _, err := f.app().InstalledRepositories(context.Background()); err != nil || found == nil || len(found) != 0 {
		t.Errorf("none: found %+v, err %v", found, err)
	}
}

func TestInstallationSettingsURL(t *testing.T) {
	for _, tt := range []struct {
		account Account
		want    string
	}{
		{Account{Login: "acme", Type: "Organization"}, "https://github.example/organizations/acme/settings/installations/42"},
		{Account{Login: "jane", Type: "User"}, "https://github.example/settings/installations/42"},
		{Account{Login: "a b", Type: "Organization"}, "https://github.example/organizations/a%20b/settings/installations/42"},
		{Account{Type: "Organization"}, ""},
		{Account{Login: "acme", Type: "Bot"}, ""},
		{Account{Slug: "acme-ent"}, ""},
	} {
		if got := (Installation{ID: 42, Account: tt.account}).SettingsURL("https://github.example/"); got != tt.want {
			t.Errorf("%+v: %q, want %q", tt.account, got, tt.want)
		}
	}
}

// An installation on an account other than the app's owner is named apart,
// and nothing is read as it. An enterprise's app is for every account it is
// installed on.
func TestCheckIgnoredInstallations(t *testing.T) {
	const insts = `[
		{"id":1,"account":{"id":66,"login":"stranger","type":"User"},"repository_selection":"all"},
		{"id":2,"account":{"id":10,"login":"acme","type":"Organization"},"repository_selection":"all"}]`
	owned := strings.Replace(checkRegistration, `"owner":{`, `"owner":{"id":10,`, 1)
	f := checkFake(t, owned, insts, map[string]int{"2": 3})
	c := f.app().Check(context.Background(), CurrentSpec())
	if len(c.Installations) != 1 || c.Installations[0].Account.Login != "acme" || c.Installations[0].Repositories != 3 ||
		len(c.Ignored) != 1 || c.Ignored[0].Account.Login != "stranger" {
		t.Errorf("installations %+v, ignored %+v", c.Installations, c.Ignored)
	}

	enterprise := strings.Replace(checkRegistration, `"owner":{"login":"acme","type":"Organization"}`, `"owner":{"id":5,"slug":"acme-ent"}`, 1)
	f = checkFake(t, enterprise, insts, map[string]int{"1": 1, "2": 3})
	if c := f.app().Check(context.Background(), CurrentSpec()); len(c.Installations) != 2 || len(c.Ignored) != 0 {
		t.Errorf("an enterprise's app: installations %+v, ignored %+v", c.Installations, c.Ignored)
	}
}

// GitHub shows a public app to anyone, and a private one to nobody. Any
// other answer says nothing, and stops nothing else.
func TestCheckPublic(t *testing.T) {
	enterprise := strings.Replace(checkRegistration, `"owner":{"login":"acme","type":"Organization"}`, `"owner":{"id":5,"slug":"acme-ent"}`, 1)
	for _, tt := range []struct {
		name, registration string
		status             int
		body               string
		asked, public      bool
		wantErr            bool
	}{
		{"private", checkRegistration, 404, `{"message":"Not Found"}`, true, false, false},
		{"public", checkRegistration, 200, `{"id":7,"slug":"pullcue-acme"}`, true, true, false},
		{"public, a personal account's", strings.Replace(checkRegistration, `"Organization"`, `"User"`, 1), 200, `{"id":7}`, true, true, false},
		{"another app of that name", checkRegistration, 200, `{"id":8,"slug":"pullcue-acme"}`, true, false, false},
		{"rate limited", checkRegistration, 403, `{"message":"API rate limit exceeded"}`, true, false, true},
		{"refused", checkRegistration, 401, `{}`, true, false, true},
		{"an enterprise's app", enterprise, 200, `{"id":7}`, false, false, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := checkFake(t, tt.registration, `[]`, nil)
			asked := false
			f.handle("GET /apps/pullcue-acme", func(w http.ResponseWriter, _ *http.Request) {
				asked = true
				w.WriteHeader(tt.status)
				_, _ = io.WriteString(w, tt.body)
			})
			c := f.app().CheckRegistration(context.Background(), CurrentSpec())
			if !c.Accepted() || c.Refused() || asked != tt.asked || c.Public != tt.public || (c.PublicErr != nil) != tt.wantErr {
				t.Errorf("asked %v, check %+v", asked, c)
			}
			if c := f.app().Check(context.Background(), CurrentSpec()); !c.Accepted() || c.InstallationsErr != nil ||
				c.Public != tt.public || (c.PublicErr != nil) != tt.wantErr {
				t.Errorf("the full check: %+v", c)
			}
		})
	}
}

// The installations are read while GitHub is asked whether the app is
// public, so that a slow answer there does not use up their time.
func TestCheckPublicBesideInstallations(t *testing.T) {
	f := checkFake(t, checkRegistration, `[]`, nil)
	listed := make(chan struct{})
	f.handle("GET /app/installations", func(w http.ResponseWriter, _ *http.Request) {
		close(listed)
		_, _ = io.WriteString(w, `[]`)
	})
	f.handle("GET /apps/pullcue-acme", func(w http.ResponseWriter, _ *http.Request) {
		select {
		case <-listed:
		case <-time.After(publicTimeout):
		}
		_, _ = io.WriteString(w, `{"id":7}`)
	})
	if c := f.app().Check(context.Background(), CurrentSpec()); !c.Public || c.InstallationsErr != nil {
		t.Errorf("check %+v", c)
	}
}

// On GitHub Enterprise Server, the warning names the server. An app whose
// name is not known is called by its slug.
func TestPublicWarningEnterpriseServer(t *testing.T) {
	reg := Registration{Slug: "pullcue", Owner: Account{Login: "acme", Type: "Organization"}}
	if got := reg.PublicWarning("https://github.example.com").Danger; !strings.Contains(got, "The GitHub App pullcue is public, so anyone on github.example.com can install it") {
		t.Errorf("%s", got)
	}
}

func TestPublicWarning(t *testing.T) {
	for _, tt := range []struct {
		owner Account
		url   string
	}{
		{Account{Login: "acme", Type: "Organization"}, "https://github.com/organizations/acme/settings/apps/pullcue-acme"},
		{Account{Login: "jane", Type: "User"}, "https://github.com/settings/apps/pullcue-acme"},
	} {
		text := strings.Join(Registration{Slug: "pullcue-acme", Name: "PullCue acme", Owner: tt.owner}.PublicWarning("https://github.com/").Lines(), " ")
		for _, want := range []string{"anyone on GitHub can install it", "should be private", "PullCue uninstalls itself from there, except while it is in setup mode", "The GitHub App PullCue acme is public", " " + tt.url + " ", "click Make private"} {
			if !strings.Contains(text, want) {
				t.Errorf("the warning lacks %q: %s", want, text)
			}
		}
	}
}

// The repositories of an installation PullCue does not serve are not read.
func TestInstalledRepositoriesIgnored(t *testing.T) {
	f := reposFake(t, `[
		{"id":1,"account":{"id":66,"login":"stranger","type":"User"}},
		{"id":2,"account":{"login":"acme","type":"Organization"}}]`,
		map[string][]string{"1": {"stranger/one"}, "2": {"acme/one"}}, nil)
	got, ignored, err := f.app().InstalledRepositories(context.Background())
	if err != nil || len(got) != 1 || got[0].Account.Login != "acme" ||
		len(ignored) != 1 || ignored[0].Account.Login != "stranger" || f.tokenCount("1") != 0 {
		t.Errorf("%+v, ignored %+v, %v, %d tokens for the other account", got, ignored, err, f.tokenCount("1"))
	}
}

func TestAppSettingsURL(t *testing.T) {
	for _, tt := range []struct {
		owner      Account
		slug, want string
	}{
		{Account{Login: "acme", Type: "Organization"}, "pc", "https://github.com/organizations/acme/settings/apps/pc"},
		{Account{Login: "jane", Type: "User"}, "pc", "https://github.com/settings/apps/pc"},
		{Account{Slug: "acme-ent"}, "pc", "https://github.com/enterprises/acme-ent/settings/apps/pc"},
		{Account{Login: "acme", Type: "Organization"}, "", ""},
		{Account{}, "pc", ""},
	} {
		if got := tt.owner.AppSettingsURL("https://github.com/", tt.slug); got != tt.want {
			t.Errorf("%+v, %q: %q, want %q", tt.owner, tt.slug, got, tt.want)
		}
	}
}

// GitHub's answer that the app is private is used for privateFor, and an
// answer that it is public is asked again each time. When GitHub refuses
// for its rate limit, its last answer that the same app is public stands.
// Any other refusal is an error, and so is one with no such answer before
// it.
func TestCheckPublicKept(t *testing.T) {
	f := checkFake(t, checkRegistration, `[]`, nil)
	asked := 0
	status, body := 404, `{"message":"Not Found"}`
	limited, retry := false, false
	f.handle("GET /apps/{slug}", func(w http.ResponseWriter, _ *http.Request) {
		asked++
		if limited {
			w.Header().Set("X-RateLimit-Remaining", "0")
		}
		if retry {
			w.Header().Set("Retry-After", "60")
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	})
	a := f.app()
	check := func(when string, wantAsked int, wantPublic, wantErr bool) {
		t.Helper()
		c := a.CheckRegistration(context.Background(), CurrentSpec())
		if asked != wantAsked || c.Public != wantPublic || (c.PublicErr != nil) != wantErr {
			t.Errorf("%s: asked %d times, public %v (%v), want %d, %v, error %v", when, asked, c.Public, c.PublicErr, wantAsked, wantPublic, wantErr)
		}
	}

	status, limited = 403, true
	check("rate limited with no answer before", 1, false, true)

	status, limited = 404, false
	check("private", 2, false, false)
	f.clock.advance(privateFor - time.Second)
	check("private, a moment before it is asked again", 2, false, false)
	f.clock.advance(time.Second)
	status, limited = 403, true
	check("private 15 minutes ago, then rate limited", 3, false, true)
	status, limited = 404, false
	check("private again", 4, false, false)
	f.clock.advance(privateFor)

	status, body, limited = 200, `{"id":7,"slug":"pullcue-acme"}`, false
	check("public", 5, true, false)
	check("public, asked again", 6, true, false)
	status, body, limited = 403, `{"message":"API rate limit exceeded"}`, true
	check("public, then rate limited", 7, true, false)
	limited, retry = false, true
	check("public, then a secondary rate limit", 8, true, false)
	status, retry = 429, false
	check("public, then too many requests", 9, true, false)
	status = 403
	check("public, then a rate limit that only the message names", 10, true, false)
	body = `{"message":"Forbidden"}`
	check("public, then refused for another reason", 11, false, true)
	status = 500
	check("public, then failing", 12, false, true)

	// The answer about one app says nothing about another, by ID or slug.
	status, body = 200, `{"id":7,"slug":"pullcue-acme"}`
	check("public once more", 13, true, false)
	status, limited = 403, true
	for _, other := range []struct{ name, from, to string }{
		{"another ID", `"id":7`, `"id":9`},
		{"another slug", `"slug":"pullcue-acme"`, `"slug":"pullcue-other"`},
	} {
		reg := strings.Replace(checkRegistration, other.from, other.to, 1)
		if reg == checkRegistration {
			t.Fatalf("the registration has no %s to change", other.name)
		}
		f.handle("GET /app", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, reg) })
		check(other.name+", rate limited", asked+1, false, true)
	}
}

// The check for alerts asks whether the app is public each time, and the
// status page then uses its answer that the app is private. A rate limit
// does not let such an answer stand for the check for alerts, however recent.
func TestCheckForAlertsAsksAgain(t *testing.T) {
	f := checkFake(t, checkRegistration, `[]`, nil)
	asked, status := 0, http.StatusNotFound
	f.handle("GET /apps/pullcue-acme", func(w http.ResponseWriter, _ *http.Request) {
		asked++
		if status == http.StatusForbidden {
			w.Header().Set("X-RateLimit-Remaining", "0")
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, `{"id":7}`)
	})
	a := f.app()
	if c := a.Check(context.Background(), CurrentSpec()); c.Public || c.PublicErr != nil || asked != 1 {
		t.Fatalf("private: %+v, asked %d times", c, asked)
	}
	status = http.StatusOK
	if c := a.CheckForPage(context.Background(), CurrentSpec(), false); c.Public || asked != 1 {
		t.Errorf("the status page did not use the kept answer: %+v, asked %d times", c, asked)
	}
	if c := a.CheckForAlerts(context.Background(), CurrentSpec()); !c.Public || asked != 2 {
		t.Errorf("the check for alerts used the kept answer: %+v, asked %d times", c, asked)
	}
	status = http.StatusNotFound
	a.CheckForAlerts(context.Background(), CurrentSpec())
	status = http.StatusOK
	if c := a.Check(context.Background(), CurrentSpec()); c.Public || asked != 3 {
		t.Errorf("the status page asked again within %v of the check for alerts: %+v, asked %d times", privateFor, c, asked)
	}
	status = http.StatusForbidden
	if c := a.CheckForAlerts(context.Background(), CurrentSpec()); c.Public || c.PublicErr == nil || asked != 4 {
		t.Errorf("rate limited, after a private answer: %+v, asked %d times", c, asked)
	}
}
