// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/pullcue/pullcue/internal/config"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/setup"
	"github.com/pullcue/pullcue/internal/store"
)

// storeTokenTimeout limits each request for a Google token in setup mode.
// Without it a try could outlast every page that waits for it, and the page
// could never give the reason. Only a test changes it.
var storeTokenTimeout = 10 * time.Second

// errStopping is why a store is not opened once setup mode has stopped.
var errStopping = errors.New("PullCue is stopping")

// setupStore is the data store in setup mode, which runs without one that
// cannot be opened and tries again later. Only one try is made at a time,
// because a second open of a bbolt file in one process fails.
type setupStore struct {
	cfg config.Config
	log *slog.Logger
	// name and kind are what store.Describe says of the store.
	name string
	kind store.Kind

	mu sync.Mutex
	// st is nil until the store is open, and try is the try to open it that
	// is under way, if one is.
	st     store.Store
	try    *storeTry
	closed bool
	// late is set once the open at startup has failed. A store that opens
	// after that is logged.
	late bool
}

// storeTry is one try to open the store. done is closed once it has ended,
// and err is set before that.
type storeTry struct {
	done chan struct{}
	err  error
}

func newSetupStore(cfg config.Config, log *slog.Logger) *setupStore {
	s := &setupStore{cfg: cfg, log: log}
	s.name, s.kind = store.Describe(cfg.StoreURL)
	return s
}

// openAtStart opens the store when PullCue starts, waiting for at most wait,
// and logs why if it cannot.
func (s *setupStore) openAtStart(ctx context.Context, wait time.Duration) error {
	waitCtx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	err := s.open(waitCtx)
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case err == nil, s.st != nil:
		return nil
	case ctx.Err() != nil:
		// PullCue is being stopped, which says nothing about the store.
		return err
	}
	s.late = true
	s.log.Warn("the data store could not be opened, and setup goes on without it", "store", s.name, "err", err)
	return err
}

// open opens the store unless it is open already, and returns why it could
// not. It waits for the try under way, if there is one, and no longer than
// ctx. A try goes on when ctx ends, because getting a token from Google
// cannot be interrupted, and the store is open if it succeeds.
func (s *setupStore) open(ctx context.Context) error {
	s.mu.Lock()
	switch {
	case s.st != nil:
		s.mu.Unlock()
		return nil
	case s.closed:
		// A request cut off at shutdown can still be running.
		s.mu.Unlock()
		return errStopping
	}
	if s.try == nil {
		s.try = &storeTry{done: make(chan struct{})}
		go s.run(context.WithoutCancel(ctx), s.try)
	}
	try := s.try
	s.mu.Unlock()
	select {
	case <-try.done:
		return try.err
	case <-ctx.Done():
		return fmt.Errorf("it did not open in time: %w", ctx.Err())
	}
}

// progress opens the store unless it is open already, and returns what reads
// and writes the setup progress in it, or why the store could not be opened.
func (s *setupStore) progress(ctx context.Context) (setup.Progress, error) {
	if err := s.open(ctx); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.st == nil {
		return nil, errStopping
	}
	return records.New(s.st), nil
}

// run makes one try to open the store.
func (s *setupStore) run(ctx context.Context, try *storeTry) {
	opts := storeOptions(s.cfg, s.log)
	opts.TokenTimeout = storeTokenTimeout
	st, err := openStore(ctx, s.cfg, opts)
	s.mu.Lock()
	defer s.mu.Unlock()
	defer close(try.done)
	s.try, try.err = nil, err
	switch {
	case err != nil:
	case s.closed:
		try.err = errors.Join(errStopping, st.Close())
	default:
		s.st = st
		if s.late {
			s.log.Info("the data store is open now", "store", s.name)
		}
	}
}

// close closes the store if it is open, and keeps it closed: a try that is
// under way closes what it opens.
func (s *setupStore) close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.st
	s.st, s.closed = nil, true
	if st == nil {
		return nil
	}
	return st.Close()
}
