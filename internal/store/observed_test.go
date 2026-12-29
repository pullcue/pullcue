// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"
)

// plain is a store that is no Expirer, and cannot be listed.
type plain struct{ Store }

func (plain) List(context.Context, string) ([]Record, error) { return nil, errors.New("down") }

func TestObserved(t *testing.T) {
	var calls []string
	observe := func(operation, outcome string, _ time.Duration) { calls = append(calls, operation+" "+outcome) }
	ctx := context.Background()
	s := Observed(NewMemory(), observe)
	r := Record{Key: "a", Value: json.RawMessage(`{}`), Expires: time.Unix(1, 0)}
	_, _ = s.Get(ctx, "a")
	_, _ = s.Create(ctx, r)
	_, _ = s.Create(ctx, r)
	if got, err := s.Get(ctx, "a"); err != nil || got.Key != "a" {
		t.Errorf("Get: %+v, %v", got, err)
	}
	r.Version = "other"
	_, _ = s.Put(ctx, r)
	r.Version = ""
	_, _ = s.Put(ctx, r)
	if rs, err := s.List(ctx, "a"); err != nil || len(rs) != 1 {
		t.Errorf("List: %v, %v", rs, err)
	}
	if err := Sweep(ctx, s, time.Unix(2, 0), []string{"a"}, nil); err != nil {
		t.Error(err)
	}
	p := Observed(plain{NewMemory()}, observe)
	if _, ok := p.(Expirer); ok {
		t.Error("a store that is no Expirer has become one")
	}
	_, _ = p.List(ctx, "")
	want := []string{"get not_found", "create ok", "create conflict", "get ok", "put conflict", "put ok", "list ok", "expired ok", "delete ok", "list failed"}
	if !slices.Equal(calls, want) {
		t.Errorf("operations\n%q, want\n%q", calls, want)
	}
}
