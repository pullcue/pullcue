// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

// Package githubapp is PullCue's side of GitHub: receiving and decoding
// webhooks, authenticating as the app and as its installations, and calling
// GitHub's API. It reads no store.
package githubapp

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"os"
	"runtime/debug"
	"strings"
	"sync"
	"time"
)

const (
	// MaxWebhookBody is the largest webhook body accepted. GitHub caps
	// payloads at 25 MB.
	MaxWebhookBody = 25 << 20
	// MaxUncheckedBodies is the most memory, in bytes, that all the bodies
	// whose signature is not yet checked may hold together. Anyone can send
	// one. A body of MaxWebhookBody needs 41 MB while its buffer last grows.
	MaxUncheckedBodies = 64 << 20
	// BodyTimeout is how long a webhook's body may take to arrive. GitHub
	// gives up on a delivery after 10 seconds.
	BodyTimeout = 15 * time.Second
	// HandlerTimeout is how long a webhook's handler may run. It runs to the
	// end even if GitHub stops waiting first, which it does after 10 seconds.
	HandlerTimeout = 2 * time.Minute
)

// The headers GitHub sends with a webhook.
const (
	headerSignature = "X-Hub-Signature-256"
	headerEvent     = "X-GitHub-Event"
	headerDelivery  = "X-GitHub-Delivery"
	signaturePrefix = "sha256="
)

// Delivery is one webhook whose signature has been verified and whose payload
// has been decoded.
type Delivery struct {
	// Name is the event's name, such as "pull_request".
	Name string
	// GUID identifies the delivery. A redelivery has the original's GUID.
	GUID string
	// From is the organisation or personal account whose installation of the
	// app the webhook comes from, and the zero value if it names none.
	From UserRef
	// Event is the decoded payload, one of the event types.
	Event Event
}

// HandlerFunc handles a verified webhook of an event PullCue uses. A nil
// error means it was handled, including an action PullCue does not act on.
// An error means GitHub should record the delivery as failed, so that catch-up
// takes it up. ErrIgnored means the webhook was left alone on purpose:
// it is answered as handled, so catch-up leaves it alone too, and logged as
// ignored.
type HandlerFunc func(ctx context.Context, d Delivery) error

// ErrIgnored is what a handler returns for a webhook from an installation
// that PullCue does not serve.
var ErrIgnored = errors.New("it comes from an installation PullCue does not serve")

// Webhooks is the HTTP handler for GitHub's webhooks. It verifies each
// request's signature and passes the delivery to its handler function.
type Webhooks struct {
	secret    []byte
	handle    HandlerFunc
	log       *slog.Logger
	timeout   time.Duration
	unchecked budget

	// Observe, if set, is told of each request answered: the event's name, what came
	// of it, and how long its handling took. The outcome is handled, ignored, failed
	// or refused. The name is empty for an event that PullCue does not use, and for a
	// request whose signature was not right, since anyone can send one. The time is 0
	// for a request that did not reach the handler. Set it before the first request.
	Observe func(event, outcome string, took time.Duration)
}

// NewWebhooks returns a handler that verifies webhooks with secret and passes
// them to handle.
func NewWebhooks(secret string, handle HandlerFunc, log *slog.Logger) *Webhooks {
	return &Webhooks{secret: []byte(secret), handle: handle, log: log, timeout: HandlerTimeout,
		unchecked: budget{left: MaxUncheckedBodies}}
}

// budget is a number of bytes that requests share.
type budget struct {
	mu   sync.Mutex
	left int
}

// take takes n bytes, or none and reports false if fewer are left.
func (b *budget) take(n int) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if n > b.left {
		return false
	}
	b.left -= n
	return true
}

func (b *budget) give(n int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.left += n
}

// ServeHTTP answers 200 when the handler returns nil or ErrIgnored, 500 when it fails or
// panics, and a 4xx with no detail for a request that is not a well-formed,
// correctly signed webhook. An event PullCue does not use is answered 200
// without calling the handler. A signed payload that does not decode is
// answered 400, since sending it again cannot fix it. A body there is no
// memory for is answered 503, so that GitHub records the delivery as failed
// and catch-up takes it up.
func (wh *Webhooks) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		wh.refuse(w, r, slog.LevelDebug, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/json" {
		wh.refuse(w, r, slog.LevelDebug, http.StatusUnsupportedMediaType, "content type is not application/json")
		return
	}
	sum, ok := parseSignature(r.Header.Get(headerSignature))
	if !ok {
		wh.refuse(w, r, slog.LevelDebug, http.StatusUnauthorized, "signature missing or malformed")
		return
	}
	if r.ContentLength > MaxWebhookBody {
		wh.refuse(w, r, slog.LevelDebug, http.StatusRequestEntityTooLarge, "body too large")
		return
	}
	body, err := wh.readSigned(w, r, sum)
	if err != nil {
		// Anyone can send a request that fails before its signature is
		// checked, so these are logged at Debug. A request refused for lack
		// of memory also turns real deliveries away, so it is a Warn.
		level, code, reason := slog.LevelDebug, http.StatusBadRequest, "body could not be read"
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			code, reason = http.StatusRequestEntityTooLarge, "body too large"
		} else if errors.Is(err, os.ErrDeadlineExceeded) {
			code, reason = http.StatusRequestTimeout, "body took too long to arrive"
		} else if errors.Is(err, errNoRoom) {
			level, code, reason = slog.LevelWarn, http.StatusServiceUnavailable, "too many webhooks arriving at once"
		} else if errors.Is(err, errSignature) {
			code, reason = http.StatusUnauthorized, "signature wrong"
		}
		wh.refuse(w, r, level, code, reason)
		return
	}

	name, guid := r.Header.Get(headerEvent), r.Header.Get(headerDelivery)
	ev, err := ParseEvent(name, body)
	var from UserRef
	if err == nil && ev != nil {
		from, err = parseFrom(body)
	}
	if err != nil {
		wh.log.Warn("webhook refused", "status", http.StatusBadRequest, "reason", "payload could not be decoded",
			"event", name, "github_delivery", guid, "err", err)
		wh.observe(name, "refused", 0)
		http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
		return
	}
	if ev == nil {
		wh.log.Debug("webhook ignored", "event", name, "github_delivery", guid, "status", http.StatusOK)
		wh.observe("", "ignored", 0)
		w.WriteHeader(http.StatusOK)
		return
	}

	d := Delivery{Name: name, GUID: guid, From: from, Event: ev}
	err = wh.call(r.Context(), d)
	if errors.Is(err, ErrIgnored) {
		wh.log.Debug("webhook ignored", "event", name, "github_delivery", guid, "status", http.StatusOK,
			"reason", err, "account", from.Login)
		wh.observe(name, "ignored", time.Since(start))
		w.WriteHeader(http.StatusOK)
		return
	}
	code := http.StatusOK
	if err != nil {
		code = http.StatusInternalServerError
	}
	// The event's own fields are inlined into the line.
	attrs := []any{"event", name, slog.Any("", ev), "github_delivery", guid, "status", code, "duration", time.Since(start)}
	if err != nil {
		wh.log.Warn("webhook failed", append(attrs, "err", err)...)
		wh.observe(name, "failed", time.Since(start))
		http.Error(w, http.StatusText(code), code)
		return
	}
	wh.log.Debug("webhook handled", attrs...)
	wh.observe(name, "handled", time.Since(start))
	w.WriteHeader(code)
}

// call runs the handler with a context that GitHub's disconnecting does not
// cancel, and with its own time limit. A panic becomes an error.
func (wh *Webhooks) call(parent context.Context, d Delivery) (err error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), wh.timeout)
	defer cancel()
	defer func() {
		if p := recover(); p != nil {
			wh.log.Error("webhook handler panicked", "event", d.Name, "github_delivery", d.GUID, "stack", string(debug.Stack()))
			err = fmt.Errorf("handler panicked: %v", p)
		}
	}()
	return wh.handle(ctx, d)
}

var (
	errNoRoom    = errors.New("no memory left for bodies whose signature is not checked")
	errSignature = errors.New("the signature is not the body's")
)

// readSigned reads the request's body and checks that sum is its signature.
// Until it returns, the body's buffer is charged to wh.unchecked. The charge
// follows what has arrived and not the declared length, so that a client
// which declares a lot and sends little holds little.
func (wh *Webhooks) readSigned(w http.ResponseWriter, r *http.Request, sum []byte) ([]byte, error) {
	// The server lifts the deadline once it has read the whole body. Where a
	// ResponseWriter has no deadlines, the server's own still apply.
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(BodyTimeout))

	var buf []byte
	defer func() { wh.unchecked.give(cap(buf)) }()
	in := http.MaxBytesReader(w, r.Body, MaxWebhookBody)
	for {
		if len(buf) == cap(buf) {
			// The byte above the limit leaves room to read the end of the
			// largest body.
			size := min(max(2*cap(buf), 512), MaxWebhookBody+1)
			if !wh.unchecked.take(size) {
				return nil, errNoRoom
			}
			larger := append(make([]byte, 0, size), buf...)
			wh.unchecked.give(cap(buf))
			buf = larger
		}
		n, err := in.Read(buf[len(buf):cap(buf)])
		buf = buf[:len(buf)+n]
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	if !wh.verify(sum, buf) {
		return nil, errSignature
	}
	return buf, nil
}

// parseSignature returns the HMAC-SHA256 that a signature header holds, and
// false if it does not hold one.
func parseSignature(header string) ([]byte, bool) {
	hexSum, ok := strings.CutPrefix(header, signaturePrefix)
	if !ok || len(hexSum) != hex.EncodedLen(sha256.Size) {
		return nil, false
	}
	sum, err := hex.DecodeString(hexSum)
	return sum, err == nil
}

// verify reports whether sum is the HMAC-SHA256 of body under the secret.
// With no secret it refuses everything, since anyone can sign with an empty
// key.
func (wh *Webhooks) verify(sum, body []byte) bool {
	if len(wh.secret) == 0 {
		return false
	}
	mac := hmac.New(sha256.New, wh.secret)
	mac.Write(body)
	return hmac.Equal(sum, mac.Sum(nil))
}

func (wh *Webhooks) refuse(w http.ResponseWriter, r *http.Request, level slog.Level, code int, reason string) {
	wh.log.Log(r.Context(), level, "webhook refused", "status", code, "reason", reason,
		"event", r.Header.Get(headerEvent), "github_delivery", r.Header.Get(headerDelivery))
	wh.observe("", "refused", 0)
	http.Error(w, http.StatusText(code), code)
}

func (wh *Webhooks) observe(event, outcome string, took time.Duration) {
	if wh.Observe != nil {
		wh.Observe(event, outcome, took)
	}
}
