// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"fmt"
	"io"
	"log/slog"
)

// placeholder is what a Secret shows wherever it is printed, logged or
// marshalled.
const placeholder = "[secret]"

// Secret holds a value that must not reach a log or an error message by
// accident. Formatting it with any verb, logging it with slog or marshalling
// it as text gives a fixed placeholder. Reveal gives the value.
type Secret[T any] struct {
	value T
	set   bool
}

// NewSecret wraps a value.
func NewSecret[T any](v T) Secret[T] {
	return Secret[T]{value: v, set: true}
}

// Reveal returns the value. Call it only where the value is used.
func (s Secret[T]) Reveal() T { return s.value }

// IsSet reports whether the secret holds a value.
func (s Secret[T]) IsSet() bool { return s.set }

// String returns the placeholder.
func (s Secret[T]) String() string { return placeholder }

// GoString returns the placeholder.
func (s Secret[T]) GoString() string { return placeholder }

// Format writes the placeholder for every verb.
func (s Secret[T]) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, placeholder) }

// LogValue returns the placeholder.
func (s Secret[T]) LogValue() slog.Value { return slog.StringValue(placeholder) }

// MarshalText returns the placeholder.
func (s Secret[T]) MarshalText() ([]byte, error) { return []byte(placeholder), nil }
