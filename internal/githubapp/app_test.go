// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package githubapp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const testAppID = 4242

// clock is a settable time source.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// fakeGitHub is a REST API standing in for GitHub. Each handler is given the
// request after the app token or installation token has been checked.
type fakeGitHub struct {
	t      *testing.T
	srv    *httptest.Server
	clock  *clock
	routes map[string]http.HandlerFunc
	// tokens counts the installation tokens handed out, per installation.
	mu     sync.Mutex
	tokens map[string]int
}

func newFake(t *testing.T) *fakeGitHub {
	f := &fakeGitHub{
		t:      t,
		clock:  &clock{t: time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)},
		routes: make(map[string]http.HandlerFunc),
		tokens: make(map[string]int),
	}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	f.handle("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		f.mu.Lock()
		f.tokens[id]++
		n := f.tokens[id]
		f.mu.Unlock()
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprintf(w, `{"token":"ghs_%s_%d","expires_at":%q}`,
			id, n, f.clock.now().Add(time.Hour).Format(time.RFC3339))
	})
	return f
}

func (f *fakeGitHub) handle(pattern string, h http.HandlerFunc) { f.routes[pattern] = h }

func (f *fakeGitHub) app() *App {
	return NewApp(testAppID, key(f.t), f.srv.URL, f.srv.URL+"/graphql", f.clock.now)
}

func (f *fakeGitHub) tokenCount(installation string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.tokens[installation]
}

func (f *fakeGitHub) serve(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Accept") != "application/vnd.github+json" ||
		r.Header.Get("X-GitHub-Api-Version") != apiVersion || r.Header.Get("User-Agent") == "" {
		f.t.Errorf("%s %s: headers %v", r.Method, r.URL.Path, r.Header)
	}
	auth := r.Header.Get("Authorization")
	if token, ok := strings.CutPrefix(auth, "Bearer "); ok {
		_, claims := verifyJWT(f.t, token, &key(f.t).PublicKey)
		if claims["iss"] != float64(testAppID) {
			f.t.Errorf("iss = %v", claims["iss"])
		}
	} else if strings.HasPrefix(r.URL.Path, "/apps/") {
		// With credentials, GitHub refuses the call that finds out
		// whether an app is public, or shows a private app too.
		if auth != "" {
			f.t.Errorf("%s %s: sent with credentials", r.Method, r.URL.Path)
		}
	} else if !strings.HasPrefix(auth, "token ghs_") {
		f.t.Errorf("%s %s: Authorization %q", r.Method, r.URL.Path, auth)
	}
	mux := http.NewServeMux()
	for pattern, h := range f.routes {
		mux.HandleFunc(pattern, h)
	}
	mux.ServeHTTP(w, r)
}

func TestRegistration(t *testing.T) {
	f := newFake(t)
	f.handle("GET /app", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"id":1,"slug":"pullcue","name":"PullCue","owner":{"login":"pullcue","type":"Organization"},
			"permissions":{"checks":"read","metadata":"read"},"events":["check_run","status"],"unknown":true}`)
	})
	reg, err := f.app().Registration(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if reg.Slug != "pullcue" || reg.Owner.Login != "pullcue" || reg.Owner.Type != "Organization" ||
		reg.Permissions["checks"] != "read" || len(reg.Events) != 2 {
		t.Errorf("registration = %+v", reg)
	}
}

// pages serves items in pages of two, linking each page to the next with a
// Link header built by link.
func pages(f *fakeGitHub, items []string, link func(page int) string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		page := 0
		if p := r.URL.Query().Get("page"); p != "" {
			_, _ = fmt.Sscan(p, &page)
		}
		if c := r.URL.Query().Get("cursor"); c != "" {
			_, _ = fmt.Sscanf(c, "c%d", &page)
		}
		if r.URL.Query().Get("per_page") != "100" {
			f.t.Errorf("per_page = %q", r.URL.Query().Get("per_page"))
		}
		end := min(page*2+2, len(items))
		if end < len(items) {
			w.Header().Set("Link", link(page+1))
		}
		_, _ = io.WriteString(w, "["+strings.Join(items[page*2:end], ",")+"]")
	}
}

func TestInstallationsPaging(t *testing.T) {
	f := newFake(t)
	items := []string{
		`{"id":1,"account":{"login":"a","type":"Organization"}}`,
		`{"id":2,"account":{"login":"b","type":"User"}}`,
		`{"id":3,"account":{"login":"c","type":"Organization"}}`,
	}
	f.handle("GET /app/installations", pages(f, items, func(page int) string {
		return fmt.Sprintf(`<%s/app/installations?per_page=100&page=%d>; rel="next", <%s/app/installations?page=9>; rel="last"`,
			f.srv.URL, page, f.srv.URL)
	}))
	got, err := f.app().Installations(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[0].ID != 1 || got[1].Account.Type != "User" || got[2].Account.Login != "c" {
		t.Errorf("installations = %+v", got)
	}
}

func TestPagingRefusesALinkOutsideTheAPI(t *testing.T) {
	f := newFake(t)
	f.handle("GET /app/installations", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Link", `<https://elsewhere.example/app/installations?page=2>; rel="next"`)
		_, _ = io.WriteString(w, `[{"id":1}]`)
	})
	if _, err := f.app().Installations(context.Background()); err == nil {
		t.Error("no error")
	}
}

func TestDeliveriesPaging(t *testing.T) {
	f := newFake(t)
	items := []string{
		`{"id":30,"guid":"g3","delivered_at":"2026-12-17T11:00:00Z","redelivery":true,"status":"OK","status_code":200,
		  "event":"pull_request","action":"opened","installation_id":7,"repository_id":8,"duration":0.1}`,
		`{"id":20,"guid":"g2","delivered_at":"2026-12-17T10:00:00Z","redelivery":false,"status":"502 ","status_code":502,
		  "event":"check_run","action":"completed","installation_id":7,"repository_id":8}`,
		`{"id":10,"guid":"g1","delivered_at":"2026-12-17T09:00:00Z","redelivery":false,"status":"failed to connect to host","status_code":502,
		  "event":"ping","action":null,"installation_id":null,"repository_id":null}`,
	}
	f.handle("GET /app/hook/deliveries", pages(f, items, func(page int) string {
		return fmt.Sprintf(`<%s/app/hook/deliveries?per_page=100&cursor=c%d>; rel="next"`, f.srv.URL, page)
	}))
	a := f.app()
	first, next, err := a.Deliveries(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(first) != 2 || next != "c1" {
		t.Fatalf("first page: %d attempts, next %q", len(first), next)
	}
	want := Attempt{ID: 30, GUID: "g3", DeliveredAt: time.Date(2026, 12, 17, 11, 0, 0, 0, time.UTC), Redelivery: true,
		Status: "OK", StatusCode: 200, Event: "pull_request", Action: "opened", InstallationID: 7, RepositoryID: 8}
	if !first[0].DeliveredAt.Equal(want.DeliveredAt) {
		t.Errorf("delivered at %v", first[0].DeliveredAt)
	}
	first[0].DeliveredAt = want.DeliveredAt
	if first[0] != want {
		t.Errorf("attempt = %+v\nwant %+v", first[0], want)
	}
	if !first[0].OK() || first[1].OK() {
		t.Error("OK is wrong: only exactly \"OK\" succeeds")
	}

	last, next, err := a.Deliveries(context.Background(), next)
	if err != nil {
		t.Fatal(err)
	}
	if len(last) != 1 || next != "" || last[0].Action != "" || last[0].InstallationID != 0 || last[0].OK() {
		t.Errorf("last page = %+v, next %q", last, next)
	}
}

func TestDeliveryAttemptAndRedeliver(t *testing.T) {
	f := newFake(t)
	f.handle("GET /app/hook/deliveries/{id}", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("id") != "55" {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, `{"id":55,"guid":"g","status":"OK","status_code":200,"event":"ping",
			"request":{"headers":{"X-Github-Event":"ping"},"payload":{"zen":"z"}},
			"response":{"headers":{},"payload":"ok"}}`)
	})
	var redelivered atomic.Int32
	f.handle("POST /app/hook/deliveries/{id}/attempts", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("id") == "55" {
			redelivered.Add(1)
		}
		w.WriteHeader(http.StatusAccepted)
		_, _ = io.WriteString(w, `{}`)
	})
	a := f.app()
	d, err := a.DeliveryAttempt(context.Background(), 55)
	if err != nil {
		t.Fatal(err)
	}
	if d.ID != 55 || d.Event != "ping" || d.Headers["X-Github-Event"] != "ping" || string(d.Payload) != `{"zen":"z"}` {
		t.Errorf("detail = %+v, payload %s", d, d.Payload)
	}
	if _, err := a.DeliveryAttempt(context.Background(), 56); !IsNotFound(err) {
		t.Errorf("unknown attempt: %v", err)
	}
	if err := a.Redeliver(context.Background(), 55); err != nil {
		t.Fatal(err)
	}
	if redelivered.Load() != 1 {
		t.Error("no redelivery asked for")
	}
}

func TestRepositoryInstallation(t *testing.T) {
	f := newFake(t)
	f.handle("GET /repos/{owner}/{name}/installation", func(w http.ResponseWriter, r *http.Request) {
		switch r.PathValue("name") {
		case "sandbox":
			_, _ = io.WriteString(w, `{"id":193,"account":{"login":"pullcue","type":"Organization"}}`)
		case "broken":
			w.WriteHeader(http.StatusInternalServerError)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"Not Found"}`)
		}
	})
	a := f.app()
	inst, ok, err := a.RepositoryInstallation(context.Background(), "pullcue", "sandbox")
	if err != nil || !ok || inst.ID != 193 || inst.Account.Login != "pullcue" {
		t.Errorf("sandbox: %+v, %v, %v", inst, ok, err)
	}
	if _, ok, err := a.RepositoryInstallation(context.Background(), "pullcue", "other"); err != nil || ok {
		t.Errorf("not installed: %v, %v", ok, err)
	}
	if _, _, err := a.RepositoryInstallation(context.Background(), "pullcue", "broken"); err == nil {
		t.Error("a server error gave no error")
	}
}

func TestRepositoryInstallationByID(t *testing.T) {
	f := newFake(t)
	f.handle("GET /repositories/{id}/installation", func(w http.ResponseWriter, r *http.Request) {
		switch r.PathValue("id") {
		case "1499947447":
			_, _ = io.WriteString(w, `{"id":193,"account":{"login":"pullcue","type":"Organization"}}`)
		case "500":
			w.WriteHeader(http.StatusInternalServerError)
		case "200":
			_, _ = io.WriteString(w, `{}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"Not Found"}`)
		}
	})
	a := f.app()
	inst, ok, err := a.RepositoryInstallationByID(context.Background(), 1499947447)
	if err != nil || !ok || inst.ID != 193 || inst.Account.Login != "pullcue" {
		t.Errorf("sandbox: %+v, %v, %v", inst, ok, err)
	}
	if _, ok, err := a.RepositoryInstallationByID(context.Background(), 404); err != nil || ok {
		t.Errorf("not installed: %v, %v", ok, err)
	}
	if _, _, err := a.RepositoryInstallationByID(context.Background(), 500); err == nil {
		t.Error("a server error gave no error")
	}
	if _, ok, err := a.RepositoryInstallationByID(context.Background(), 200); err == nil || ok {
		t.Errorf("an answer that names no installation: %v, %v; want an error", ok, err)
	}
}

func TestErrors(t *testing.T) {
	f := newFake(t)
	f.handle("GET /app", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"message":"API rate limit exceeded","documentation_url":"x"}`)
	})
	_, err := f.app().Registration(context.Background())
	e, ok := errors.AsType[*Error](err)
	if !ok {
		t.Fatalf("error is %T: %v", err, err)
	}
	if e.Status != 403 || e.Message != "API rate limit exceeded" || e.Method != "GET" || e.Path != "/app" {
		t.Errorf("error = %+v", e)
	}
	if IsNotFound(err) || IsUnauthorized(err) {
		t.Error("a rate limit is reported as not found or unauthorised")
	}
	if got, want := err.Error(), "GitHub GET /app: 403 Forbidden: API rate limit exceeded"; got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}
	if !IsNotFound(fmt.Errorf("wrapped: %w", &Error{Status: 404})) {
		t.Error("a wrapped 404 is not found")
	}
	if !IsUnauthorized(&Error{Status: 401}) || IsNotFound(nil) {
		t.Error("IsUnauthorized or IsNotFound is wrong")
	}
}

// installationCall makes a call as an installation, so its token is used.
func installationCall(c *Client) error {
	_, err := c.call(context.Background(), "list_repositories", http.MethodGet, "/installation/repositories", nil, nil)
	return err
}

func TestInstallationTokenFetchedOnceForConcurrentCallers(t *testing.T) {
	f := newFake(t)
	var seen sync.Map
	f.handle("GET /installation/repositories", func(_ http.ResponseWriter, r *http.Request) {
		seen.Store(r.Header.Get("Authorization"), true)
	})
	a := f.app()
	var wg sync.WaitGroup
	for range 50 {
		wg.Go(func() {
			if err := installationCall(a.Client(7)); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if n := f.tokenCount("7"); n != 1 {
		t.Errorf("%d tokens fetched for 50 concurrent callers", n)
	}
	if _, ok := seen.Load("token ghs_7_1"); !ok {
		t.Error("the call did not use the installation's token")
	}

	if err := installationCall(a.Client(8)); err != nil {
		t.Fatal(err)
	}
	if f.tokenCount("8") != 1 || f.tokenCount("7") != 1 {
		t.Error("another installation did not get its own token")
	}
}

// A caller that gives up while another fetches the token says what it was waiting
// for.
func TestInstallationTokenNotWaitedFor(t *testing.T) {
	f := newFake(t)
	a := f.app()
	busy := &cachedToken{sem: make(chan struct{}, 1)}
	busy.sem <- struct{}{}
	a.tokens[7] = busy
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := a.installationToken(ctx, 7)
	if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "waiting for a token for installation 7") {
		t.Errorf("gave %v", err)
	}
}

func TestInstallationTokenRenewedNearExpiry(t *testing.T) {
	f := newFake(t)
	f.handle("GET /installation/repositories", func(http.ResponseWriter, *http.Request) {})
	a := f.app()
	c := a.Client(7)
	if err := installationCall(c); err != nil {
		t.Fatal(err)
	}
	f.clock.advance(54 * time.Minute) // 6 minutes left
	if err := installationCall(c); err != nil {
		t.Fatal(err)
	}
	if n := f.tokenCount("7"); n != 1 {
		t.Errorf("renewed with 6 minutes left: %d fetches", n)
	}
	f.clock.advance(2 * time.Minute) // 4 minutes left
	if err := installationCall(c); err != nil {
		t.Fatal(err)
	}
	if n := f.tokenCount("7"); n != 2 {
		t.Errorf("not renewed with 4 minutes left: %d fetches", n)
	}
}

func TestInstallationTokenRefused(t *testing.T) {
	f := newFake(t)
	f.handle("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})
	c := f.app().Client(9)
	if err := installationCall(c); err == nil || IsNotFound(err) || !strings.Contains(err.Error(), "no token for installation 9: GitHub POST") {
		t.Errorf("err = %v", err)
	}
	// An account is not taken for one that does not exist, or a member for none.
	if _, ok, err := c.UserByID(t.Context(), 1); err == nil || ok {
		t.Errorf("UserByID = %v, %v, want an error", ok, err)
	}
	p := NewPeople(membersOnly{c}, slog.New(slog.DiscardHandler), nil)
	if member, err := p.IsMember(t.Context(), 9, "acme", Account{ID: 1, Login: "alice"}); err == nil {
		t.Errorf("IsMember = %v with no error", member)
	}
}

// membersOnly makes People's calls about members with one client.
type membersOnly struct{ c *Client }

func (m membersOnly) UserByID(ctx context.Context, _, id int64) (Account, bool, error) {
	return m.c.UserByID(ctx, id)
}

func (m membersOnly) Membership(ctx context.Context, _ int64, org, login string) (bool, int64, error) {
	return m.c.Membership(ctx, org, login)
}

func (m membersOnly) Permission(context.Context, int64, string, string, string) (string, int64, error) {
	return "", 0, errors.New("not asked for")
}

func (m membersOnly) TeamMember(context.Context, int64, string, string, string) (bool, error) {
	return false, errors.New("not asked for")
}

func TestSameInstallations(t *testing.T) {
	at := time.Date(2026, 12, 27, 9, 0, 0, 0, time.UTC)
	acme := Installation{ID: 7, Account: Account{ID: 1, Login: "acme", Type: "Organization"}}
	globex := Installation{ID: 8, Account: Account{ID: 2, Login: "globex", Type: "Organization"}}
	renamed, suspended, again := globex, globex, globex
	renamed.Account.Login = "globex-new"
	suspended.SuspendedAt = at
	again.ID = 9
	for name, tt := range map[string]struct {
		b    []Installation
		want bool
	}{
		"the same":        {[]Installation{acme, globex}, true},
		"another order":   {[]Installation{globex, acme}, true},
		"one gone":        {[]Installation{acme}, false},
		"one renamed":     {[]Installation{acme, renamed}, false},
		"one suspended":   {[]Installation{acme, suspended}, false},
		"installed again": {[]Installation{acme, again}, false},
	} {
		if got := SameInstallations([]Installation{acme, globex}, tt.b); got != tt.want {
			t.Errorf("%s: %v, want %v", name, got, tt.want)
		}
	}
}

func TestNextLink(t *testing.T) {
	tests := []struct{ header, want string }{
		{"", ""},
		{`<https://api.github.com/x?page=2>; rel="next", <https://api.github.com/x?page=5>; rel="last"`, "https://api.github.com/x?page=2"},
		{`<https://api.github.com/x?page=1>; rel="prev", <https://api.github.com/x?page=3>; rel="next"`, "https://api.github.com/x?page=3"},
		{`<https://api.github.com/x?page=5>; rel="last"`, ""},
	}
	for _, tt := range tests {
		h := http.Header{}
		if tt.header != "" {
			h.Set("Link", tt.header)
		}
		if got := nextLink(h); got != tt.want {
			t.Errorf("nextLink(%q) = %q, want %q", tt.header, got, tt.want)
		}
	}
}

func TestUninstall(t *testing.T) {
	f := newFake(t)
	var calls atomic.Int32
	f.handle("DELETE /app/installations/{id}", func(w http.ResponseWriter, r *http.Request) {
		switch r.PathValue("id") {
		case "9":
			calls.Add(1)
			w.WriteHeader(http.StatusNoContent)
		case "10":
			calls.Add(1)
			w.WriteHeader(http.StatusAccepted)
		case "11":
			http.NotFound(w, r)
		default:
			http.Error(w, "boom", http.StatusInternalServerError)
		}
	})
	a := f.app()
	for _, tt := range []struct {
		id      int64
		removed bool
		fails   bool
	}{{9, true, false}, {10, true, false}, {11, false, false}, {12, false, true}} {
		removed, err := a.Uninstall(context.Background(), tt.id)
		if removed != tt.removed || (err != nil) != tt.fails {
			t.Errorf("Uninstall(%d) = %v, %v; want %v, failure %v", tt.id, removed, err, tt.removed, tt.fails)
		}
	}
	if calls.Load() != 2 {
		t.Errorf("%d calls accepted, want 2", calls.Load())
	}
}

func TestUninstallForgetsTheToken(t *testing.T) {
	f := newFake(t)
	f.handle("DELETE /app/installations/{id}", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	a := f.app()
	if _, err := a.installationToken(context.Background(), 9); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Uninstall(context.Background(), 9); err != nil {
		t.Fatal(err)
	}
	if _, err := a.installationToken(context.Background(), 9); err != nil {
		t.Fatal(err)
	}
	if got := f.tokenCount("9"); got != 2 {
		t.Errorf("%d tokens fetched, want 2", got)
	}
}

func TestInstallation(t *testing.T) {
	f := newFake(t)
	f.handle("GET /app/installations/{id}", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("id") == "11" {
			_, _ = io.WriteString(w, `{}`)
			return
		}
		if r.PathValue("id") != "9" {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, `{"id":9,"account":{"id":66,"login":"stranger","type":"User"}}`)
	})
	a := f.app()
	inst, ok, err := a.Installation(context.Background(), 9)
	if err != nil || !ok || inst.ID != 9 || inst.Account.ID != 66 || inst.Account.Login != "stranger" {
		t.Errorf("Installation(9) = %+v, %v, %v", inst, ok, err)
	}
	if _, ok, err := a.Installation(context.Background(), 10); ok || err != nil {
		t.Errorf("Installation(10) = %v, %v; want none and no error", ok, err)
	}
	if _, ok, err := a.Installation(context.Background(), 11); ok || err == nil {
		t.Errorf("Installation(11), whose answer names none = %v, %v; want an error", ok, err)
	}
}

// Installations are removed because of what OneOwner says, so an owner that GitHub
// does not name fully is an error, and never an account.
func TestOneOwner(t *testing.T) {
	org := Account{ID: 1, Login: "acme", Type: "Organization"}
	user := Account{ID: 2, Login: "alice", Type: "User"}
	for name, tt := range map[string]struct {
		owner Account
		one   bool
		bad   bool
	}{
		"an organisation":        {owner: org, one: true},
		"a person":               {owner: user, one: true},
		"an enterprise":          {owner: Account{ID: 3, Slug: "acme-inc"}},
		"an unknown type":        {owner: Account{ID: 3, Login: "acme", Type: "Enterprise"}},
		"nothing":                {},
		"no ID":                  {owner: Account{Login: "acme", Type: "Organization"}, bad: true},
		"no login":               {owner: Account{ID: 1, Type: "Organization"}, bad: true},
		"an account with a slug": {owner: Account{ID: 1, Login: "acme", Slug: "acme-inc", Type: "Organization"}, bad: true},
	} {
		got, one, err := Registration{Owner: tt.owner}.OneOwner()
		if one != tt.one || (err != nil) != tt.bad {
			t.Errorf("%s: %+v, %v, %v", name, got, one, err)
		}
		if one && got != tt.owner {
			t.Errorf("%s: owner %+v, want %+v", name, got, tt.owner)
		}
	}
}

func TestAccountName(t *testing.T) {
	if got := (Account{Login: "acme", Slug: "x"}).Name(); got != "acme" {
		t.Errorf("an account is called %q", got)
	}
	if got := (Account{Slug: "acme-inc"}).Name(); got != "acme-inc" {
		t.Errorf("an enterprise is called %q", got)
	}
}

// Go follows a 301 to a DELETE with a GET. Its answer says nothing of the removal.
func TestUninstallRedirected(t *testing.T) {
	f := newFake(t)
	f.handle("DELETE /app/installations/{id}", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/elsewhere", http.StatusMovedPermanently)
	})
	status := http.StatusOK
	f.handle("GET /elsewhere", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) })
	for _, status = range []int{http.StatusOK, http.StatusNotFound} {
		if removed, err := f.app().Uninstall(context.Background(), 9); removed || err == nil {
			t.Errorf("answered %d: removed %v, err %v", status, removed, err)
		}
	}
}
