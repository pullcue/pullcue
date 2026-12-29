// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package httpclient_test

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/httpclient"
	"github.com/pullcue/pullcue/internal/slackapp"
	"github.com/pullcue/pullcue/internal/store"
)

// firestoreAddr is where a connection to Firestore goes instead.
var firestoreAddr atomic.Value

// TestMain has the clients trust httptest's certificate, sends those that
// call Firestore to firestoreAddr, and shortens the times. Otherwise they are
// as PullCue makes them.
func TestMain(m *testing.M) {
	srv := httptest.NewTLSServer(nil)
	httpclient.Transport.TLSClientConfig = srv.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	httpclient.Transport.TLSClientConfig.ServerName = "example.com" // a name in the certificate
	srv.Close()
	dial := httpclient.Transport.DialContext
	httpclient.Transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if addr == "firestore.googleapis.com:443" {
			addr = firestoreAddr.Load().(string)
		}
		return dial(ctx, network, addr)
	}
	httpclient.Transport.HTTP2.SendPingTimeout = 100 * time.Millisecond
	httpclient.Transport.HTTP2.PingTimeout = 500 * time.Millisecond
	os.Exit(m.Run())
}

// relay passes connections on to the server at addr, and returns its own
// address. Once cut is called, it swallows everything on the connections it
// has, and closes none of them. A connection made later works.
func relay(t *testing.T, addr string) (relayAddr string, cut func()) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var cuts atomic.Int32
	var pipes sync.WaitGroup
	pipe := func(dst, src net.Conn, made int32) {
		defer func() { _ = dst.Close() }()
		buf := make([]byte, 4096)
		for {
			n, err := src.Read(buf)
			if err != nil {
				return
			}
			if cuts.Load() == made {
				_, _ = dst.Write(buf[:n])
			}
		}
	}
	pipes.Go(func() {
		for {
			in, err := ln.Accept()
			if err != nil {
				return
			}
			out, err := net.Dial("tcp", addr)
			if err != nil {
				_ = in.Close()
				continue
			}
			made := cuts.Load()
			pipes.Go(func() { pipe(in, out, made) })
			pipes.Go(func() { pipe(out, in, made) })
		}
	})
	t.Cleanup(func() {
		_ = ln.Close()
		httpclient.Transport.CloseIdleConnections()
		pipes.Wait()
	})
	return ln.Addr().String(), func() { cuts.Add(1) }
}

// credentialsFile writes a Google credentials file with a key made for the
// test, whose tokens come from tokenURL, and returns its path.
func credentialsFile(t *testing.T, key *rsa.PrivateKey, tokenURL string) string {
	t.Helper()
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(map[string]string{
		"type":         "service_account",
		"client_email": "pullcue@p.iam.gserviceaccount.com",
		"private_key":  string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})),
		"token_uri":    tokenURL,
	})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "credentials.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// The network drops an HTTP/2 connection without closing it. Each of
// PullCue's clients gives the connection up, and a later call gets through on
// a new one.
func TestADeadConnectionIsClosed(t *testing.T) {
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 2 {
			t.Errorf("%s came over %s, want HTTP/2", r.URL.Path, r.Proto)
		}
		w.Header().Set("Content-Type", "application/json")
		// One answer has what each client reads. The token is so short-lived
		// that every call to Firestore gets a new one first.
		_, _ = io.WriteString(w, `{"ok":true,"channel":"D1","ts":"1.2","id":1,"login":"octocat",
			"access_token":"token","token_type":"Bearer","expires_in":1,
			"writeResults":[{"updateTime":"2026-12-26T12:00:00.000001Z"}]}`)
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}

	clients := map[string]func(url string) func(context.Context) error{
		"slackapp.Client": func(url string) func(context.Context) error {
			c := slackapp.NewClient("xoxb-test-token", url+"/")
			return func(ctx context.Context) error {
				_, err := c.DM(ctx, chat.User{ID: "U1"}, chat.NewMessage(chat.Line{chat.Text("hello")}))
				return err
			}
		},
		"githubapp.App": func(url string) func(context.Context) error {
			a := githubapp.NewApp(1, key, url, url+"/graphql", time.Now)
			return func(ctx context.Context) error {
				_, err := a.Registration(ctx)
				return err
			}
		},
		"githubapp.Registrar": func(url string) func(context.Context) error {
			r := githubapp.NewRegistrar(url)
			return func(ctx context.Context) error {
				_, _, err := r.Account(ctx, "octocat")
				return err
			}
		},
		"githubapp.OAuth": func(url string) func(context.Context) error {
			o := githubapp.NewOAuth("id", "secret", url, url, url+"/callback")
			return func(ctx context.Context) error {
				_, err := o.Exchange(ctx, "code")
				return err
			}
		},
		"store.Firestore": func(url string) func(context.Context) error {
			firestoreAddr.Store(strings.TrimPrefix(url, "https://"))
			s, err := store.Open(context.Background(), "firestore://p", store.Options{GoogleCredentialsFile: credentialsFile(t, key, url+"/token")})
			if err != nil {
				t.Fatal(err)
			}
			return func(ctx context.Context) error {
				_, err := s.Put(ctx, store.Record{Key: "a", Value: []byte(`{}`)})
				return err
			}
		},
	}
	t.Setenv(store.EmulatorVariable, "")
	for name, client := range clients {
		t.Run(name, func(t *testing.T) {
			addr, cut := relay(t, srv.Listener.Addr().String())
			call := client("https://" + addr)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if err := call(ctx); err != nil {
				t.Fatalf("before the cut: %v", err)
			}
			cut()
			if err := call(ctx); err == nil {
				t.Fatal("a call on the dead connection succeeded")
			}
			if err := call(ctx); err != nil {
				t.Errorf("after the cut: %v", err)
			}
		})
	}
}
