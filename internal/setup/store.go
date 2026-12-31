// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package setup

import (
	"context"
	"strings"
)

// Store is the data store the configuration names, as the wizard is given
// it.
type Store struct {
	// Name says in words what the configuration names, such as "the file
	// /var/lib/pullcue/pullcue.db". It is empty if the configuration names no
	// kind of store PullCue has.
	Name string
	// InFile is true for the built-in file, whose disk has to outlive
	// PullCue.
	InFile bool
	// InMemory is true for a store that loses its records when PullCue stops.
	InMemory bool
	// Open opens the store, unless it is open already, and returns what reads
	// and writes the setup progress in it, or why it could not. It may be
	// called by several requests at once.
	Open func(context.Context) (Progress, error)
	// Err is why the store could not be opened at startup, and nil if it is
	// open.
	Err error
}

// openStore opens the store if it is not open, and keeps the reason if it
// cannot be. It then reads the setup progress, unless that was done. The
// caller bounds ctx. A try that ctx cut short says nothing about the store,
// so the reason from the last one stands.
func (w *Wizard) openStore(ctx context.Context) {
	if w.d.Store.Open == nil {
		return
	}
	w.mu.Lock()
	open := w.store != nil
	w.mu.Unlock()
	if !open {
		p, err := w.d.Store.Open(ctx)
		if err != nil && ctx.Err() != nil {
			return
		}
		w.mu.Lock()
		// Another page may have seen it open since this one asked.
		if w.store == nil {
			w.store, w.storeErr = p, err
		}
		w.mu.Unlock()
	}
	w.keepProgress(ctx)
}

// storeError is why the store is not open, or nil if it is.
func (w *Wizard) storeError() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.storeErr
}

// storeSection is what the setup home says of the data store.
type storeSection struct {
	Name     string
	InFile   bool
	InMemory bool
	// Reason is why the store could not be opened, or "" if it is open.
	Reason string
	// Fix leads to the install guide's page on what to do about it.
	Fix link
	// Change leads to the one on changing to another store.
	Change link
}

// storeSection returns the home's section on the data store, or nil when the
// wizard was given none.
func (w *Wizard) storeSection() *storeSection {
	if w.d.Store.Open == nil {
		return nil
	}
	s := &storeSection{Name: w.d.Store.Name, InFile: w.d.Store.InFile, InMemory: w.d.Store.InMemory, Fix: howToFixStore, Change: changeStore}
	if err := w.storeError(); err != nil {
		// The page ends the sentence itself.
		s.Reason = strings.TrimSuffix(err.Error(), ".")
	}
	return s
}
