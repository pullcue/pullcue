// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// noGoogleCredentials makes sure that no test finds credentials of the
// machine it runs on.
func noGoogleCredentials(t *testing.T) {
	t.Helper()
	t.Setenv(EmulatorVariable, "")
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", filepath.Join(t.TempDir(), "missing.json"))
}

func TestCredentialsFileRefused(t *testing.T) {
	noGoogleCredentials(t)
	dir := t.TempDir()
	const contents = "not json, and secret-looking-content"
	notJSON := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(notJSON, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	wrongType := filepath.Join(dir, "type.json")
	if err := os.WriteFile(wrongType, []byte(`{"type":"secret-looking-type"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Join(dir, "missing.json"), notJSON, wrongType} {
		_, err := Open(context.Background(), "firestore://p", Options{GoogleCredentialsFile: path})
		if err == nil {
			t.Fatalf("%s: Open succeeded", path)
		}
		msg := err.Error()
		if !strings.Contains(msg, path) || !strings.Contains(msg, credentialsVariable) {
			t.Errorf("%s: %q does not name the file and the variable", path, msg)
		}
		if strings.Contains(msg, "secret-looking") {
			t.Errorf("%s: %q shows the file's contents", path, msg)
		}
	}
}

// The file of an OAuth client is not a credentials file, and Google's discovery
// takes it all the same.
func TestCredentialsClientFileRefused(t *testing.T) {
	noGoogleCredentials(t)
	for _, kind := range []string{"installed", "web"} {
		path := filepath.Join(t.TempDir(), "client_secret.json")
		client := `{"` + kind + `":{"client_id":"id","client_secret":"secret-looking","redirect_uris":["http://localhost"],"auth_uri":"http://127.0.0.1:1","token_uri":"http://127.0.0.1:1"}}`
		if err := os.WriteFile(path, []byte(client), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", path)
		_, err := Open(context.Background(), "firestore://p", Options{})
		if err == nil || !strings.Contains(err.Error(), "found the file of an OAuth client") || strings.Contains(err.Error(), "secret-looking") {
			t.Errorf("%s: %v", kind, err)
		}
	}
}

// fakeGoogle stands in for Google's token endpoint and for Firestore.
type fakeGoogle struct {
	mu         sync.Mutex
	tokenCalls int
	scopes     []string
	auth       []string
}

const fakeToken = "ya29.fake-access-token"

func (g *fakeGoogle) server(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		defer g.mu.Unlock()
		if r.URL.Path == "/token" {
			g.tokenCalls++
			body, _ := io.ReadAll(r.Body)
			form, _ := url.ParseQuery(string(body))
			parts := strings.Split(form.Get("assertion"), ".")
			if len(parts) == 3 {
				claims, _ := base64.RawURLEncoding.DecodeString(parts[1])
				var c struct {
					Scope string `json:"scope"`
				}
				_ = json.Unmarshal(claims, &c)
				g.scopes = append(g.scopes, c.Scope)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access_token":"` + fakeToken + `","token_type":"Bearer","expires_in":3600}`))
			return
		}
		g.auth = append(g.auth, r.Header.Get("Authorization"))
		_, _ = w.Write([]byte(commitBody))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// serviceAccountFile writes a made-up service account file, with a key
// generated here, whose token endpoint is tokenURL. It returns the file's
// path and its private key in PEM.
func serviceAccountFile(t *testing.T, tokenURL string) (string, string) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	keyPEM := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
	data, err := json.Marshal(map[string]string{
		"type":           "service_account",
		"project_id":     "p",
		"private_key_id": "0123456789abcdef",
		"private_key":    keyPEM,
		"client_email":   "pullcue@p.iam.gserviceaccount.com",
		"client_id":      "1234567890",
		"token_uri":      tokenURL,
	})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "sa.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path, keyPEM
}

func TestCredentialsServiceAccount(t *testing.T) {
	noGoogleCredentials(t)
	g := &fakeGoogle{}
	srv := g.server(t)
	path, keyPEM := serviceAccountFile(t, srv.URL+"/token")

	var logs bytes.Buffer
	opts := Options{GoogleCredentialsFile: path, Log: slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))}
	c, err := firestoreClient(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	c.base = srv.URL + "/v1/"
	f := newFirestore(c, "p", "(default)")
	if err := f.check(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Put(context.Background(), Record{Key: "a", Value: json.RawMessage(`1`)}); err != nil {
		t.Fatal(err)
	}

	g.mu.Lock()
	defer g.mu.Unlock()
	if g.tokenCalls != 1 {
		t.Errorf("%d token requests, want 1", g.tokenCalls)
	}
	if len(g.scopes) != 1 || g.scopes[0] != firestoreScope {
		t.Errorf("token scopes %q, want %q", g.scopes, firestoreScope)
	}
	if len(g.auth) != 3 {
		t.Fatalf("%d Firestore requests, want 3", len(g.auth))
	}
	for _, a := range g.auth {
		if a != "Bearer "+fakeToken {
			t.Errorf("Authorization %q", a)
		}
	}
	keyLine := strings.Split(keyPEM, "\n")[1]
	if strings.Contains(logs.String(), fakeToken) || strings.Contains(logs.String(), keyLine) {
		t.Error("the log holds the token or the key")
	}
}

func TestCredentialsUnusedWithEmulator(t *testing.T) {
	noGoogleCredentials(t)
	g := &fakeGoogle{}
	srv := g.server(t)
	path, _ := serviceAccountFile(t, srv.URL+"/token")
	t.Setenv(EmulatorVariable, strings.TrimPrefix(srv.URL, "http://"))
	s, err := Open(context.Background(), "firestore://p", Options{GoogleCredentialsFile: path})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.tokenCalls != 0 {
		t.Errorf("%d token requests with the emulator set", g.tokenCalls)
	}
	for _, a := range g.auth {
		if a != emulatorAuthorization {
			t.Errorf("Authorization %q, want the emulator's", a)
		}
	}
}
