// Package githubapp is Pull Cue's side of GitHub: receiving webhooks, and,
// as it grows, authenticating as the app and calling GitHub's API.
package githubapp

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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

// Delivery is one webhook whose signature has been verified.
type Delivery struct {
	// Event is the event's name, such as "pull_request".
	Event string
	// GUID identifies the delivery. A redelivery has the original's GUID.
	GUID string
	// Body is the raw payload.
	Body []byte
}

// HandlerFunc handles a verified webhook. A nil error means it was handled,
// including an event Pull Cue does not use. An error means GitHub should
// record the delivery as failed, so that it is asked for again.
type HandlerFunc func(ctx context.Context, d Delivery) error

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

// ServeHTTP answers 200 when the handler returns nil, 500 when it fails or
// panics, and a 4xx with no detail for a request that is not a well-formed,
// correctly signed webhook.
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

	d := Delivery{Event: r.Header.Get(headerEvent), GUID: r.Header.Get(headerDelivery), Body: body}
	err = wh.call(r.Context(), d)
	code := http.StatusOK
	if err != nil {
		code = http.StatusInternalServerError
	}
	attrs := append([]any{"event", d.Event}, summary(body)...)
	attrs = append(attrs, "delivery", d.GUID, "status", code, "duration", time.Since(start))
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
			wh.log.Error("webhook handler panicked", "event", d.Event, "delivery", d.GUID, "stack", string(debug.Stack()))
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

// summary picks the action, repository and pull request number out of a
// payload, for the log line. A payload without them gives fewer attributes.
func summary(body []byte) []any {
	var p struct {
		Action     string `json:"action"`
		Number     int    `json:"number"`
		Repository struct {
			FullName string `json:"full_name"`
		} `json:"repository"`
		PullRequest struct {
			Number int `json:"number"`
		} `json:"pull_request"`
	}
	if json.Unmarshal(body, &p) != nil {
		return nil
	}
	var attrs []any
	if p.Action != "" {
		attrs = append(attrs, "action", p.Action)
	}
	if p.Repository.FullName != "" {
		attrs = append(attrs, "repository", p.Repository.FullName)
	}
	if n := max(p.Number, p.PullRequest.Number); n != 0 {
		attrs = append(attrs, "pr", n)
	}
	return attrs
}
