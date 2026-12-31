// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"
	"golang.org/x/oauth2"

	"github.com/pullcue/pullcue/internal/postgrestest"
)

// tokenService stands in for Google's token service. It hands out one token
// until it is given another.
type tokenService struct {
	*httptest.Server

	mu      sync.Mutex
	token   string
	seconds int
	scopes  []string
}

func newTokenService(t *testing.T) *tokenService {
	t.Helper()
	s := &tokenService{token: "ya29.first-token", seconds: 3600}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		var claims struct {
			Scope string `json:"scope"`
		}
		if parts := strings.Split(r.FormValue("assertion"), "."); len(parts) == 3 {
			data, _ := base64.RawURLEncoding.DecodeString(parts[1])
			_ = json.Unmarshal(data, &claims)
		}
		s.scopes = append(s.scopes, claims.Scope)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"access_token":%q,"token_type":"Bearer","expires_in":%d}`, s.token, s.seconds)
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *tokenService) set(token string, seconds int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.token, s.seconds = token, seconds
}

func (s *tokenService) requests() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.scopes)
}

// containerCA writes the CA certificate of the container's server to a file.
func containerCA(t *testing.T, db *postgrestest.DB) string {
	t.Helper()
	var text string
	if err := db.Conn.QueryRow(context.Background(), "SELECT pg_read_file('/certs/ca.crt')").Scan(&text); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "ca.crt")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// Each new connection signs in with a token that has more than a minute left,
// and a connection that is open goes on after the token's end.
func TestPostgresGoogleIAM(t *testing.T) {
	noGoogleCredentials(t)
	db := postgrestest.New(t)
	role := newRole(t, db)
	db.Exec(t, "GRANT CREATE ON SCHEMA public TO "+role)
	service := newTokenService(t)
	file, keyPEM := serviceAccountFile(t, service.URL)
	// accept makes the server take a token as the role's password, and no other.
	accept := func(token string) { db.Exec(t, fmt.Sprintf("ALTER ROLE %s PASSWORD '%s'", role, token)) }

	const first, second, third = "ya29.first-token", "ya29.second-token", "ya29.third-token"
	accept(first)
	var log bytes.Buffer
	p, err := openPostgres(context.Background(), db.URL(role, "sslmode=verify-ca&sslrootcert="+containerCA(t, db)), Options{
		PostgresGoogleIAM:             true,
		PostgresGoogleCredentialsFile: file,
		Log:                           slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug})),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.Close() }()
	backend := func() (pid int) {
		t.Helper()
		if _, err := p.Put(context.Background(), Record{Key: "a", Value: json.RawMessage(`1`)}); err != nil {
			t.Fatal(err)
		}
		if err := p.pool.QueryRow(context.Background(), "SELECT pg_backend_pid()").Scan(&pid); err != nil {
			t.Fatal(err)
		}
		return pid
	}
	pid := backend()

	// The kept token has an hour left, so a new connection uses it again.
	service.set(second, 59)
	p.pool.Reset()
	next := backend()
	if next == pid || service.requests() != 1 {
		t.Errorf("%d token requests for two connections, want 1", service.requests())
	}

	// The server refuses the kept token, as Cloud SQL does after a token's end.
	// The open connection is not affected.
	accept(second)
	if got := backend(); got != next {
		t.Error("the open connection was replaced")
	}
	p.pool.Reset()
	_, err = p.Get(context.Background(), "a")
	if err == nil || !strings.Contains(err.Error(), "is not a database user of the instance") || strings.Contains(err.Error(), first) {
		t.Errorf("a login with the old token: %v", err)
	}
	_ = p.Close()

	// The second token has less than a minute left, so the next connection gets
	// the third.
	p, err = openPostgres(context.Background(), db.URL(role, "sslmode=verify-ca&sslrootcert="+containerCA(t, db)), Options{PostgresGoogleIAM: true, PostgresGoogleCredentialsFile: file})
	if err != nil {
		t.Fatal(err)
	}
	pid = backend()
	service.set(third, 3600)
	accept(third)
	if got := backend(); got != pid {
		t.Error("the open connection was replaced")
	}
	p.pool.Reset()
	if got := backend(); got == pid {
		t.Error("the connection was not closed")
	}
	service.mu.Lock()
	defer service.mu.Unlock()
	if want := slices.Repeat([]string{"https://www.googleapis.com/auth/sqlservice.login"}, 3); !slices.Equal(service.scopes, want) {
		t.Errorf("token requests with the scopes %q, want %q", service.scopes, want)
	}
	for _, secret := range []string{first, second, third, strings.Split(keyPEM, "\n")[1]} {
		if strings.Contains(log.String(), secret) {
			t.Error("the log shows a token or the key")
		}
	}
}

// With google-iam nothing is sent anywhere unless the driver checks the server's
// certificate.
func TestPostgresGoogleIAMCertificateRule(t *testing.T) {
	noGoogleCredentials(t)
	ca, _ := newCA(t, time.Now().Add(time.Hour))
	service := newTokenService(t)
	file, _ := serviceAccountFile(t, service.URL)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	var connections atomic.Int32
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			connections.Add(1)
			_ = c.Close()
		}
	}()
	root := "&sslrootcert=" + ca
	for _, tt := range []struct {
		params   string
		accepted bool
	}{
		{"", false}, {root, false},
		{"sslmode=disable", false}, {"sslmode=disable" + root, false},
		{"sslmode=allow", false}, {"sslmode=allow" + root, false},
		{"sslmode=prefer", false}, {"sslmode=prefer" + root, false},
		{"sslmode=require", false}, {"sslmode=require" + root, true},
		{"sslmode=verify-ca", true}, {"sslmode=verify-ca" + root, true},
		{"sslmode=verify-full", true}, {"sslmode=verify-full" + root, true},
		{"sslmode=verify-full&sslrootcert=system", true},
	} {
		tokens, conns := service.requests(), connections.Load()
		_, err := openPostgres(context.Background(), "postgres://u@"+l.Addr().String()+"/db?"+strings.TrimPrefix(tt.params, "&"),
			Options{PostgresGoogleIAM: true, PostgresGoogleCredentialsFile: file})
		if err == nil {
			t.Fatalf("%q: opened", tt.params)
		}
		refused := strings.Contains(err.Error(), "set sslmode=verify-ca or sslmode=verify-full in PULLCUE_STORE_URL")
		asked, connected := service.requests() > tokens, connections.Load() > conns
		if refused == tt.accepted || asked != tt.accepted || connected != tt.accepted {
			t.Errorf("%q: token fetched %t, connected %t, want both %t: %v", tt.params, asked, connected, tt.accepted, err)
		}
	}
}

// One attempt that does not check the certificate is enough for a refusal.
func TestPostgresGoogleIAMFallbacks(t *testing.T) {
	verified, skipped := &tls.Config{ServerName: "db"}, &tls.Config{InsecureSkipVerify: true}
	for _, tt := range []struct {
		first     *tls.Config
		fallbacks []*tls.Config
		want      bool
	}{
		{verified, nil, true},
		{verified, []*tls.Config{verified, verified}, true},
		{verified, []*tls.Config{verified, nil}, false},
		{verified, []*tls.Config{skipped, verified}, false},
		{skipped, []*tls.Config{verified}, false},
		{nil, []*tls.Config{verified}, false},
	} {
		c := &pgx.ConnConfig{Config: pgconn.Config{TLSConfig: tt.first}}
		for _, f := range tt.fallbacks {
			c.Fallbacks = append(c.Fallbacks, &pgconn.FallbackConfig{TLSConfig: f})
		}
		if got := verifiesServer(c); got != tt.want {
			t.Errorf("%+v: %t, want %t", tt, got, tt.want)
		}
	}
}

// A token that does not come has a reason of its own, which shows nothing of the
// answer and nothing of the credentials.
func TestPostgresGoogleTokenFails(t *testing.T) {
	noGoogleCredentials(t)
	ca, _ := newCA(t, time.Now().Add(time.Hour))
	const secret = "hunter2"
	stop := make(chan struct{})
	answer := func(status int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = io.WriteString(w, body)
		}
	}
	for name, tt := range map[string]struct {
		handler http.HandlerFunc
		want    string
	}{
		"refused":      {answer(400, `{"error":"invalid_grant","error_description":"`+secret+`"}`), "answered 400, invalid_grant: check that the credentials are still valid"},
		"unknown code": {answer(401, `{"error":"`+secret+`"}`), "answered 401: check"},
		"forbidden":    {answer(403, `{"error":{"message":"`+secret+`"}}`), "answered 403: if the credentials impersonate a service account, check that they have the role roles/iam.serviceAccountTokenCreator on it, or roles/iam.workloadIdentityUser with workload identity federation"},
		"error page":   {answer(500, secret), "answered 500: check"},
		"not JSON":     {answer(200, secret), "cannot be read"},
		"wrong types":  {answer(200, `{"access_token":["`+secret+`"]}`), "cannot be read"},
		"no token":     {answer(200, `{"id":"`+secret+`"}`), "no token in it"},
		"no answer":    {func(http.ResponseWriter, *http.Request) { <-stop }, "did not answer in time"},
		"hangs up":     {func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }, "ended the connection without an answer"},
		"not there":    {nil, "cannot be reached: dial tcp 127.0.0.1:"},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(tt.handler)
			defer srv.Close()
			if tt.handler == nil {
				srv.Close()
			}
			if name == "no answer" {
				defer close(stop)
			}
			file, keyPEM := serviceAccountFile(t, srv.URL)
			var log bytes.Buffer
			start := time.Now()
			_, err := openPostgres(context.Background(), "postgres://u@127.0.0.1:1/db?sslmode=verify-ca&sslrootcert="+ca, Options{
				PostgresGoogleIAM: true, PostgresGoogleCredentialsFile: file, TokenTimeout: 300 * time.Millisecond,
				Log: slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug})),
			})
			if err == nil || !strings.HasPrefix(err.Error(), "PullCue could not get a Google token to sign in to the Postgres server: ") || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error %v, want %q in it", err, tt.want)
			}
			if took := time.Since(start); took > 5*time.Second {
				t.Errorf("failed after %s", took)
			}
			for _, part := range []string{secret, "assertion", strings.Split(keyPEM, "\n")[1]} {
				if text := fmt.Sprintf("%+v %s", err, log.String()); strings.Contains(text, part) {
					t.Errorf("%q is shown in %s", part, text)
				}
			}
		})
	}
}

// connect_timeout limits the wait for a token too.
func TestPostgresGoogleTokenConnectTimeout(t *testing.T) {
	noGoogleCredentials(t)
	ca, _ := newCA(t, time.Now().Add(time.Hour))
	stop := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-stop }))
	defer srv.Close()
	defer close(stop)
	file, _ := serviceAccountFile(t, srv.URL)
	start := time.Now()
	_, err := openPostgres(context.Background(), "postgres://u@127.0.0.1:1/db?connect_timeout=1&sslmode=verify-ca&sslrootcert="+ca, Options{PostgresGoogleIAM: true, PostgresGoogleCredentialsFile: file})
	if took := time.Since(start); err == nil || !strings.Contains(err.Error(), "Google's token service did not answer in time: check that PullCue can reach it") || took > 4*time.Second {
		t.Errorf("after %s: %v", took, err)
	}
}

// A credentials file that cannot be used is named, with its variable, and nothing
// of it is shown.
func TestPostgresGoogleCredentialsFileRefused(t *testing.T) {
	noGoogleCredentials(t)
	ca, _ := newCA(t, time.Now().Add(time.Hour))
	for name, contents := range map[string]string{
		"missing":         "",
		"not JSON":        "hunter2",
		"unknown type":    `{"type":"hunter2"}`,
		"type a number":   `{"type":7272727}`,
		"key a number":    `{"type":"service_account","private_key":7272727}`,
		"key an object":   `{"type":"service_account","private_key":{"hunter2":"hunter2"}}`,
		"key a list":      `{"type":"service_account","private_key":["hunter2"]}`,
		"key no PEM":      `{"type":"service_account","private_key":"hunter2","token_uri":"http://127.0.0.1:1"}`,
		"no scheme":       `{"type":"authorized_user","client_id":"hunter2","refresh_token":"hunter2","token_uri":"127.0.0.1/hunter2"}`,
		"no key":          `{"type":"service_account","token_uri":"http://127.0.0.1:1"}`,
		"no refresh":      `{"type":"authorized_user","client_id":"hunter2","client_secret":"hunter2"}`,
		"no subject file": `{"type":"external_account","audience":"hunter2","subject_token_type":"urn:ietf:params:oauth:token-type:jwt","token_url":"http://127.0.0.1:1","credential_source":{"file":"/missing/hunter2"}}`,
		"secret a number": `{"type":"authorized_user","client_secret":7272727,"refresh_token":"hunter2"}`,
		"bad source":      `{"type":"external_account","audience":"hunter2","credential_source":{"file":7272727}}`,
	} {
		path := filepath.Join(t.TempDir(), "credentials.json")
		if contents != "" {
			if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		_, err := openPostgres(context.Background(), "postgres://u@127.0.0.1:1/db?sslmode=verify-ca&sslrootcert="+ca, Options{PostgresGoogleIAM: true, PostgresGoogleCredentialsFile: path})
		if err == nil {
			t.Errorf("%s: opened", name)
			continue
		}
		text := fmt.Sprintf("%+v", err)
		if !strings.Contains(text, path) || !strings.Contains(text, "PULLCUE_POSTGRES_GOOGLE_CREDENTIALS_FILE") {
			t.Errorf("%s: %s, want the file and the variable named", name, text)
		}
		if strings.Contains(text, "hunter2") || strings.Contains(text, "7272727") {
			t.Errorf("%s: the contents of the file are shown: %s", name, text)
		}
	}
}

// Without a credentials file the token comes from Google's standard discovery:
// here from a file that GOOGLE_APPLICATION_CREDENTIALS names, and from a stand-in
// for the metadata server of a machine on Google Cloud.
func TestPostgresGoogleDiscovery(t *testing.T) {
	noGoogleCredentials(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	open := func() string {
		_, err := openPostgres(context.Background(), "postgres://u@127.0.0.1:1/db?sslmode=verify-full", Options{PostgresGoogleIAM: true})
		if err == nil {
			t.Fatal("opened")
		}
		return err.Error()
	}
	const got = "the Postgres server 127.0.0.1:1 cannot be reached"

	const unusable = "named by GOOGLE_APPLICATION_CREDENTIALS, cannot be used: check that the file exists and is complete"
	if msg := open(); !strings.Contains(msg, "missing.json, "+unusable) {
		t.Errorf("with a missing file: %s", msg)
	}
	bad := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(bad, []byte(`{"type":"service_account","private_key":"hunter2"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", bad)
	if msg := open(); !strings.Contains(msg, bad+", "+unusable) || strings.Contains(msg, "hunter2") {
		t.Errorf("with a bad key: %s", msg)
	}
	// The google package panics when it is asked for a token with this file.
	client := []byte(`{"installed":{"client_id":"hunter2","client_secret":"hunter2","redirect_uris":["http://localhost"]}}`)
	if err := os.WriteFile(bad, client, 0o600); err != nil {
		t.Fatal(err)
	}
	if msg := open(); !strings.Contains(msg, bad+", "+unusable) || strings.Contains(msg, "hunter2") {
		t.Errorf("with the file of an OAuth client: %s", msg)
	}
	service := newTokenService(t)
	file, _ := serviceAccountFile(t, service.URL)
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", file)
	if msg := open(); !strings.Contains(msg, got) || service.requests() != 1 {
		t.Errorf("with a file: %d token requests, %s", service.requests(), msg)
	}

	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "")
	wellKnown := filepath.Join(home, ".config", "gcloud", "application_default_credentials.json")
	if err := os.MkdirAll(filepath.Dir(wellKnown), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, contents := range [][]byte{[]byte("hunter2"), client} {
		if err := os.WriteFile(wellKnown, contents, 0o600); err != nil {
			t.Fatal(err)
		}
		if msg := open(); !strings.Contains(msg, "the well-known credentials file of gcloud") || strings.Contains(msg, "hunter2") {
			t.Errorf("with gcloud's file as %s: %s", contents, msg)
		}
	}
	if err := os.Remove(wellKnown); err != nil {
		t.Fatal(err)
	}

	status, body := http.StatusOK, ""
	var asked []string
	metadata := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/token") {
			asked = append(asked, r.URL.Query().Get("scopes"))
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	defer metadata.Close()
	t.Setenv("GCE_METADATA_HOST", strings.TrimPrefix(metadata.URL, "http://"))
	const token = `{"access_token":"ya29.hunter2","token_type":"Bearer","expires_in":3600}`
	for _, tt := range []struct {
		status           int
		body, want, omit string
	}{
		{status: 200, body: token, want: got},
		{status: 404, body: "hunter2", want: "the metadata server of the machine has no service account for PullCue"},
		{status: 403, body: "hunter2", want: "the metadata server of the machine answered 403: on GKE, check that the Kubernetes service account of PullCue has the role roles/iam.workloadIdentityUser"},
		{status: 401, body: "hunter2", want: "the metadata server of the machine answered 401", omit: "GKE"},
		{status: 200, body: `{"access_token":"ya29.hunter2","expires_in":0}`, want: "the answer of the metadata server of the machine cannot be read"},
		{status: 200, body: "<html>hunter2</html>", want: "the answer of the metadata server of the machine cannot be read"},
		{status: 200, body: token[:30], want: "the answer of the metadata server of the machine cannot be read"},
	} {
		status, body = tt.status, tt.body
		if msg := open(); !strings.Contains(msg, tt.want) || strings.Contains(msg, "hunter2") || tt.omit != "" && strings.Contains(msg, tt.omit) {
			t.Errorf("with a metadata server that answers %d with %s: %s", tt.status, tt.body, msg)
		}
	}
	if len(asked) != 7 || asked[0] != postgresTokenScope {
		t.Errorf("the metadata server was asked for tokens of %q", asked)
	}

	silent, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = silent.Close() }()
	t.Setenv("GCE_METADATA_HOST", silent.Addr().String())
	_, err = openPostgres(context.Background(), "postgres://u@127.0.0.1:1/db?connect_timeout=1&sslmode=verify-full", Options{PostgresGoogleIAM: true})
	if err == nil || !strings.Contains(err.Error(), "the machine's metadata server, or the token service of the credentials that Google's discovery found, did not answer in time: check that PullCue can reach it") {
		t.Errorf("with a metadata server that does not answer: %v", err)
	}
}

// A token service with a certificate that is not trusted is named.
func TestPostgresGoogleTokenCertificate(t *testing.T) {
	noGoogleCredentials(t)
	srv := httptest.NewUnstartedServer(http.NotFoundHandler())
	srv.Config.ErrorLog = slog.NewLogLogger(slog.DiscardHandler, slog.LevelError)
	srv.StartTLS()
	defer srv.Close()
	file, _ := serviceAccountFile(t, srv.URL)
	_, err := openPostgres(context.Background(), "postgres://u@127.0.0.1:1/db?sslmode=verify-full", Options{PostgresGoogleIAM: true, PostgresGoogleCredentialsFile: file})
	if err == nil || !strings.Contains(err.Error(), "the token service "+srv.Listener.Addr().String()+" has a certificate that was refused: x509: ") {
		t.Errorf("%v", err)
	}
}

// With a proxy that is down or refuses, the proxy is named. Go reads the variables
// of proxies once in each process, and uses none for 127.0.0.1, so the store is
// opened in a process of its own.
func TestPostgresGoogleTokenProxy(t *testing.T) {
	const variable = "PULLCUE_TEST_PROXY_CREDENTIALS"
	if file := os.Getenv(variable); file != "" {
		_, err := openPostgres(context.Background(), "postgres://u@127.0.0.1:1/db?sslmode=verify-full", Options{PostgresGoogleIAM: true, PostgresGoogleCredentialsFile: file})
		fmt.Printf("opened: %v\n", err)
		return
	}
	file, _ := serviceAccountFile(t, "https://token.invalid/token")
	for _, status := range []int{http.StatusForbidden, http.StatusProxyAuthRequired, http.StatusBadGateway, 0} {
		proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }))
		if status == 0 {
			proxy.Close()
		}
		address := strings.TrimPrefix(proxy.URL, "http://")
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestPostgresGoogleTokenProxy$")
		cmd.Env = append(os.Environ(), variable+"="+file, "HTTPS_PROXY=http://user:hunter2@"+address, "NO_PROXY=")
		out, err := cmd.CombinedOutput()
		proxy.Close()
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		text := string(out)
		if !strings.Contains(text, "the token service token.invalid cannot be reached through the proxy that HTTPS_PROXY names: check that the proxy works") ||
			strings.Contains(text, "hunter2") || strings.Contains(text, address) {
			t.Errorf("with a proxy that answers %d: %s", status, text)
		}
	}
}

// While PullCue runs, an operation can give up before the request for a token
// does. The log then says why there is no connection, once in 5 minutes.
func TestPostgresGoogleTokenWarning(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var log bytes.Buffer
		fail := errors.New("a reason")
		tokens := newGoogleTokens(func() (*oauth2.Token, error) {
			// The token is at its end at once, so each call asks for another.
			return &oauth2.Token{AccessToken: "token", Expiry: time.Now()}, fail
		})
		hook := tokenAsPassword(tokens, "somebody", slog.New(slog.NewTextHandler(&log, nil)), "db.example.com")
		c := &pgx.ConnConfig{Config: pgconn.Config{ConnectTimeout: time.Second}}
		if err := hook(t.Context(), c); !errors.Is(err, fail) || log.Len() > 0 {
			t.Errorf("before the first token: error %v, log %s", err, log.String())
		}
		reason := fail
		fail = nil
		if err := hook(t.Context(), c); err != nil || log.Len() > 0 {
			t.Errorf("with a token: error %v, log %s", err, log.String())
		}
		fail = reason
		for _, step := range []struct {
			wait time.Duration
			want int
		}{{0, 1}, {time.Second, 1}, {4 * time.Minute, 1}, {time.Minute, 2}, {time.Second, 2}} {
			time.Sleep(step.wait)
			if err := hook(t.Context(), c); !errors.Is(err, fail) {
				t.Errorf("error %v", err)
			}
			if got := strings.Count(log.String(), "level=WARN"); got != step.want {
				t.Errorf("after another %s: %d warnings, want %d", step.wait, got, step.want)
			}
		}
		if !strings.Contains(log.String(), `server=db.example.com err="a reason"`) {
			t.Errorf("the log has %s", log.String())
		}
	})
}

// The same with a store: the operation's own error does not name Google.
func TestPostgresGoogleTokenHangs(t *testing.T) {
	noGoogleCredentials(t)
	db := postgrestest.New(t)
	role := newRole(t, db)
	db.Exec(t, "GRANT CREATE ON SCHEMA public TO "+role)
	db.Exec(t, fmt.Sprintf("ALTER ROLE %s PASSWORD 'ya29.first-token'", role))
	service := newTokenService(t)
	service.set("ya29.first-token", 30)
	file, _ := serviceAccountFile(t, service.URL)
	warnings := make(chan string, 10)
	p, err := openPostgres(context.Background(), db.URL(role, "sslmode=verify-ca&sslrootcert="+containerCA(t, db)), Options{
		PostgresGoogleIAM: true, PostgresGoogleCredentialsFile: file, TokenTimeout: time.Second,
		Log: slog.New(slog.NewTextHandler(lineWriter(warnings), nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.Close() }()
	p.timeout = 200 * time.Millisecond
	// The service cannot answer while its lock is held.
	service.mu.Lock()
	defer service.mu.Unlock()
	p.pool.Reset()
	if _, err := p.Get(context.Background(), "a"); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("error %v, want the operation's own limit", err)
	}
	select {
	case line := <-warnings:
		if !strings.Contains(line, "level=WARN") || !strings.Contains(line, "could not get a Google token") || !strings.Contains(line, "did not answer in time") {
			t.Errorf("the log has %s", line)
		}
	case <-time.After(5 * time.Second):
		t.Error("nothing is logged")
	}
}

// lineWriter sends what is written to it to a channel.
type lineWriter chan<- string

func (w lineWriter) Write(b []byte) (int, error) {
	w <- string(b)
	return len(b), nil
}

// The pool that is closed while it waits for a token is no failure to log.
func TestPostgresGoogleTokenCanceled(t *testing.T) {
	var log bytes.Buffer
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	tokens := newGoogleTokens(func() (*oauth2.Token, error) {
		return &oauth2.Token{AccessToken: "token", Expiry: time.Now()}, ctx.Err()
	})
	hook := tokenAsPassword(tokens, "somebody", slog.New(slog.NewTextHandler(&log, nil)), "db")
	c := &pgx.ConnConfig{Config: pgconn.Config{ConnectTimeout: time.Second}}
	if err := hook(ctx, c); err != nil {
		t.Fatal(err)
	}
	cancel()
	if err := hook(ctx, c); !errors.Is(err, context.Canceled) || log.Len() > 0 {
		t.Errorf("error %v, log %s", err, log.String())
	}
}

// refusingServer stands in for a Postgres server that asks for the password over
// an encrypted connection, as Cloud SQL does, and refuses it. It gives its
// address and the passwords that it is sent.
func refusingServer(t *testing.T, cert, key, code, message string) (string, <-chan string) {
	t.Helper()
	pair, err := tls.LoadX509KeyPair(cert, key)
	if err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	passwords := make(chan string, 10)
	serve := func(c net.Conn) {
		defer func() { _ = c.Close() }()
		// The first message asks for encryption, and has 8 bytes.
		if _, err := io.ReadFull(c, make([]byte, 8)); err != nil {
			return
		}
		_, _ = c.Write([]byte("S"))
		encrypted := tls.Server(c, &tls.Config{Certificates: []tls.Certificate{pair}})
		b := pgproto3.NewBackend(encrypted, encrypted)
		if _, err := b.ReceiveStartupMessage(); err != nil {
			return
		}
		b.Send(&pgproto3.AuthenticationCleartextPassword{})
		if b.Flush() != nil || b.SetAuthType(pgproto3.AuthTypeCleartextPassword) != nil {
			return
		}
		m, err := b.Receive()
		if err != nil {
			return
		}
		if password, ok := m.(*pgproto3.PasswordMessage); ok {
			passwords <- password.Password
		}
		b.Send(&pgproto3.ErrorResponse{Severity: "FATAL", Code: code, Message: message})
		_ = b.Flush()
	}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go serve(c)
		}
	}()
	return l.Addr().String(), passwords
}

// Cloud SQL has two answers to a login that it refuses, and each has a reason.
// A login with a password keeps the reasons that it has on any server.
func TestPostgresLoginRefused(t *testing.T) {
	noGoogleCredentials(t)
	cert, key := newCA(t, time.Now().Add(time.Hour))
	service := newTokenService(t)
	file, _ := serviceAccountFile(t, service.URL)
	const (
		user     = "pullcue@p.iam"
		password = `password authentication failed for user "` + user + `"`
		iam      = `Cloud SQL IAM service account authentication failed for user "` + user + `"`
		rule     = `pg_hba.conf rejects connection for host "10.0.0.1", user "` + user + `", database "db", no encryption`
	)
	google := Options{PostgresGoogleIAM: true, PostgresGoogleCredentialsFile: file}
	plain := Options{PostgresPassword: "hunter2"}
	for _, tt := range []struct {
		opts          Options
		sent          string
		code, message string
		want          string
	}{
		{google, "ya29.first-token", "28P01", password, "refused the login of " + user + ", because the service account is not a database user of the instance"},
		{google, "ya29.first-token", "28000", iam, "check that the service account has the role roles/cloudsql.instanceUser, that the instance has the flag cloudsql.iam_authentication turned on, and, if PullCue runs on a VM, that the access scopes of the machine include cloud-platform"},
		{google, "ya29.first-token", "28000", rule, "the user " + user + " may not sign in to the database db"},
		{plain, "hunter2", "28P01", password, "refused the password of the user " + user + ": check PULLCUE_POSTGRES_PASSWORD"},
		{plain, "hunter2", "28000", iam, "the user " + user + " may not sign in to the database db"},
	} {
		addr, passwords := refusingServer(t, cert, key, tt.code, tt.message)
		_, err := openPostgres(context.Background(), "postgres://pullcue%40p.iam@"+addr+"/db?sslmode=verify-ca&sslrootcert="+cert, tt.opts)
		if err == nil || !strings.Contains(err.Error(), tt.want) || !strings.Contains(err.Error(), tt.message) {
			t.Errorf("%s with google-iam %t: %v, want %q", tt.code, tt.opts.PostgresGoogleIAM, err, tt.want)
			continue
		}
		if strings.Contains(err.Error(), tt.sent) {
			t.Errorf("the error shows the password: %v", err)
		}
		if got := <-passwords; got != tt.sent {
			t.Errorf("%s: signed in with %q, want %q", tt.code, got, tt.sent)
		}
	}
}
