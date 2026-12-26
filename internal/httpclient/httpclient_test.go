package httpclient_test

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/httpclient"
	"github.com/pullcue/pullcue/internal/slackapp"
)

// TestMain has the clients trust httptest's certificate, and shortens the
// times. Otherwise they are as PullCue makes them.
func TestMain(m *testing.M) {
	srv := httptest.NewTLSServer(nil)
	httpclient.Transport.TLSClientConfig = srv.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	srv.Close()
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

// The network drops an HTTP/2 connection without closing it. Each of
// PullCue's clients gives the connection up, and a later call gets through on
// a new one.
func TestADeadConnectionIsClosed(t *testing.T) {
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 2 {
			t.Errorf("%s came over %s, want HTTP/2", r.URL.Path, r.Proto)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true,"channel":"D1","ts":"1.2","id":1,"login":"octocat","access_token":"token"}`)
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
	}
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
