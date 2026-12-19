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
	"runtime/debug"
	"strings"
	"time"
)

const (
	// MaxWebhookBody is the largest webhook body accepted. GitHub caps
	// payloads at 25 MB.
	MaxWebhookBody = 25 << 20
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
// An error means GitHub should record the delivery as failed, so that it is
// asked for again. ErrIgnored means the webhook was left alone on purpose:
// it is answered as handled, so it is not asked for again, and logged as
// ignored.
type HandlerFunc func(ctx context.Context, d Delivery) error

// ErrIgnored is what a handler returns for a webhook from an installation
// that PullCue does not serve.
var ErrIgnored = errors.New("it comes from an installation PullCue does not serve")

// Webhooks is the HTTP handler for GitHub's webhooks. It verifies each
// request's signature and passes the delivery to its handler function.
type Webhooks struct {
	secret  []byte
	handle  HandlerFunc
	log     *slog.Logger
	timeout time.Duration
}

// NewWebhooks returns a handler that verifies webhooks with secret and passes
// them to handle.
func NewWebhooks(secret string, handle HandlerFunc, log *slog.Logger) *Webhooks {
	return &Webhooks{secret: []byte(secret), handle: handle, log: log, timeout: HandlerTimeout}
}

// ServeHTTP answers 200 when the handler returns nil or ErrIgnored, 500 when it fails or
// panics, and a 4xx with no detail for a request that is not a well-formed,
// correctly signed webhook. An event PullCue does not use is answered 200
// without calling the handler. A signed payload that does not decode is
// answered 400, since sending it again cannot fix it.
func (wh *Webhooks) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		wh.refuse(w, r, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/json" {
		wh.refuse(w, r, http.StatusUnsupportedMediaType, "content type is not application/json")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxWebhookBody))
	if err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			wh.refuse(w, r, http.StatusRequestEntityTooLarge, "body too large")
			return
		}
		wh.refuse(w, r, http.StatusBadRequest, "body could not be read")
		return
	}
	if !wh.verify(r.Header.Get(headerSignature), body) {
		wh.refuse(w, r, http.StatusUnauthorized, "signature missing or wrong")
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
			"event", name, "delivery", guid, "err", err)
		http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
		return
	}
	if ev == nil {
		wh.log.Info("webhook ignored", "event", name, "delivery", guid, "status", http.StatusOK)
		w.WriteHeader(http.StatusOK)
		return
	}

	d := Delivery{Name: name, GUID: guid, From: from, Event: ev}
	err = wh.call(r.Context(), d)
	if errors.Is(err, ErrIgnored) {
		wh.log.Info("webhook ignored", "event", name, "delivery", guid, "status", http.StatusOK,
			"reason", err, "account", from.Login)
		w.WriteHeader(http.StatusOK)
		return
	}
	code := http.StatusOK
	if err != nil {
		code = http.StatusInternalServerError
	}
	// The event's own fields are inlined into the line.
	attrs := []any{"event", name, slog.Any("", ev), "delivery", guid, "status", code, "duration", time.Since(start)}
	if err != nil {
		wh.log.Error("webhook failed", append(attrs, "err", err)...)
		http.Error(w, http.StatusText(code), code)
		return
	}
	wh.log.Info("webhook handled", attrs...)
	w.WriteHeader(code)
}

// call runs the handler with a context that GitHub's disconnecting does not
// cancel, and with its own time limit. A panic becomes an error.
func (wh *Webhooks) call(parent context.Context, d Delivery) (err error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), wh.timeout)
	defer cancel()
	defer func() {
		if p := recover(); p != nil {
			wh.log.Error("webhook handler panicked", "event", d.Name, "delivery", d.GUID, "stack", string(debug.Stack()))
			err = fmt.Errorf("handler panicked: %v", p)
		}
	}()
	return wh.handle(ctx, d)
}

// verify reports whether header is the HMAC-SHA256 of body under the secret.
// With no secret it refuses everything, since anyone can sign with an empty
// key.
func (wh *Webhooks) verify(header string, body []byte) bool {
	if len(wh.secret) == 0 {
		return false
	}
	hexSum, ok := strings.CutPrefix(header, signaturePrefix)
	if !ok {
		return false
	}
	got, err := hex.DecodeString(hexSum)
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, wh.secret)
	mac.Write(body)
	return hmac.Equal(got, mac.Sum(nil))
}

func (wh *Webhooks) refuse(w http.ResponseWriter, r *http.Request, code int, reason string) {
	wh.log.Warn("webhook refused", "status", code, "reason", reason,
		"event", r.Header.Get(headerEvent), "delivery", r.Header.Get(headerDelivery))
	http.Error(w, http.StatusText(code), code)
}
