// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Memory is a Store held in a map. It is for tests.
type Memory struct {
	mu      sync.Mutex
	seq     uint64
	records map[string]Record
}

var (
	_ Store   = (*Memory)(nil)
	_ Expirer = (*Memory)(nil)
)

// NewMemory returns an empty in-memory store.
func NewMemory() *Memory {
	return &Memory{records: make(map[string]Record)}
}

// Get implements Store.
func (m *Memory) Get(_ context.Context, key string) (Record, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.records[key]
	if !ok {
		return Record{}, ErrNotFound
	}
	return clone(r), nil
}

// Put implements Store.
func (m *Memory) Put(_ context.Context, r Record) (Version, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if r.Version != "" {
		old, ok := m.records[r.Key]
		if !ok || old.Version != r.Version {
			return "", ErrConflict
		}
	}
	return m.write(r), nil
}

// Create implements Store.
func (m *Memory) Create(_ context.Context, r Record) (Version, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.records[r.Key]; ok {
		return "", ErrExists
	}
	return m.write(r), nil
}

// write stores r with a new version. The caller holds m.mu.
func (m *Memory) write(r Record) Version {
	m.seq++
	r = clone(r)
	r.Version = Version(strconv.FormatUint(m.seq, 10))
	r.Expires = normalExpiry(r.Expires)
	m.records[r.Key] = r
	return r.Version
}

// Delete implements Store.
func (m *Memory) Delete(_ context.Context, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.records, key)
	return nil
}

// List implements Store.
func (m *Memory) List(_ context.Context, prefix string) ([]Record, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Record
	for k, r := range m.records {
		if strings.HasPrefix(k, prefix) {
			out = append(out, clone(r))
		}
	}
	slices.SortFunc(out, func(a, b Record) int { return strings.Compare(a.Key, b.Key) })
	return out, nil
}

// Expired implements Expirer. The keys are in key order.
func (m *Memory) Expired(_ context.Context, before time.Time) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for k, r := range m.records {
		if !r.Expires.IsZero() && r.Expires.Before(before) {
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return out, nil
}

// Close implements Store.
func (m *Memory) Close() error { return nil }

// clone copies r so that the caller and the map share no bytes.
func clone(r Record) Record {
	r.Value = slices.Clone(r.Value)
	return r
}
