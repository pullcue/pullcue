// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package linking

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/chat/chattest"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/githubapp/githubtest"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/signed"
	"github.com/pullcue/pullcue/internal/store"
)

const testClientSecret = "test-client-secret"

var (
	ctx   = context.Background()
	start = time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	alice = chat.User{Tenant: "T1", ID: "U1"}
	bob   = chat.User{Tenant: "T1", ID: "U2"}
	// The accounts the fake OAuth server gives for each code.
	octocat = githubapp.Account{ID: 101, Login: "octocat", Type: "User"}
	hubot   = githubapp.Account{ID: 102, Login: "hubot", Type: "Bot"}
	second  = githubapp.Account{ID: 103, Login: "octocat-work", Type: "User"}
)

// fakeOAuthServer is GitHub's token endpoint and /user. Each code gives a
// token for one account. It counts how often each token is used.
type fakeOAuthServer struct {
	srv *httptest.Server

	mu   sync.Mutex
	uses map[string]int
}

func newOAuthServer(t *testing.T) *fakeOAuthServer {
	t.Helper()
	accounts := map[string]githubapp.Account{"code-octocat": octocat, "code-hubot": hubot, "code-second": second}
	f := &fakeOAuthServer{uses: map[string]int{}}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /login/oauth/access_token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if _, ok := accounts[r.PostForm.Get("code")]; !ok {
			_, _ = io.WriteString(w, `{"error":"bad_verification_code"}`)
			return
		}
		_, _ = fmt.Fprintf(w, `{"access_token":"tok-%s"}`, r.PostForm.Get("code"))
	})
	mux.HandleFunc("GET /user", func(w http.ResponseWriter, r *http.Request) {
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer tok-")
		a, ok := accounts[token]
		if !ok {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		f.mu.Lock()
		f.uses[token]++
		f.mu.Unlock()
		_, _ = fmt.Fprintf(w, `{"id":%d,"login":%q,"type":%q}`, a.ID, a.Login, a.Type)
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeOAuthServer) tokenUses(code string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.uses[code]
}

// usual are the accounts as they are when none has been renamed.
var usual = githubtest.NewAccounts(map[string]int64{octocat.Login: octocat.ID, hubot.Login: hubot.ID, second.Login: second.ID, "someone": 104})

// fakeGitHub answers the installation calls from maps.
type fakeGitHub struct {
	// accounts are the accounts on GitHub. Nil is usual.
	accounts      *githubtest.Accounts
	installations []githubapp.Installation
	// members are the logins in each organisation.
	members map[string][]string
	repos   map[int64][]githubapp.Repository
	// perms maps "owner/name login" to a permission. Missing is none.
	perms map[string]string
	err   error
	// permErr fails the questions about a repository alone.
	permErr error
	// after is what GitHub has in place of the repositories in repos once an internal
	// one was asked for, if it is not nil.
	after []githubapp.Repository
}

func (g *fakeGitHub) Installations(context.Context) ([]githubapp.Installation, error) {
	return g.installations, g.err
}

func (g *fakeGitHub) people() *githubtest.Accounts {
	if g.accounts == nil {
		return usual
	}
	return g.accounts
}

func (g *fakeGitHub) UserByID(ctx context.Context, inst, id int64) (githubapp.Account, bool, error) {
	return g.people().UserByID(ctx, inst, id)
}

func (g *fakeGitHub) Membership(_ context.Context, _ int64, org, login string) (bool, int64, error) {
	if g.err != nil {
		return false, 0, g.err
	}
	id, err := g.people().ID(login)
	if err != nil || !slices.Contains(g.members[org], login) {
		return false, 0, githubtest.NotFound()
	}
	return true, id, nil
}

func (g *fakeGitHub) TeamMember(context.Context, int64, string, string, string) (bool, error) {
	return false, errors.New("linking asked for a team")
}

func (g *fakeGitHub) Repositories(_ context.Context, inst int64) ([]githubapp.Repository, error) {
	return g.repos[inst], g.err
}

func (g *fakeGitHub) InternalRepository(_ context.Context, inst int64) (githubapp.Repository, bool, error) {
	repos := g.repos[inst]
	if g.after != nil {
		g.repos = map[int64][]githubapp.Repository{inst: g.after}
	}
	for _, r := range repos {
		if r.Visibility == githubapp.VisibilityInternal {
			return r, true, g.err
		}
	}
	return githubapp.Repository{}, false, g.err
}

func (g *fakeGitHub) RepositoryByID(_ context.Context, inst, id int64) (githubapp.Repository, bool, error) {
	for _, r := range g.repos[inst] {
		if r.ID == id {
			return r, true, g.err
		}
	}
	return githubapp.Repository{}, false, g.err
}

func (g *fakeGitHub) Permission(_ context.Context, _ int64, owner, name, login string) (string, int64, error) {
	if err := cmp.Or(g.err, g.permErr); err != nil {
		return "", 0, err
	}
	id, err := g.people().ID(login)
	if err != nil {
		return "", 0, err
	}
	if p, ok := g.perms[owner+"/"+name+" "+login]; ok {
		return p, id, nil
	}
	return githubapp.PermissionNone, id, nil
}

var (
	orgInstall      = githubapp.Installation{ID: 1, Account: githubapp.Account{Login: "acme", Type: "Organization"}}
	otherOrgInstall = githubapp.Installation{ID: 2, Account: githubapp.Account{Login: "globex", Type: "Organization"}}
	personalInstall = githubapp.Installation{ID: 3, Account: githubapp.Account{Login: "jane", Type: "User"}}
)

// The repositories that orgInstall covers in the tests of an enterprise.
var (
	publicRepo   = githubapp.Repository{ID: 11, FullName: "acme/site", Visibility: "public"}
	privateRepo  = githubapp.Repository{ID: 12, FullName: "acme/api", Private: true, Visibility: "private"}
	internalRepo = githubapp.Repository{ID: 13, FullName: "acme/tools", Private: true, Visibility: githubapp.VisibilityInternal}
)

// enterpriseGitHub has one organisation installation, where octocat is no member. It
// covers the repositories given, and octocat can read those in reads.
func enterpriseGitHub(repos []githubapp.Repository, reads ...githubapp.Repository) *fakeGitHub {
	g := &fakeGitHub{
		installations: []githubapp.Installation{orgInstall},
		members:       map[string][]string{"acme": {"someone"}},
		repos:         map[int64][]githubapp.Repository{1: repos},
		perms:         map[string]string{},
	}
	for _, r := range reads {
		g.perms[r.FullName+" octocat"] = githubapp.PermissionRead
	}
	return g
}

// orgGitHub has one organisation installation, where octocat is a member.
func orgGitHub() *fakeGitHub {
	return &fakeGitHub{
		installations: []githubapp.Installation{orgInstall},
		members:       map[string][]string{"acme": {"octocat"}},
	}
}

// testAddress is where the test linker is served.
const testAddress = "https://pullcue.example/github/connect"

type harness struct {
	linker *Linker
	db     *records.DB
	store  *store.Memory
	chat   *chattest.Fake
	oauth  *fakeOAuthServer
	gh     *fakeGitHub
	now    time.Time
	// logged is what the linker logs, from DEBUG up.
	logged *bytes.Buffer
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	h := &harness{
		store: store.NewMemory(),
		chat: &chattest.Fake{
			Names:   map[chat.User]string{alice: "Alice Example", bob: "Bob Example"},
			Handles: map[chat.User]string{alice: "@alice", bob: "@bob"},
		},
		oauth:  newOAuthServer(t),
		gh:     orgGitHub(),
		now:    start,
		logged: &bytes.Buffer{},
	}
	h.db = records.New(h.store)
	signer, err := NewSigner(testClientSecret)
	if err != nil {
		t.Fatal(err)
	}
	h.linker = NewLinker(Deps{
		Records:   h.db,
		OAuth:     githubapp.NewOAuth("client-id", testClientSecret, h.oauth.srv.URL, h.oauth.srv.URL, testAddress),
		Signer:    signer,
		Sender:    h.chat,
		Directory: h.chat,
		GitHub:    h.gh,
		Now:       func() time.Time { return h.now },
		Log:       slog.New(slog.NewTextHandler(h.logged, &slog.HandlerOptions{Level: slog.LevelDebug})),
		Platform:  "Slack",
		GitHubWeb: "https://github.com",
		Address:   testAddress,
	})
	return h
}

// begin starts linking for u and returns the signed state.
func (h *harness) begin(t *testing.T, u chat.User) string {
	t.Helper()
	link, err := h.linker.Begin(u)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := url.Parse(link)
	if err != nil {
		t.Fatal(err)
	}
	return parsed.Query().Get("state")
}

// connect serves a visit with the given query: GitHub's redirect, or the start of
// linking if it has neither a code nor an error.
func (h *harness) connect(q url.Values) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.linker.Connect(w, httptest.NewRequest(http.MethodGet, "/github/connect?"+q.Encode(), nil))
	return w
}

// post serves the confirmation form with the given value.
func (h *harness) post(value string) *httptest.ResponseRecorder {
	form := url.Values{"confirm": {value}}
	r := httptest.NewRequest(http.MethodPost, "/github/connect", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	h.linker.Confirm(w, r)
	return w
}

var confirmField = regexp.MustCompile(`name="confirm" value="([^"]*)"`)

// confirmValue takes the signed value from a confirmation page.
func confirmFrom(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	m := confirmField.FindStringSubmatch(w.Body.String())
	if w.Code != http.StatusOK || m == nil {
		t.Fatalf("confirmation page: %d\n%s", w.Code, w.Body)
	}
	return html.UnescapeString(m[1])
}

// link runs the whole flow for u with code and returns the result page.
func (h *harness) link(t *testing.T, u chat.User, code string) *httptest.ResponseRecorder {
	t.Helper()
	state := h.begin(t, u)
	value := confirmFrom(t, h.connect(url.Values{"code": {code}, "state": {state}}))
	return h.post(value)
}

// keys lists the store's keys under a prefix.
func (h *harness) keys(t *testing.T, prefix string) []string {
	t.Helper()
	recs, err := h.store.List(ctx, prefix)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, r := range recs {
		out = append(out, r.Key)
	}
	return out
}

func (h *harness) wantNothingWritten(t *testing.T) {
	t.Helper()
	if k := h.keys(t, ""); len(k) != 0 {
		t.Errorf("the store holds %v, want nothing", k)
	}
	if c := h.chat.Calls(); len(c) != 0 {
		t.Errorf("sent %v, want nothing", c)
	}
}

func TestBegin(t *testing.T) {
	h := newHarness(t)
	link, err := h.linker.Begin(alice)
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(link)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(link, testAddress+"?") || len(u.Query()) != 1 {
		t.Errorf("link %s", link)
	}
	var st stateValue
	if err := h.linker.signer.Verify(KindState, u.Query().Get("state"), start, &st); err != nil {
		t.Fatal(err)
	}
	if st.User != alice || st.ID == "" || st.Expires != start.Add(Expiry).Unix() {
		t.Errorf("state %+v", st)
	}
	if err := h.linker.signer.Verify(KindState, u.Query().Get("state"), start.Add(Expiry), &st); !errors.Is(err, signed.ErrExpired) {
		t.Errorf("after 10 minutes: %v", err)
	}
	other := h.begin(t, alice)
	var st2 stateValue
	_ = h.linker.signer.Verify(KindState, other, start, &st2)
	if st2.ID == st.ID {
		t.Error("two links share a state ID")
	}
	if _, err := h.linker.Begin(chat.User{}); err == nil {
		t.Error("began linking for no user")
	}
}

// The link from the chat platform opens a page that says what GitHub will ask,
// and leads there with the same state.
func TestStartPage(t *testing.T) {
	for _, tt := range []struct {
		name     string
		readOnly bool
		behalf   string
	}{
		{"read-only", true, "PullCue only has read access, and so cannot perform any actions on your behalf."},
		{"more than reading, or not known", false, "PullCue does not use this."},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			h.linker.ReadOnly = tt.readOnly
			state := h.begin(t, alice)
			w := h.connect(url.Values{"state": {state}})
			body := html.UnescapeString(w.Body.String())
			if w.Code != http.StatusOK {
				t.Fatalf("got %d:\n%s", w.Code, body)
			}
			_, main, _ := strings.Cut(body, "<body>\n")
			want := `<h1>Connect your GitHub account to PullCue</h1>
<p>GitHub will ask you to authorise PullCue. Its page lists three things that authorising allows. This is what each one means for PullCue.</p>
<div class="allows">
<h2>On GitHub: "Authorizing allows this app to"</h2>
<ul>
<li><b>Verify your GitHub identity</b>PullCue reads your account's name and ID, so that it knows which pull requests are yours.</li>
<li><b>Know which resources you can access</b>PullCue looks up what repositories both you and PullCue can open.</li>
<li><b>Act on your behalf</b>` + tt.behalf + `</li>
</ul>
</div>
<p>If GitHub says the page is not found, you may be signed in to the wrong GitHub account, or not be a member of the organisation.</p>
<p class="warning">Close this page unless you ran /pullcue connect or pressed the Connect GitHub button.</p>
<p><a class="button" href="` + h.linker.oauth.AuthorizeURL(state) + `">Continue to GitHub</a></p>
</body>
</html>
`
			if main != want {
				t.Errorf("the page says\n%s\nwant\n%s", main, want)
			}
			if csp := w.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'none'") || strings.Contains(csp, "script") {
				t.Errorf("CSP %q", csp)
			}
			h.wantNothingWritten(t)
			// Opening the page does not use up the link.
			if again := h.connect(url.Values{"state": {state}}); again.Code != http.StatusOK {
				t.Errorf("the second time: %d", again.Code)
			}
		})
	}
}

// A link that has been used says so before GitHub is asked anything.
func TestStartWithAUsedLink(t *testing.T) {
	h := newHarness(t)
	state := h.begin(t, alice)
	h.post(confirmFrom(t, h.connect(url.Values{"code": {"code-octocat"}, "state": {state}})))
	w := h.connect(url.Values{"state": {state}})
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "already used") {
		t.Errorf("got %d:\n%s", w.Code, w.Body)
	}
}

func TestWholeFlow(t *testing.T) {
	h := newHarness(t)
	state := h.begin(t, alice)
	page := h.connect(url.Values{"code": {"code-octocat"}, "state": {state}})
	body := page.Body.String()
	if !strings.Contains(body, "Link your Slack account (@alice) to the GitHub account github.com/octocat?") {
		t.Errorf("confirmation page does not name both identities:\n%s", body)
	}
	for _, header := range []string{"Cache-Control", "Referrer-Policy", "Content-Security-Policy"} {
		if page.Header().Get(header) == "" {
			t.Errorf("no %s header", header)
		}
	}
	if csp := page.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "form-action 'self'") ||
		!strings.Contains(csp, "frame-ancestors 'none'") || strings.Contains(csp, "script") {
		t.Errorf("CSP %q", csp)
	}
	if strings.Contains(body, "<script") || strings.Contains(body, "http") {
		t.Errorf("the page loads or links something outside:\n%s", body)
	}
	if k := h.keys(t, ""); len(k) != 0 {
		t.Errorf("the callback wrote %v", k)
	}

	result := h.post(confirmFrom(t, page))
	if result.Code != http.StatusOK || !strings.Contains(result.Body.String(), "@octocat is linked") {
		t.Fatalf("result %d:\n%s", result.Code, result.Body)
	}
	l, found, err := h.db.Link(ctx, records.GitHubUserID(octocat.ID))
	if err != nil || !found {
		t.Fatalf("link %v %v", found, err)
	}
	if l.Chat != alice || l.GitHubLogin != "octocat" || l.Source != records.SourceSelf || !l.LinkedAt.Equal(start) {
		t.Errorf("link %+v", l)
	}
	links, err := h.db.LinksFor(ctx, alice)
	if err != nil || len(links) != 1 {
		t.Errorf("pointer: %v %v", links, err)
	}
	if got := h.keys(t, "link_states/"); len(got) != 1 {
		t.Errorf("states %v", got)
	}
	dms := h.chat.CallsOf(chattest.OpDM)
	if len(dms) != 1 || dms[0].User != alice {
		t.Fatalf("DMs %v", dms)
	}
	if got := dms[0].Message.PlainText(); got != "Your GitHub account @octocat is now linked to PullCue." {
		t.Errorf("DM %q", got)
	}
	if n := h.oauth.tokenUses("code-octocat"); n != 1 {
		t.Errorf("the token was used %d times", n)
	}
}

func TestCallbackRefusals(t *testing.T) {
	other, err := NewSigner("another secret")
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := other.Sign(KindState, stateValue{User: alice, ID: "x", Expires: start.Add(Expiry).Unix()}, start.Add(Expiry))
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name   string
		query  func(t *testing.T, h *harness) url.Values
		status int
		want   string
	}{
		{"no state", func(*testing.T, *harness) url.Values { return url.Values{"code": {"code-octocat"}} },
			http.StatusBadRequest, "not valid"},
		{"garbage state", func(*testing.T, *harness) url.Values {
			return url.Values{"code": {"code-octocat"}, "state": {"garbage"}}
		},
			http.StatusBadRequest, "not valid"},
		{"state signed with another secret", func(*testing.T, *harness) url.Values { return url.Values{"code": {"code-octocat"}, "state": {foreign}} },
			http.StatusBadRequest, "not valid"},
		{"expired state", func(t *testing.T, h *harness) url.Values {
			s := h.begin(t, alice)
			h.now = h.now.Add(Expiry)
			return url.Values{"code": {"code-octocat"}, "state": {s}}
		}, http.StatusBadRequest, "expired"},
		{"access denied", func(t *testing.T, h *harness) url.Values {
			return url.Values{"error": {"access_denied"}, "state": {h.begin(t, alice)}}
		}, http.StatusBadRequest, "did not authorise"},
		{"failed exchange", func(t *testing.T, h *harness) url.Values {
			return url.Values{"code": {"wrong"}, "state": {h.begin(t, alice)}}
		}, http.StatusBadGateway, "could not confirm"},
		{"start with no state", func(*testing.T, *harness) url.Values { return nil }, http.StatusBadRequest, "not valid"},
		{"start with a garbage state", func(*testing.T, *harness) url.Values { return url.Values{"state": {"garbage"}} },
			http.StatusBadRequest, "not valid"},
		{"start with an expired state", func(t *testing.T, h *harness) url.Values {
			s := h.begin(t, alice)
			h.now = h.now.Add(Expiry)
			return url.Values{"state": {s}}
		}, http.StatusBadRequest, "expired"},
		{"bot account", func(t *testing.T, h *harness) url.Values {
			return url.Values{"code": {"code-hubot"}, "state": {h.begin(t, alice)}}
		}, http.StatusBadRequest, "Bot accounts"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			w := h.connect(tt.query(t, h))
			if w.Code != tt.status || !strings.Contains(w.Body.String(), tt.want) {
				t.Errorf("got %d, want %d with %q:\n%s", w.Code, tt.status, tt.want, w.Body)
			}
			if strings.Contains(w.Body.String(), `name="confirm"`) {
				t.Error("a refusal carries a confirmation form")
			}
			if !strings.Contains(w.Body.String(), "/pullcue connect") {
				t.Error("the page does not say what to do")
			}
			h.wantNothingWritten(t)
		})
	}
}

// What the person did, such as not authorising PullCue, is INFO, and a failure
// of GitHub's is ERROR. A page that the person closed too soon is no failure.
// Each is one line, with the reason.
func TestNotLinkedInTheLog(t *testing.T) {
	for _, tt := range []struct {
		name        string
		query       url.Values
		down, gone  bool // GitHub is down, or the person has closed the page
		level, want string
	}{
		{"access denied", url.Values{"error": {"access_denied"}}, false, false, "INFO", "PullCue was not authorised on GitHub"},
		{"a page reloaded", url.Values{"code": {"used"}}, false, false, "INFO", "GitHub's answer is old or was used already"},
		{"GitHub down", url.Values{"code": {"code-octocat"}}, true, false, "ERROR", "err="},
		{"the page closed", url.Values{"code": {"code-octocat"}}, false, true, "INFO", "the browser went away"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			tt.query.Set("state", h.begin(t, alice))
			h.logged.Reset()
			if tt.down {
				h.oauth.srv.Close()
			}
			reqCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			if tt.gone {
				cancel()
			}
			h.linker.Connect(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/github/connect?"+tt.query.Encode(), nil).WithContext(reqCtx))
			logged := h.logged.String()
			if strings.Count(logged, "\n") != 1 || !strings.Contains(logged, "level="+tt.level+" ") ||
				!strings.Contains(logged, `msg="GitHub account not linked"`) || !strings.Contains(logged, tt.want) {
				t.Errorf("logged:\n%s", logged)
			}
		})
	}
}

func TestCallbackAfterConfirm(t *testing.T) {
	h := newHarness(t)
	state := h.begin(t, alice)
	h.post(confirmFrom(t, h.connect(url.Values{"code": {"code-octocat"}, "state": {state}})))
	w := h.connect(url.Values{"code": {"code-octocat"}, "state": {state}})
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "already used") {
		t.Errorf("reused state: %d\n%s", w.Code, w.Body)
	}
}

func TestConfirmTwice(t *testing.T) {
	h := newHarness(t)
	state := h.begin(t, alice)
	value := confirmFrom(t, h.connect(url.Values{"code": {"code-octocat"}, "state": {state}}))
	if w := h.post(value); w.Code != http.StatusOK {
		t.Fatalf("first confirm %d", w.Code)
	}
	before := h.keys(t, "")
	_ = h.store.Delete(ctx, "links/101")
	w := h.post(value)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "already used") {
		t.Errorf("second confirm %d:\n%s", w.Code, w.Body)
	}
	if _, found, _ := h.db.Link(ctx, 101); found {
		t.Error("the second confirm wrote the link")
	}
	if got := h.keys(t, ""); len(got) != len(before)-1 {
		t.Errorf("keys %v, before %v", got, before)
	}
	if n := len(h.chat.CallsOf(chattest.OpDM)); n != 1 {
		t.Errorf("%d DMs", n)
	}
}

func TestConfirmRefusals(t *testing.T) {
	h := newHarness(t)
	stateA := h.begin(t, alice)
	valueA := confirmFrom(t, h.connect(url.Values{"code": {"code-octocat"}, "state": {stateA}}))
	// A confirmation value for another state: re-signed with B's state ID
	// would need the key, so tampering with the payload is the attack.
	enc, sig, _ := strings.Cut(valueA, ".")
	tampered := enc[:len(enc)-2] + "AA." + sig
	expiredH := newHarness(t)
	expiredValue := confirmFrom(t, expiredH.connect(url.Values{"code": {"code-octocat"}, "state": {expiredH.begin(t, alice)}}))
	expiredH.now = expiredH.now.Add(Expiry)
	tests := []struct {
		name  string
		h     *harness
		value string
		want  string
	}{
		{"empty", h, "", "not valid"},
		{"garbage", h, "garbage", "not valid"},
		{"a state posted as a confirmation", h, stateA, "not valid"},
		{"a changed confirmation", h, tampered, "not valid"},
		{"expired", expiredH, expiredValue, "expired"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := tt.h.post(tt.value)
			if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), tt.want) {
				t.Errorf("got %d:\n%s", w.Code, w.Body)
			}
			tt.h.wantNothingWritten(t)
		})
	}
}

// TestConfirmPostedTwiceAtOnce posts one confirmation value many times at
// once: exactly one links and DMs, and the rest are refused.
func TestConfirmPostedTwiceAtOnce(t *testing.T) {
	h := newHarness(t)
	value := confirmFrom(t, h.connect(url.Values{"code": {"code-octocat"}, "state": {h.begin(t, alice)}}))
	const n = 20
	codes := make([]int, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() { codes[i] = h.post(value).Code })
	}
	wg.Wait()
	ok, refused := 0, 0
	for _, c := range codes {
		switch c {
		case http.StatusOK:
			ok++
		case http.StatusBadRequest:
			refused++
		}
	}
	if ok != 1 || refused != n-1 {
		t.Errorf("%d linked and %d refused, want 1 and %d: %v", ok, refused, n-1, codes)
	}
	if got := len(h.chat.CallsOf(chattest.OpDM)); got != 1 {
		t.Errorf("%d DMs, want 1", got)
	}
}

// ctxGitHub fails every call whose context has ended, as a real client would.
type ctxGitHub struct{ *fakeGitHub }

func (g ctxGitHub) Installations(ctx context.Context) ([]githubapp.Installation, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return g.fakeGitHub.Installations(ctx)
}

// TestConfirmFinishesWhenTheBrowserLeaves checks that once the state is
// claimed, the wrong-account check and the DM still run if the browser's
// request is cancelled.
func TestConfirmFinishesWhenTheBrowserLeaves(t *testing.T) {
	h := newHarness(t)
	h.linker.github = ctxGitHub{&fakeGitHub{installations: []githubapp.Installation{orgInstall}}}
	value := confirmFrom(t, h.connect(url.Values{"code": {"code-octocat"}, "state": {h.begin(t, alice)}}))
	gone, cancel := context.WithCancel(ctx)
	cancel()
	form := url.Values{"confirm": {value}}
	r := httptest.NewRequestWithContext(gone, http.MethodPost, "/github/connect", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	h.linker.Confirm(httptest.NewRecorder(), r)
	if _, found, _ := h.db.Link(ctx, 101); !found {
		t.Fatal("no link")
	}
	dms := h.chat.CallsOf(chattest.OpDM)
	if len(dms) != 1 {
		t.Fatalf("%d DMs, want 1", len(dms))
	}
	if !strings.Contains(dms[0].Message.PlainText(), "is not in any GitHub organisation") {
		t.Errorf("the wrong-account check did not run: %q", dms[0].Message.PlainText())
	}
}

// TestConfirmationForAnotherState checks that confirming one state's value
// claims that state only, so another state's link still works once.
func TestConfirmationForAnotherState(t *testing.T) {
	h := newHarness(t)
	stateA := h.begin(t, alice)
	stateB := h.begin(t, alice)
	valueA := confirmFrom(t, h.connect(url.Values{"code": {"code-octocat"}, "state": {stateA}}))
	valueB := confirmFrom(t, h.connect(url.Values{"code": {"code-octocat"}, "state": {stateB}}))
	if w := h.post(valueA); w.Code != http.StatusOK {
		t.Fatalf("A: %d", w.Code)
	}
	if w := h.post(valueA); w.Code != http.StatusBadRequest {
		t.Errorf("A again: %d", w.Code)
	}
	if w := h.connect(url.Values{"code": {"code-octocat"}, "state": {stateA}}); w.Code != http.StatusBadRequest {
		t.Errorf("A's state after A was confirmed: %d", w.Code)
	}
	if w := h.post(valueB); w.Code != http.StatusOK {
		t.Errorf("B: %d", w.Code)
	}
}

func TestWrongAccountWarning(t *testing.T) {
	janesRepo := githubapp.Repository{ID: 9, FullName: "jane/site", Owner: githubapp.Account{Login: "jane", Type: "User"}}
	tests := []struct {
		name string
		gh   *fakeGitHub
		warn bool
	}{
		{"member of the organisation", orgGitHub(), false},
		{"member of the second organisation", &fakeGitHub{
			installations: []githubapp.Installation{orgInstall, otherOrgInstall},
			members:       map[string][]string{"globex": {"octocat"}},
		}, false},
		{"not a member of any organisation", &fakeGitHub{
			installations: []githubapp.Installation{orgInstall},
			members:       map[string][]string{"acme": {"someone"}},
		}, true},
		{"can read a personal account's repository", &fakeGitHub{
			installations: []githubapp.Installation{personalInstall},
			repos:         map[int64][]githubapp.Repository{3: {janesRepo}},
			perms:         map[string]string{"jane/site octocat": githubapp.PermissionRead},
		}, false},
		{"can read no personal account's repository", &fakeGitHub{
			installations: []githubapp.Installation{personalInstall},
			repos:         map[int64][]githubapp.Repository{3: {janesRepo}},
		}, true},
		{"in another organisation of the enterprise", enterpriseGitHub([]githubapp.Repository{publicRepo, internalRepo}, publicRepo, internalRepo), false},
		{"in another organisation, and no internal repository", enterpriseGitHub([]githubapp.Repository{publicRepo, privateRepo}, publicRepo), true},
		{"no installations", &fakeGitHub{}, true},
		{"GitHub cannot be asked", &fakeGitHub{installations: []githubapp.Installation{orgInstall}, err: errors.New("down")}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			h.linker.github = tt.gh
			if w := h.link(t, alice, "code-octocat"); w.Code != http.StatusOK {
				t.Fatalf("result %d", w.Code)
			}
			if _, found, _ := h.db.Link(ctx, 101); !found {
				t.Error("no link")
			}
			dms := h.chat.CallsOf(chattest.OpDM)
			if len(dms) != 1 {
				t.Fatalf("%d DMs", len(dms))
			}
			warned := strings.Contains(dms[0].Message.PlainText(), "is not in any GitHub organisation")
			if warned != tt.warn {
				t.Errorf("warned %v, want %v: %q", warned, tt.warn, dms[0].Message.PlainText())
			}
		})
	}
}

func TestDMFailureKeepsTheLink(t *testing.T) {
	h := newHarness(t)
	h.chat.Fail(chattest.ErrRetryable)
	if w := h.link(t, alice, "code-octocat"); w.Code != http.StatusOK {
		t.Errorf("result %d", w.Code)
	}
	if _, found, _ := h.db.Link(ctx, 101); !found {
		t.Error("no link")
	}
}

func TestTwoAccountsOneUser(t *testing.T) {
	h := newHarness(t)
	h.link(t, alice, "code-octocat")
	h.link(t, alice, "code-second")
	links, err := h.db.LinksFor(ctx, alice)
	if err != nil || len(links) != 2 {
		t.Fatalf("links %v %v", links, err)
	}
}

// dmsTo gives the DMs sent to u, as plain text.
func (h *harness) dmsTo(u chat.User) []string {
	var out []string
	for _, c := range h.chat.CallsOf(chattest.OpDM) {
		if c.User == u {
			out = append(out, c.Message.PlainText())
		}
	}
	return out
}

const movedDM = "GitHub @octocat is now linked to another Slack user. If that was not you, run /pullcue connect."

func TestAccountTakenBySecondUser(t *testing.T) {
	h := newHarness(t)
	h.link(t, alice, "code-octocat")
	if got := h.dmsTo(alice); len(got) != 1 {
		t.Fatalf("alice's DMs after linking %q", got)
	}
	if _, err := h.db.CreatePersonRepo(ctx, records.PersonRepo{Person: 101, Repository: 7, State: records.RepoOn}); err != nil {
		t.Fatal(err)
	}
	if w := h.link(t, bob, "code-octocat"); w.Code != http.StatusOK {
		t.Fatalf("result %d", w.Code)
	}
	l, _, _ := h.db.Link(ctx, 101)
	if l.Chat != bob {
		t.Errorf("link belongs to %v", l.Chat)
	}
	// What octocat has chosen stays with the GitHub account.
	if r, found, err := h.db.PersonRepo(ctx, 101, 7); err != nil || !found || r.State != records.RepoOn {
		t.Errorf("after the move: %+v, %v, %v", r, found, err)
	}
	if got := h.keys(t, "links_by_chat/T1/U1/"); len(got) != 0 {
		t.Errorf("alice's pointer is left: %v", got)
	}
	if links, _ := h.db.LinksFor(ctx, alice); len(links) != 0 {
		t.Errorf("alice still has %v", links)
	}
	got := h.dmsTo(alice)
	if len(got) != 2 || got[1] != movedDM {
		t.Errorf("alice's DMs %q, want the takeover DM once after the first", got)
	}
	for _, text := range got {
		if strings.Contains(text, bob.ID) || strings.Contains(text, "Bob") {
			t.Errorf("a DM to alice names bob: %q", text)
		}
	}
	if got := h.dmsTo(bob); !slices.Equal(got, []string{"Your GitHub account @octocat is now linked to PullCue."}) {
		t.Errorf("bob's DMs %q", got)
	}
}

// TestNoTakeoverDM checks that only a link moving to another chat user tells
// anyone it moved.
func TestNoTakeoverDM(t *testing.T) {
	t.Run("first link", func(t *testing.T) {
		h := newHarness(t)
		h.link(t, alice, "code-octocat")
		if dms := h.chat.CallsOf(chattest.OpDM); len(dms) != 1 || dms[0].User != alice {
			t.Errorf("DMs %v", dms)
		}
	})
	t.Run("the same user links again", func(t *testing.T) {
		h := newHarness(t)
		h.link(t, alice, "code-octocat")
		h.link(t, alice, "code-octocat")
		got := h.dmsTo(alice)
		if len(got) != 2 || slices.Contains(got, movedDM) {
			t.Errorf("alice's DMs %q", got)
		}
		if n := len(h.chat.CallsOf(chattest.OpDM)); n != 2 {
			t.Errorf("%d DMs, want 2", n)
		}
	})
	t.Run("import", func(t *testing.T) {
		h := newHarness(t)
		if _, err := h.linker.Import(ctx, []Pair{{GitHubUserID: 101, GitHubLogin: "octocat", Chat: alice}}); err != nil {
			t.Fatal(err)
		}
		if _, err := h.linker.Import(ctx, []Pair{{GitHubUserID: 101, GitHubLogin: "octocat", Chat: bob}}); err != nil {
			t.Fatal(err)
		}
		if c := h.chat.Calls(); len(c) != 0 {
			t.Errorf("an import moving a link sent %v", c)
		}
		h.link(t, alice, "code-octocat")
		if _, err := h.linker.Import(ctx, []Pair{{GitHubUserID: 101, GitHubLogin: "octocat", Chat: bob}}); err != nil {
			t.Fatal(err)
		}
		if l, _, _ := h.db.Link(ctx, 101); l.Chat != alice {
			t.Errorf("link belongs to %v", l.Chat)
		}
		// Bob held the imported link that alice's own link replaced, so the
		// one takeover DM is his. Import itself sent nothing.
		if got := h.dmsTo(bob); !slices.Equal(got, []string{movedDM}) {
			t.Errorf("bob's DMs %q", got)
		}
		if got := h.dmsTo(alice); len(got) != 1 || got[0] == movedDM {
			t.Errorf("alice's DMs %q", got)
		}
	})
}

// failDMsTo fails every DM to one chat user and passes the rest to the fake.
type failDMsTo struct {
	*chattest.Fake
	user chat.User
}

func (f failDMsTo) DM(ctx context.Context, to chat.User, msg chat.Message) (chat.MessageRef, error) {
	if to == f.user {
		return "", chattest.ErrRetryable
	}
	return f.Fake.DM(ctx, to, msg)
}

func TestTakeoverDMFailureKeepsTheLink(t *testing.T) {
	h := newHarness(t)
	h.link(t, alice, "code-octocat")
	h.linker.sender = failDMsTo{h.chat, alice}
	if w := h.link(t, bob, "code-octocat"); w.Code != http.StatusOK {
		t.Errorf("result %d:\n%s", w.Code, w.Body)
	}
	if l, found, _ := h.db.Link(ctx, 101); !found || l.Chat != bob {
		t.Errorf("link %+v %v, want bob's", l, found)
	}
	if got := h.dmsTo(bob); len(got) != 1 {
		t.Errorf("bob's DMs %q", got)
	}
	if got := h.dmsTo(alice); len(got) != 1 {
		t.Errorf("alice's DMs %q, want only the first link's", got)
	}
}

func TestSelfLinkReplacesImported(t *testing.T) {
	h := newHarness(t)
	if _, err := h.linker.Import(ctx, []Pair{{GitHubUserID: 101, GitHubLogin: "octocat", Chat: bob}}); err != nil {
		t.Fatal(err)
	}
	h.link(t, alice, "code-octocat")
	l, _, _ := h.db.Link(ctx, 101)
	if l.Chat != alice || l.Source != records.SourceSelf {
		t.Errorf("link %+v", l)
	}
}

func TestImport(t *testing.T) {
	h := newHarness(t)
	h.link(t, alice, "code-octocat")
	pairs := []Pair{
		{GitHubUserID: 101, GitHubLogin: "octocat", Chat: bob},
		{GitHubUserID: 200, GitHubLogin: "service", Chat: bob},
	}
	skipped, err := h.linker.Import(ctx, pairs)
	if err != nil {
		t.Fatal(err)
	}
	if len(skipped) != 1 || skipped[0].GitHubUserID != 101 {
		t.Errorf("skipped %v", skipped)
	}
	l, _, _ := h.db.Link(ctx, 101)
	if l.Chat != alice || l.Source != records.SourceSelf {
		t.Errorf("the self-made link was replaced: %+v", l)
	}
	l, found, _ := h.db.Link(ctx, 200)
	if !found || l.Chat != bob || l.Source != records.SourceAdmin || l.GitHubLogin != "service" {
		t.Errorf("imported %+v", l)
	}
	// Importing again replaces a supplied link.
	if _, err := h.linker.Import(ctx, []Pair{{GitHubUserID: 200, GitHubLogin: "service2", Chat: alice}}); err != nil {
		t.Fatal(err)
	}
	if l, _, _ := h.db.Link(ctx, 200); l.Chat != alice || l.GitHubLogin != "service2" {
		t.Errorf("re-imported %+v", l)
	}
}

func TestDisconnect(t *testing.T) {
	h := newHarness(t)
	got, err := h.linker.Disconnect(ctx, alice)
	if err != nil || len(got) != 0 {
		t.Errorf("none: %v %v", got, err)
	}
	h.link(t, alice, "code-octocat")
	h.link(t, bob, "code-second")
	got, err = h.linker.Disconnect(ctx, alice)
	if err != nil || !slices.Equal(got, []string{"octocat"}) {
		t.Errorf("one: %v %v", got, err)
	}
	h.link(t, alice, "code-octocat")
	if _, err := h.linker.Import(ctx, []Pair{{GitHubUserID: 200, GitHubLogin: "service", Chat: alice}}); err != nil {
		t.Fatal(err)
	}
	got, err = h.linker.Disconnect(ctx, alice)
	if err != nil || !slices.Equal(got, []string{"octocat", "service"}) {
		t.Errorf("two: %v %v", got, err)
	}
	if k := h.keys(t, "links_by_chat/T1/U1/"); len(k) != 0 {
		t.Errorf("pointers left %v", k)
	}
	if _, found, _ := h.db.Link(ctx, 103); !found {
		t.Error("bob's link was removed")
	}
}

// choose stores settings for a GitHub user, with one repository that is on and
// one that is not.
func (h *harness) choose(t *testing.T, id records.GitHubUserID) {
	t.Helper()
	if _, err := h.db.CreatePerson(ctx, records.Person{ID: id, Login: "someone"}); err != nil {
		t.Fatal(err)
	}
	for repo, state := range map[records.RepositoryID]records.RepoState{100: records.RepoOn, 200: records.RepoIgnored} {
		if _, err := h.db.CreatePersonRepo(ctx, records.PersonRepo{Person: id, Repository: repo, State: state}); err != nil {
			t.Fatal(err)
		}
	}
}

// chosen says whether everything choose stored for a GitHub user is there,
// and fails if only some of it is.
func (h *harness) chosen(t *testing.T, id records.GitHubUserID) bool {
	t.Helper()
	p := len(h.keys(t, "people/"+id.String()))
	repos := len(h.keys(t, "people_repos/"+id.String()+"/"))
	pointers := 0
	for _, k := range h.keys(t, "repo_people/") {
		if strings.HasSuffix(k, "/"+id.String()) {
			pointers++
		}
	}
	if p+repos+pointers == 0 {
		return false
	}
	if p != 1 || repos != 2 || pointers != 1 {
		t.Errorf("user %d has %d people, %d repositories and %d pointers, want all or none", id, p, repos, pointers)
	}
	return true
}

func TestUserDeactivated(t *testing.T) {
	h := newHarness(t)
	h.link(t, alice, "code-octocat")
	h.link(t, bob, "code-second")
	h.choose(t, 101)
	h.choose(t, 103)
	if n, err := h.linker.UserDeactivated(ctx, alice.ID); n != 1 || err != nil {
		t.Fatalf("removed %d links, %v", n, err)
	}
	if _, found, _ := h.db.Link(ctx, 101); found {
		t.Error("alice's link is left")
	}
	if _, found, _ := h.db.Link(ctx, 103); !found {
		t.Error("bob's link was removed")
	}
	// The settings belong to the GitHub accounts, and wait for a new link.
	if !h.chosen(t, 101) || !h.chosen(t, 103) {
		t.Error("the settings were removed")
	}
}

func TestMemberRemoved(t *testing.T) {
	tests := []struct {
		name string
		gh   *fakeGitHub
		keep bool
	}{
		{"member of another installation's organisation", &fakeGitHub{
			installations: []githubapp.Installation{orgInstall, otherOrgInstall},
			members:       map[string][]string{"globex": {"octocat"}},
		}, true},
		{"member of none", &fakeGitHub{
			installations: []githubapp.Installation{orgInstall, otherOrgInstall},
		}, false},
		{"a personal-account installation exists", &fakeGitHub{
			installations: []githubapp.Installation{orgInstall, personalInstall},
		}, true},
		{"in another organisation of the enterprise, and reads an internal repository",
			enterpriseGitHub([]githubapp.Repository{publicRepo, privateRepo, internalRepo}, publicRepo, internalRepo), true},
		{"in the enterprise, and the internal repository is in the second organisation", &fakeGitHub{
			installations: []githubapp.Installation{orgInstall, otherOrgInstall},
			repos:         map[int64][]githubapp.Repository{1: {privateRepo}, 2: {{ID: 21, FullName: "globex/tools", Visibility: githubapp.VisibilityInternal}}},
			perms:         map[string]string{"globex/tools octocat": githubapp.PermissionRead},
		}, true},
		{"both organisations have an internal repository, and the second one's can be read", &fakeGitHub{
			installations: []githubapp.Installation{orgInstall, otherOrgInstall},
			repos:         map[int64][]githubapp.Repository{1: {internalRepo}, 2: {{ID: 21, FullName: "globex/tools", Visibility: githubapp.VisibilityInternal}}},
			perms:         map[string]string{"globex/tools octocat": githubapp.PermissionRead},
		}, true},
		{"left the enterprise, and reads the public repositories as anyone does",
			enterpriseGitHub([]githubapp.Repository{publicRepo, privateRepo, internalRepo}, publicRepo), false},
		{"reads a public and a private repository, and there is no internal one",
			enterpriseGitHub([]githubapp.Repository{publicRepo, privateRepo}, publicRepo, privateRepo), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			h.link(t, alice, "code-octocat")
			h.choose(t, 101)
			h.choose(t, 103)
			h.linker.github = tt.gh
			if err := h.linker.MemberRemoved(ctx, 101, "octocat"); err != nil {
				t.Fatal(err)
			}
			_, found, _ := h.db.Link(ctx, 101)
			if found != tt.keep {
				t.Errorf("link kept %v, want %v", found, tt.keep)
			}
			if links, _ := h.db.LinksFor(ctx, alice); (len(links) == 1) != tt.keep {
				t.Errorf("pointer: %v", links)
			}
			if got := h.chosen(t, 101); got != tt.keep {
				t.Errorf("settings kept %v, want %v", got, tt.keep)
			}
			if !h.chosen(t, 103) {
				t.Error("another user's settings were removed")
			}
		})
		t.Run(tt.name+", not linked", func(t *testing.T) {
			h := newHarness(t)
			h.choose(t, 101)
			h.linker.github = tt.gh
			if err := h.linker.MemberRemoved(ctx, 101, "octocat"); err != nil {
				t.Fatal(err)
			}
			if got := h.chosen(t, 101); got != tt.keep {
				t.Errorf("settings kept %v, want %v", got, tt.keep)
			}
		})
	}
	t.Run("only a repository is left of the settings", func(t *testing.T) {
		h := newHarness(t)
		h.linker.github = &fakeGitHub{installations: []githubapp.Installation{orgInstall}}
		if _, err := h.db.CreatePersonRepo(ctx, records.PersonRepo{Person: 101, Repository: 100, State: records.RepoOn}); err != nil {
			t.Fatal(err)
		}
		if err := h.linker.MemberRemoved(ctx, 101, "octocat"); err != nil {
			t.Fatal(err)
		}
		if h.chosen(t, 101) {
			t.Error("the repository is left")
		}
	})
	t.Run("neither linked nor with settings", func(t *testing.T) {
		h := newHarness(t)
		h.linker.github = &fakeGitHub{err: errors.New("must not be called")}
		if err := h.linker.MemberRemoved(ctx, 101, "octocat"); err != nil {
			t.Error(err)
		}
	})
	t.Run("GitHub cannot be asked", func(t *testing.T) {
		h := newHarness(t)
		h.link(t, alice, "code-octocat")
		h.choose(t, 101)
		h.linker.github = &fakeGitHub{err: errors.New("down")}
		if err := h.linker.MemberRemoved(ctx, 101, "octocat"); err == nil {
			t.Error("no error")
		}
		if _, found, _ := h.db.Link(ctx, 101); !found || !h.chosen(t, 101) {
			t.Error("the link or the settings were removed")
		}
	})
}

// RemoveUnlessMember goes by the installations it is given, asks for them only if
// something is stored, and says whether it removed anything.
func TestRemoveUnlessMember(t *testing.T) {
	h := newHarness(t)
	h.linker.github = &fakeGitHub{installations: []githubapp.Installation{orgInstall}, members: map[string][]string{"acme": {"octocat"}}}
	// The installations are asked for a second time before anything is removed.
	calls := 0
	given := func(insts ...githubapp.Installation) func(context.Context) ([]githubapp.Installation, error) {
		return func(context.Context) ([]githubapp.Installation, error) { calls++; return insts, nil }
	}
	is := func(removed bool, insts func(context.Context) ([]githubapp.Installation, error), wantCalls int) {
		t.Helper()
		calls = 0
		if got, err := h.linker.RemoveUnlessMember(ctx, 101, "", insts, h.linker.github.InternalRepository); err != nil || got != removed || calls != wantCalls {
			t.Errorf("removed %v, %v, with %d calls; want %v with %d", got, err, calls, removed, wantCalls)
		}
	}
	is(false, given(otherOrgInstall), 0)
	h.link(t, alice, "code-octocat")
	is(false, given(orgInstall, otherOrgInstall), 1)
	failed := errors.New("no answer")
	if _, err := h.linker.RemoveUnlessMember(ctx, 101, "octocat", func(context.Context) ([]githubapp.Installation, error) { return nil, failed }, h.linker.github.InternalRepository); !errors.Is(err, failed) {
		t.Errorf("err = %v", err)
	}
	if _, found, _ := h.db.Link(ctx, 101); !found {
		t.Fatal("the link was removed")
	}
	// What changes or fails between the two keeps the account.
	renamed := otherOrgInstall
	renamed.Account.Login = "globex-new"
	for _, second := range []struct {
		insts []githubapp.Installation
		err   error
		want  error
	}{{[]githubapp.Installation{renamed}, nil, errChanged}, {nil, nil, errChanged}, {nil, failed, failed}} {
		calls = 0
		removed, err := h.linker.RemoveUnlessMember(ctx, 101, "octocat", func(context.Context) ([]githubapp.Installation, error) {
			if calls++; calls == 1 {
				return []githubapp.Installation{otherOrgInstall}, nil
			}
			return second.insts, second.err
		}, h.linker.github.InternalRepository)
		if _, found, _ := h.db.Link(ctx, 101); removed || !found || !errors.Is(err, second.want) {
			t.Errorf("then %v, %v: removed %v, link there %v, %v", second.insts, second.err, removed, found, err)
		}
	}
	is(true, given(otherOrgInstall), 2)
	is(false, given(otherOrgInstall), 0)
	if _, found, _ := h.db.Link(ctx, 101); found {
		t.Error("the link is left")
	}
}

// GitHub's answer about an internal repository that has gone or changed meanwhile is
// the one for someone who cannot read it, so it removes nobody. Nor does an error, or
// a list that lacked an internal repository and has one when it is read again.
func TestMemberRemovedWhileTheInternalRepositoryChanges(t *testing.T) {
	down := errors.New("down")
	private, renamed := internalRepo, internalRepo
	private.Visibility = "private"
	renamed.FullName = "acme/new-tools"
	for name, tt := range map[string]struct {
		before  []githubapp.Repository
		after   []githubapp.Repository
		permErr error
		want    error
	}{
		"added":           {before: []githubapp.Repository{publicRepo}, after: []githubapp.Repository{internalRepo}, want: errRepositoryChanged},
		"deleted":         {after: []githubapp.Repository{publicRepo}, want: errRepositoryChanged},
		"made private":    {after: []githubapp.Repository{private}, want: errRepositoryChanged},
		"renamed":         {after: []githubapp.Repository{renamed}, want: errRepositoryChanged},
		"cannot be asked": {permErr: down, want: down},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.link(t, alice, "code-octocat")
			h.choose(t, 101)
			if tt.before == nil {
				tt.before = []githubapp.Repository{internalRepo}
			}
			gh := enterpriseGitHub(tt.before)
			gh.after, gh.permErr = tt.after, tt.permErr
			h.linker.github = gh
			if err := h.linker.MemberRemoved(ctx, 101, "octocat"); !errors.Is(err, tt.want) {
				t.Errorf("err = %v, want %v", err, tt.want)
			}
			if _, found, _ := h.db.Link(ctx, 101); !found || !h.chosen(t, 101) {
				t.Error("the link or the settings were removed")
			}
		})
	}
}

// Someone has renamed their GitHub account when they leave an organisation, and
// the old login may be someone else's by then.
func TestMemberRemovedAfterARename(t *testing.T) {
	for _, tt := range []struct {
		name string
		// now are the accounts on GitHub.
		now      map[string]int64
		installs []githubapp.Installation
		members  []string
		keep     bool
		login    string
	}{
		{"the old login's new owner is a member", map[string]int64{"octo-new": 101, "octocat": 999}, nil, []string{"octocat"}, false, ""},
		{"still a member under the new login", map[string]int64{"octo-new": 101, "octocat": 999}, nil, []string{"octo-new"}, true, "octo-new"},
		{"still a member, and nobody has the old login", map[string]int64{"octo-new": 101}, nil, []string{"octo-new"}, true, "octo-new"},
		{"GitHub gives no account for the ID", map[string]int64{"octocat": 999}, nil, []string{"octocat"}, false, ""},
		{"no account for the ID, and a personal-account installation", map[string]int64{"octocat": 999}, []githubapp.Installation{orgInstall, personalInstall}, []string{"octocat"}, true, "octocat"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			h.link(t, alice, "code-octocat")
			h.choose(t, 101)
			if tt.installs == nil {
				tt.installs = []githubapp.Installation{orgInstall}
			}
			h.linker.github = &fakeGitHub{accounts: githubtest.NewAccounts(tt.now), installations: tt.installs, members: map[string][]string{"acme": tt.members}}
			if err := h.linker.MemberRemoved(ctx, 101, "octocat"); err != nil {
				t.Fatal(err)
			}
			l, found, _ := h.db.Link(ctx, 101)
			if found != tt.keep || l.GitHubLogin != tt.login {
				t.Errorf("link %+v, found %v", l, found)
			}
			if got := h.chosen(t, 101); got != tt.keep {
				t.Errorf("settings kept %v, want %v", got, tt.keep)
			}
		})
	}
}

func TestRemove(t *testing.T) {
	h := newHarness(t)
	h.link(t, alice, "code-octocat")
	if found, err := h.linker.Remove(ctx, 101); err != nil || !found {
		t.Errorf("remove %v %v", found, err)
	}
	if k := h.keys(t, "links"); len(k) != 0 {
		t.Errorf("left %v", k)
	}
	if found, err := h.linker.Remove(ctx, 101); err != nil || found {
		t.Errorf("remove again %v %v", found, err)
	}
}

// The page names the chat user by their handle, and never by the name they
// show, which they can set to the victim's.
func TestConfirmationPage(t *testing.T) {
	tests := []struct {
		name string
		// shown is the display name the chat user has set.
		shown, handle, web string
		// from and to are the two accounts as the page names them.
		from, to string
	}{
		{"the victim's name", "Bob Smith", "@mallory", "https://github.com", "(@mallory)", "github.com/octocat"},
		{"the victim's GitHub login", "octocat", "@mallory", "https://github.com", "(@mallory)", "github.com/octocat"},
		{"an ID for want of a user name", "Bob Smith", "U0MALLORY", "https://github.com", "(U0MALLORY)", "github.com/octocat"},
		{"GitHub Enterprise Server", "Bob Smith", "@mallory", "https://ghe.example.com:8443", "(@mallory)", "ghe.example.com:8443/octocat"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			h.chat.Names[alice], h.chat.Handles[alice] = tt.shown, tt.handle
			h.linker.githubWeb = tt.web
			w := h.connect(url.Values{"code": {"code-octocat"}, "state": {h.begin(t, alice)}})
			confirmFrom(t, w)
			body := html.UnescapeString(w.Body.String())
			title := "Link your Slack account " + tt.from + " to the GitHub account " + tt.to + "?"
			if !strings.Contains(body, "<title>"+title+" - PullCue</title>") {
				t.Errorf("the title is not %q:\n%s", title, body)
			}
			// All the page says, with the warning before the button.
			_, main, _ := strings.Cut(body, "<body>\n")
			main, form, _ := strings.Cut(main, "<form")
			want := "<h1>" + title + "</h1>\n" +
				"<p>This links your Slack account " + tt.from + " to GitHub account " + tt.to +
				" so PullCue can send you notifications about pull requests and review requests.</p>\n" +
				`<p class="warning">Close this page unless you ran /pullcue connect or pressed the Connect GitHub button.</p>` + "\n"
			if main != want {
				t.Errorf("the page says\n%s\nwant\n%s", main, want)
			}
			if _, after, _ := strings.Cut(form, "</form>\n"); !strings.Contains(form, ">Link accounts</button>") || strings.TrimSpace(after) != "</body>\n</html>" {
				t.Errorf("the page does not end with the button:\n%s", form)
			}
			// The login is on the page as part of the account's address. A
			// display name equal to it must not be there besides.
			if strings.Contains(strings.ReplaceAll(body, tt.to, ""), tt.shown) {
				t.Errorf("the page shows the display name %q:\n%s", tt.shown, body)
			}
		})
	}
}

// When the chat platform cannot say who the user is, there is nothing to ask
// the person about, so there is no form.
func TestCallbackWhenTheChatUserCannotBeRead(t *testing.T) {
	h := newHarness(t)
	h.chat.HandleErr = chattest.ErrRetryable
	w := h.connect(url.Values{"code": {"code-octocat"}, "state": {h.begin(t, alice)}})
	body := w.Body.String()
	if w.Code != http.StatusBadGateway || !strings.Contains(body, "Something went wrong") || !strings.Contains(body, "/pullcue connect") {
		t.Errorf("got %d:\n%s", w.Code, body)
	}
	if strings.Contains(body, `name="confirm"`) || strings.Contains(body, "Alice Example") {
		t.Errorf("the page has a form or the display name:\n%s", body)
	}
	h.wantNothingWritten(t)
}

func TestPageEscapesHandle(t *testing.T) {
	h := newHarness(t)
	h.chat.Handles[alice] = `@<script>alert("x")</script> & Co`
	w := h.connect(url.Values{"code": {"code-octocat"}, "state": {h.begin(t, alice)}})
	body := w.Body.String()
	if strings.Contains(body, "<script>") {
		t.Errorf("the handle is not escaped:\n%s", body)
	}
	if !strings.Contains(body, "&lt;script&gt;") || !strings.Contains(body, "&amp; Co") {
		t.Errorf("the escaped handle is missing:\n%s", body)
	}
}

// failDelete fails the delete of one key, once.
type failDelete struct {
	store.Store
	key string
}

func (f *failDelete) Delete(ctx context.Context, key string) error {
	if key == f.key {
		f.key = ""
		return errors.New("the store is down")
	}
	return f.Store.Delete(ctx, key)
}

// failDeleteOf makes the linker's store fail the next delete of a key.
func (h *harness) failDeleteOf(key string) {
	h.linker.db = records.New(&failDelete{Store: h.store, key: key})
}

// A failure part way is returned, so that GitHub's webhook is redelivered, and
// the next call finishes the job.
func TestMemberRemovedFailsPartWay(t *testing.T) {
	for _, tc := range []struct {
		key string
		// linked says whether the link is left by the failure.
		linked bool
	}{
		{"links/101", true},
		{"people_repos/101/100", false},
		{"people/101", false},
	} {
		t.Run(tc.key, func(t *testing.T) {
			h := newHarness(t)
			h.link(t, alice, "code-octocat")
			h.choose(t, 101)
			h.linker.github = &fakeGitHub{installations: []githubapp.Installation{orgInstall}}
			h.failDeleteOf(tc.key)
			if err := h.linker.MemberRemoved(ctx, 101, "octocat"); err == nil {
				t.Fatal("MemberRemoved = nil, want the store's error")
			}
			if _, found, _ := h.db.Link(ctx, 101); found != tc.linked {
				t.Errorf("the link is there: %v, want %v", found, tc.linked)
			}
			if n := len(h.keys(t, "people")); n == 0 || tc.linked && n != 3 {
				t.Errorf("%d records of the settings are left", n)
			}
			if err := h.linker.MemberRemoved(ctx, 101, "octocat"); err != nil {
				t.Fatal(err)
			}
			if _, found, _ := h.db.Link(ctx, 101); found || h.chosen(t, 101) {
				t.Error("the second call did not finish the job")
			}
		})
	}
}

// A link that cannot be removed does not keep the user's others, and the next call
// removes it.
func TestUserDeactivatedFails(t *testing.T) {
	h := newHarness(t)
	h.link(t, alice, "code-octocat")
	h.link(t, alice, "code-second")
	h.failDeleteOf("links/101")
	if n, err := h.linker.UserDeactivated(ctx, alice.ID); n != 1 || err == nil {
		t.Errorf("UserDeactivated = %d, %v; want one link and the store's error", n, err)
	}
	if n, err := h.linker.UserDeactivated(ctx, alice.ID); n != 1 || err != nil {
		t.Errorf("the second call = %d, %v", n, err)
	}
	if links, err := h.db.Links(ctx); len(links) != 0 || err != nil {
		t.Errorf("links %v, %v", links, err)
	}
}

// Each link goes under the tenant it is stored with, which can be another than that
// of the user's other links.
func TestUserDeactivatedInSeveralTenants(t *testing.T) {
	h := newHarness(t)
	h.link(t, alice, "code-octocat")
	elsewhere := chat.User{Tenant: "E9", ID: alice.ID}
	h.link(t, elsewhere, "code-second")
	if n, err := h.linker.UserDeactivated(ctx, alice.ID); n != 2 || err != nil {
		t.Errorf("UserDeactivated = %d, %v", n, err)
	}
	if left := h.keys(t, "links"); len(left) != 0 {
		t.Errorf("left are %v", left)
	}
}
