// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"errors"
	"time"
)

// Observer is told of an operation on a store that has ended: get, put, create,
// delete, list or expired, what came of it and how long it took. The outcome is ok,
// not_found, conflict if the record was there already or had changed, or failed.
type Observer func(operation, outcome string, took time.Duration)

// Observed gives a store that does what s does and reports each operation to
// observe. It is an Expirer if s is one.
func Observed(s Store, observe Observer) Store {
	o := observed{s, observe}
	if e, ok := s.(Expirer); ok {
		return observedExpirer{o, e}
	}
	return o
}

type observed struct {
	Store
	observe Observer
}

type observedExpirer struct {
	observed
	expirer Expirer
}

func (o observed) report(operation string, start time.Time, err error) {
	outcome := "failed"
	switch {
	case err == nil:
		outcome = "ok"
	case errors.Is(err, ErrNotFound):
		outcome = "not_found"
	case errors.Is(err, ErrExists), errors.Is(err, ErrConflict):
		outcome = "conflict"
	}
	o.observe(operation, outcome, time.Since(start))
}

// Get implements Store.
func (o observed) Get(ctx context.Context, key string) (Record, error) {
	start := time.Now()
	r, err := o.Store.Get(ctx, key)
	o.report("get", start, err)
	return r, err
}

// Put implements Store.
func (o observed) Put(ctx context.Context, r Record) (Version, error) {
	start := time.Now()
	v, err := o.Store.Put(ctx, r)
	o.report("put", start, err)
	return v, err
}

// Create implements Store.
func (o observed) Create(ctx context.Context, r Record) (Version, error) {
	start := time.Now()
	v, err := o.Store.Create(ctx, r)
	o.report("create", start, err)
	return v, err
}

// Delete implements Store.
func (o observed) Delete(ctx context.Context, key string) error {
	start := time.Now()
	err := o.Store.Delete(ctx, key)
	o.report("delete", start, err)
	return err
}

// List implements Store.
func (o observed) List(ctx context.Context, prefix string) ([]Record, error) {
	start := time.Now()
	rs, err := o.Store.List(ctx, prefix)
	o.report("list", start, err)
	return rs, err
}

// Expired implements Expirer.
func (o observedExpirer) Expired(ctx context.Context, before time.Time) ([]string, error) {
	start := time.Now()
	keys, err := o.expirer.Expired(ctx, before)
	o.report("expired", start, err)
	return keys, err
}
