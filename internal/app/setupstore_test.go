// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package app

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/config"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/setup"
	"github.com/pullcue/pullcue/internal/store"
)

// setupConfig is the configuration of a PullCue with a setup token and no
// credentials, whose store is storeURL.
func setupConfig(storeURL string) config.Config {
	return config.Config{BaseURL: "https://pullcue.example.com", ListenAddr: "127.0.0.1:0", StatusListenAddr: "127.0.0.1:0",
		StoreURL: storeURL, SetupToken: config.NewSecret(testSetupToken)}
}

// setupSite is a PullCue in setup mode that listens on a port, and a browser
// signed in to it.
type setupSite struct {
	t      *testing.T
	addr   string
	cookie *http.Cookie
	logs   *waitLog
	stop   func() error
}

var listeningRE = regexp.MustCompile(`msg="web server is listening" addr=(\S+)`)

// startSetup starts PullCue with cfg, which has the setup token, and signs
// in. It is stopped with stop, or when the test ends.
func startSetup(t *testing.T, cfg config.Config) *setupSite {
	t.Helper()
	s := &setupSite{t: t, logs: newWaitLog(`msg="web server is listening"`)}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- start(ctx, slog.New(slog.NewTextHandler(s.logs, nil)), "dev", cfg, NewGitHubApp(cfg), NewSlackClient(cfg))
	}()
	s.stop = sync.OnceValue(func() error {
		cancel()
		return <-done
	})
	t.Cleanup(func() { _ = s.stop() })
	select {
	case <-s.logs.seen:
	case err := <-done:
		done <- err
		t.Fatalf("stopped before listening: %v\n%s", err, s.logs)
	case <-time.After(30 * time.Second):
		t.Fatalf("not listening after 30 seconds:\n%s", s.logs)
	}
	s.addr = "http://" + listeningRE.FindStringSubmatch(s.logs.String())[1]
	a := s.send(http.MethodPost, setup.Path+"/signin", url.Values{"token": {testSetupToken}})
	if len(a.cookies) != 1 {
		t.Fatalf("signing in: %d, %d cookies", a.status, len(a.cookies))
	}
	s.cookie = a.cookies[0]
	return s
}

// answer is what PullCue answered a request.
type answer struct {
	status  int
	cookies []*http.Cookie
	body    string
}

// send sends a request as the signed-in browser does. It follows no
// redirect.
func (s *setupSite) send(method, path string, form url.Values) answer {
	s.t.Helper()
	r, err := http.NewRequest(method, s.addr+path, strings.NewReader(form.Encode()))
	if err != nil {
		s.t.Fatal(err)
	}
	if method == http.MethodPost {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", "https://pullcue.example.com")
	}
	if s.cookie != nil {
		r.AddCookie(s.cookie)
	}
	res, err := http.DefaultTransport.RoundTrip(r)
	if err != nil {
		s.t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		s.t.Fatal(err)
	}
	return answer{status: res.StatusCode, cookies: res.Cookies(), body: string(body)}
}

// home returns the setup home, with its entities read back.
func (s *setupSite) home() string {
	s.t.Helper()
	a := s.send(http.MethodGet, setup.Path, nil)
	if a.status != http.StatusOK {
		s.t.Fatalf("the setup home answers %d", a.status)
	}
	return html.UnescapeString(a.body)
}

// A store that cannot be opened leaves setup mode running. The log and the
// setup home say why, and the home opens the store once it can be opened,
// with no restart.
func TestSetupModeStoreCannotBeOpened(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "none")
	path := filepath.Join(dir, "pullcue.db")
	s := startSetup(t, setupConfig("file:"+path))

	_, openErr := store.Open(context.Background(), "file:"+path, store.Options{})
	if openErr == nil {
		t.Fatal("the store can be opened")
	}
	for _, want := range []string{
		fmt.Sprintf(`level=WARN msg="the data store could not be opened, and setup goes on without it" component=store store="the file %s" err=%q`, path, openErr),
		`store_state="not open"`,
	} {
		if !strings.Contains(s.logs.String(), want) {
			t.Errorf("the log lacks %q:\n%s", want, s.logs)
		}
	}
	page := s.home()
	for _, want := range []string{"Cannot be opened", fmt.Sprintf("PullCue could not open its data store, the file %s: %v.", path, openErr)} {
		if !strings.Contains(page, want) {
			t.Errorf("the home lacks %q:\n%s", want, page)
		}
	}

	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	var loads sync.WaitGroup
	for range 4 {
		loads.Go(func() {
			if page := s.home(); !strings.Contains(page, "PullCue opened its data store, the file "+path+", and can write to it.") {
				t.Errorf("the home does not say that the store opened:\n%s", page)
			}
		})
	}
	loads.Wait()
	if n := strings.Count(s.logs.String(), `msg="the data store is open now" component=store store="the file `+path+`"`); n != 1 {
		t.Errorf("the log says %d times that the store opened:\n%s", n, s.logs)
	}
}

// Setup mode has the store open while it runs and closes it when it stops,
// so that the next PullCue can open the file. Drawing its pages writes
// nothing to the store but its format and the setup progress, which has that the
// screen GitHub leads to after installing was reached.
func TestSetupModeClosesStore(t *testing.T) {
	url := "file:" + filepath.Join(t.TempDir(), "pullcue.db")
	s := startSetup(t, setupConfig(url))
	if st, err := store.Open(context.Background(), url, store.Options{}); err == nil {
		_ = st.Close()
		t.Error("the file is not locked while PullCue is in setup mode")
	}
	for _, rt := range routes {
		method, path, _ := strings.Cut(rt.pattern, " ")
		if rt.setup == nil || method != http.MethodGet || strings.Contains(path, "{") {
			continue
		}
		// The returns from GitHub and Slack are refused without a state, and
		// the linking callback is not served in setup mode.
		want := map[string]int{setup.CreatedPath: 400, setup.SlackInstalledPath: 400, githubapp.ConnectPath: 503,
			setup.Path + "/": 303, githubapp.InstalledPath: 303}[path]
		if want == 0 {
			want = http.StatusOK
		}
		if a := s.send(method, path, nil); a.status != want {
			t.Errorf("%s answers %d, want %d", path, a.status, want)
		}
	}
	if err := s.stop(); err != nil {
		t.Errorf("stopped with %v", err)
	}
	st, err := store.Open(context.Background(), url, store.Options{})
	if err != nil {
		t.Fatalf("the store after PullCue stopped: %v", err)
	}
	defer func() { _ = st.Close() }()
	if got := keys(t, st, ""); !slices.Equal(got, []string{"format", "setup/progress"}) {
		t.Errorf("drawing the pages left the records %v", got)
	}
}

// Without the setup token, a store that cannot be opened stops PullCue.
func TestStartStoreCannotBeOpened(t *testing.T) {
	gh, slack, key := standIns(t, http.StatusOK)
	cfg := fullConfig(t)
	cfg.GitHub.PrivateKey = config.NewSecret(key)
	path := filepath.Join(t.TempDir(), "none", "pullcue.db")
	cfg.StoreURL = "file:" + path
	err := start(context.Background(), quietLog(), "dev", cfg, gh, slack)
	if want := "opening the store: opening the store " + path + ": "; err == nil || !strings.HasPrefix(err.Error(), want) {
		t.Errorf("err = %v, want one that begins with %q", err, want)
	}
}

// A request still running after setup mode has stopped does not open the
// store again.
func TestSetupStoreStaysClosed(t *testing.T) {
	s := newSetupStore(setupConfig("mem:"), quietLog())
	if err := s.open(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := s.close(); err != nil {
		t.Fatal(err)
	}
	if err := s.open(context.Background()); err == nil {
		t.Error("the store opened after it was closed for good")
	}
}

// A try that ends after setup mode has stopped closes what it opened.
func TestSetupStoreClosesALateTry(t *testing.T) {
	url := "file:" + filepath.Join(t.TempDir(), "pullcue.db")
	s := newSetupStore(setupConfig(url), quietLog())
	if err := s.close(); err != nil {
		t.Fatal(err)
	}
	try := &storeTry{done: make(chan struct{})}
	s.run(context.Background(), try)
	if try.err == nil {
		t.Error("the try succeeded")
	}
	st, err := store.Open(context.Background(), url, store.Options{})
	if err != nil {
		t.Fatalf("the file is still held: %v", err)
	}
	_ = st.Close()
}

// slowFirestore is a configuration whose store is a Firestore database with
// a credentials file. Its token service says on asked when it is asked for a
// token, and refuses it once answer is closed.
func slowFirestore(t *testing.T) (cfg config.Config, asked chan struct{}, answer func()) {
	t.Helper()
	asked, release := make(chan struct{}, 10), make(chan struct{})
	tokens := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked <- struct{}{}
		<-release
		w.WriteHeader(http.StatusBadRequest)
	}))
	t.Cleanup(tokens.Close)
	answer = sync.OnceFunc(func() { close(release) })
	t.Cleanup(answer)
	t.Setenv(store.EmulatorVariable, "")

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	creds, err := json.Marshal(map[string]string{"type": "service_account", "client_email": "pullcue@example.com", "token_uri": tokens.URL,
		"private_key": string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))})
	if err != nil {
		t.Fatal(err)
	}
	cfg = setupConfig("firestore://example")
	cfg.Firestore.CredentialsFile = filepath.Join(t.TempDir(), "key.json")
	if err := os.WriteFile(cfg.Firestore.CredentialsFile, creds, 0o600); err != nil {
		t.Fatal(err)
	}
	return cfg, asked, answer
}

// Getting a token from Google cannot be interrupted, so a try can outlast
// the page that made it. The start does not wait for it, nor do the pages,
// which share it, and neither does stopping.
func TestSetupStoreDoesNotWaitForASlowTry(t *testing.T) {
	cfg, asked, answer := slowFirestore(t)
	logs := newWaitLog("err=")
	s := newSetupStore(cfg, slog.New(slog.NewTextHandler(logs, nil)))
	if err := s.openAtStart(context.Background(), 50*time.Millisecond); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("at the start, err = %v", err)
	}
	if !strings.Contains(logs.String(), "the data store could not be opened") {
		t.Errorf("the log does not say so:\n%s", logs)
	}
	var loads sync.WaitGroup
	for range 3 {
		loads.Go(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
			defer cancel()
			if err := s.open(ctx); !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("err = %v", err)
			}
		})
	}
	// None of these returns before the answer unless it stops waiting for it.
	loads.Wait()
	if err := s.close(); err != nil {
		t.Error(err)
	}
	<-asked
	select {
	case <-asked:
		t.Error("more than one try was made at once")
	default:
	}
	s.mu.Lock()
	try := s.try
	s.mu.Unlock()
	answer()
	<-try.done
	if try.err == nil {
		t.Error("the refused token opened the store")
	}
}

// A token service that does not answer ends the try, with a reason that says
// so, and the next page tries again.
func TestSetupStoreTokenServiceSilent(t *testing.T) {
	limit := storeTokenTimeout
	storeTokenTimeout = 50 * time.Millisecond
	t.Cleanup(func() { storeTokenTimeout = limit })
	cfg, asked, _ := slowFirestore(t)
	s := newSetupStore(cfg, quietLog())
	for range 2 {
		err := s.openAtStart(context.Background(), time.Minute)
		if err == nil || !strings.Contains(err.Error(), "oauth2:") {
			t.Errorf("err = %v, want the one the token request gave", err)
		}
		<-asked
	}
}

// Stopping PullCue while it opens the store says nothing about the store.
func TestSetupStoreStoppedAtStart(t *testing.T) {
	cfg, _, _ := slowFirestore(t)
	logs := newWaitLog("err=")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s := newSetupStore(cfg, slog.New(slog.NewTextHandler(logs, nil)))
	if err := s.openAtStart(ctx, time.Minute); err == nil {
		t.Error("the store opened")
	}
	if logs.String() != "" {
		t.Errorf("the log has:\n%s", logs)
	}
}
