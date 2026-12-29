// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package slackapp

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"path"
	"time"
)

// The outcomes of a call, as Observer is given them.
const (
	callOK          = "ok"
	callRateLimited = "rate_limited"
	callRefused     = "refused"
	callFailed      = "failed"
)

// Observer is told of a call to Slack's Web API that has ended: the method, what
// came of it and how long it took. The outcome is ok, rate_limited, refused if
// Slack answered with any other error of its own, or failed if there was no such
// answer.
type Observer func(method, outcome string, took time.Duration)

// meter makes calls to Slack's Web API and reports each to observe, if that is
// set. The library makes its calls with it too, so that none is missed.
type meter struct {
	http    *http.Client
	observe Observer
}

// Do makes the call. When it is reported, the answer's body is read first, since
// Slack says there whether the call succeeded.
func (m *meter) Do(req *http.Request) (*http.Response, error) {
	if m.observe == nil {
		return m.http.Do(req)
	}
	start := time.Now()
	method := path.Base(req.URL.Path)
	resp, err := m.http.Do(req)
	if err != nil {
		m.observe(method, callFailed, time.Since(start))
		return resp, err
	}
	data, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	body := io.Reader(bytes.NewReader(data))
	if err != nil {
		// The caller still gets the status and the headers, which may say how long
		// to wait, and the error where it would have met it.
		body = io.MultiReader(body, brokenOff{err})
	}
	resp.Body = io.NopCloser(body)
	m.observe(method, answerOutcome(resp.StatusCode, data), time.Since(start))
	return resp, nil
}

// brokenOff is the end of a body that could not be read whole.
type brokenOff struct{ err error }

func (b brokenOff) Read([]byte) (int, error) { return 0, b.err }

// answerOutcome is what an answer says came of the call.
func answerOutcome(status int, body []byte) string {
	if status == http.StatusTooManyRequests {
		return callRateLimited
	}
	var a struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	switch err := json.Unmarshal(body, &a); {
	case status != http.StatusOK || err != nil:
		return callFailed
	case a.OK:
		return callOK
	case limitCodes[a.Error]:
		return callRateLimited
	}
	return callRefused
}
