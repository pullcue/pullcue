// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

// Package httpclient makes the HTTP clients that call GitHub, Slack and
// Firestore.
package httpclient

import (
	"net/http"
	"time"
)

// New returns a client whose calls may each take timeout. All the clients
// share their connections.
func New(timeout time.Duration) *http.Client {
	return &http.Client{Transport: transport, Timeout: timeout}
}

// transport is Go's default one, but it closes an HTTP/2 connection that has
// died. A call that runs out of time leaves its HTTP/2 connection open, so
// every later call would hang on a dead one too, until the system gave it up.
//
// A connection on which nothing arrives for 15 seconds is sent a ping. If no
// answer comes in another 15, it is closed, and the calls waiting on it fail.
// None of them is made again here, since its answer may be what was lost.
var transport = func() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.HTTP2 = &http.HTTP2Config{SendPingTimeout: 15 * time.Second, PingTimeout: 15 * time.Second}
	return t
}()
