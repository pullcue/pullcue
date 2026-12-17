// Package app wires Pull Cue together and runs it.
package app

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/pullcue/pullcue/internal/config"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/status"
	"github.com/pullcue/pullcue/internal/store"
)

// shutdownWait is how long a shutdown waits for requests in flight.
const shutdownWait = 30 * time.Second

// App is every object Pull Cue is built from.
type App struct {
	Config   config.Config
	Store    store.Store
	Webhooks *githubapp.Webhooks
	// Handler serves every HTTP path.
	Handler http.Handler
}

// Build constructs every object from the configuration. Close releases what
// it opened.
func Build(cfg config.Config, log *slog.Logger) (*App, error) {
	st, err := store.Open(cfg.StoreURL)
	if err != nil {
		return nil, fmt.Errorf("opening the store: %w", err)
	}
	a := &App{
		Config:   cfg,
		Store:    st,
		Webhooks: githubapp.NewWebhooks(cfg.GitHub.WebhookSecret.Reveal(), handleEvent(log), log),
	}
	mux := http.NewServeMux()
	mux.Handle("/github/webhook", a.Webhooks)
	mux.HandleFunc("GET /healthz", status.Healthz)
	a.Handler = mux
	return a, nil
}

// Close releases what Build opened.
func (a *App) Close() error { return a.Store.Close() }

// handleEvent receives every verified webhook. For now it notes a ping and
// handles nothing else.
func handleEvent(log *slog.Logger) githubapp.HandlerFunc {
	return func(_ context.Context, d githubapp.Delivery) error {
		if d.Event == "ping" {
			log.Info("GitHub ping received", "delivery", d.GUID)
		}
		return nil
	}
}

// Run loads the configuration from configDir and environ and runs Pull Cue
// until ctx is done or something fails.
func Run(ctx context.Context, log *slog.Logger, configDir string, environ []string) (err error) {
	cfg, warnings, err := config.Load(configDir, environ)
	if err != nil {
		return fmt.Errorf("loading the configuration: %w", err)
	}
	for _, w := range warnings {
		log.Warn(w)
	}
	// The setup wizard is not built, so every credential must be set.
	if missing := cfg.Missing(); len(missing) > 0 {
		return fmt.Errorf("these variables must be set: %s", strings.Join(missing, ", "))
	}
	log.Info("configuration loaded", "base_url", cfg.BaseURL)

	a, err := Build(cfg, log)
	if err != nil {
		return err
	}
	defer func() {
		if cerr := a.Close(); cerr != nil {
			err = errors.Join(err, fmt.Errorf("closing the store: %w", cerr))
		}
	}()

	ln, err := net.Listen("tcp", cfg.ListenAddr)
	if err != nil {
		return fmt.Errorf("listening: %w", err)
	}
	srv := newServer(a.Handler, cfg.TLS.Reveal(), log)
	log.Info("listening", "addr", ln.Addr().String(), "tls", srv.TLSConfig != nil)
	return serve(ctx, log, srv, ln, shutdownWait)
}

// newServer returns a server for h, with HTTPS if cert is not nil. Its write
// timeout lets a webhook's handler run to its own limit.
func newServer(h http.Handler, cert *tls.Certificate, log *slog.Logger) *http.Server {
	srv := &http.Server{
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       time.Minute,
		WriteTimeout:      githubapp.HandlerTimeout + 30*time.Second,
		IdleTimeout:       2 * time.Minute,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}
	if cert != nil {
		srv.TLSConfig = &tls.Config{Certificates: []tls.Certificate{*cert}, MinVersion: tls.VersionTLS12}
	}
	return srv
}

// serve runs srv on ln until ctx is done, then stops accepting requests and
// waits up to wait for those in flight.
func serve(ctx context.Context, log *slog.Logger, srv *http.Server, ln net.Listener, wait time.Duration) error {
	errc := make(chan error, 1)
	go func() {
		if srv.TLSConfig != nil {
			errc <- srv.ServeTLS(ln, "", "")
		} else {
			errc <- srv.Serve(ln)
		}
	}()
	select {
	case err := <-errc:
		return fmt.Errorf("serving HTTP: %w", err)
	case <-ctx.Done():
	}

	log.Info("shutting down", "wait", wait)
	sctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	if err := srv.Shutdown(sctx); err != nil {
		log.Warn("requests still running at shutdown were cut off", "err", err)
		_ = srv.Close()
	}
	if err := <-errc; !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("serving HTTP: %w", err)
	}
	log.Info("stopped")
	return nil
}
