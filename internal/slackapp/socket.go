// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package slackapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/slack-go/slack"
	"github.com/slack-go/slack/socketmode"

	"github.com/pullcue/pullcue/internal/chat"
)

// Handler receives what arrives on the socket. Each call is made in its own
// goroutine.
type Handler interface {
	// Command handles a slash command. The message it answers with is sent as
	// the command's acknowledgement, seen only by the user who ran it. An
	// empty message sends nothing. Slack waits 3 seconds for it.
	//
	// Only the first call of answer does anything, and the handler may go on
	// working after it. A handler that returns without calling it acknowledges
	// with nothing. answer does not say whether Slack received the answer,
	// because PullCue cannot know: at best it learns that the answer was written
	// to the websocket.
	Command(ctx context.Context, c Command, answer func(chat.Message))
	// Submission handles a submitted form. What it answers with is sent as the
	// acknowledgement. Slack waits 3 seconds for it. answer is as for Command.
	Submission(ctx context.Context, s Submission, answer func(SubmissionReply))
	// Action handles a button press or other block action. It is called
	// after the action has been acknowledged.
	Action(ctx context.Context, a Action)
	// Suggest gives the options for a menu, at most 100. They are sent as the
	// acknowledgement. Slack waits 3 seconds for it.
	Suggest(ctx context.Context, s Suggestion) []*slack.OptionBlockObject
	// HomeOpened handles a user opening the App Home. It is called after
	// the event has been acknowledged.
	HomeOpened(ctx context.Context, h HomeOpened)
	// UserChanged handles a user's account having been deactivated. It is
	// called after the event has been acknowledged, and for no other change
	// to an account.
	UserChanged(ctx context.Context, u UserChange)
}

// SubmissionReply is the answer to a submitted form. The zero value closes
// the form.
type SubmissionReply struct {
	// Errors keeps the form open and shows each message beside the input
	// whose block ID is its key. It takes precedence over View.
	Errors map[string]string
	// View replaces the form.
	View *slack.ModalViewRequest
	// CloseAll closes the form and every view beneath it. Errors and View take
	// precedence over it.
	CloseAll bool
}

// handlerTimeout bounds each call to the handler, the work it does after its
// answer included.
const handlerTimeout = 30 * time.Second

// Socket runs the Socket Mode websocket: it connects with the app-level
// token, reconnects when Slack closes the connection, decodes what arrives
// and calls the handler.
type Socket struct {
	client *socketmode.Client
	// http makes the call that asks Slack for a websocket to connect to.
	http *http.Client
	// calls makes that call with http.
	calls   *meter
	handler Handler
	log     *slog.Logger
	// ack sends an acknowledgement. Tests replace it.
	ack func(ctx context.Context, envelopeID string, payload any) error
	// handlers counts the calls to the handler in flight.
	handlers sync.WaitGroup

	// OnConnection, if set, is called with true when the socket connects,
	// and with false when it loses the connection, starts connecting again
	// or stops. Set it before Run.
	OnConnection func(connected bool)
}

// connection reports a change in the connection to OnConnection.
func (s *Socket) connection(connected bool) {
	if s.OnConnection != nil {
		s.OnConnection(connected)
	}
}

// NewSocket returns a socket that connects with the app-level token and
// passes what arrives to h. apiURL is the Web API's root with a trailing
// slash. Empty means Slack's own.
func NewSocket(appToken, apiURL string, h Handler, log *slog.Logger) *Socket {
	if apiURL == "" {
		apiURL = slack.APIURL
	}
	// Without a limit, a call that Slack does not answer would keep the
	// socket from ever connecting again. Each call has a new HTTP connection,
	// because a call that runs out of time leaves an HTTP/2 connection open,
	// and the next one would hang on it too. The pings of httpclient are not
	// enough here: a server may answer them and still not answer the call.
	//
	// The rest is limited by the library: 45 seconds to open the websocket,
	// and 30 seconds without a ping from Slack before it is replaced.
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DisableKeepAlives = true
	hc := &http.Client{Transport: transport, Timeout: callTimeout}
	calls := &meter{http: hc}
	api := slack.New("", slack.OptionAppLevelToken(appToken), slack.OptionAPIURL(apiURL), slack.OptionHTTPClient(calls))
	client := socketmode.New(api)
	return &Socket{client: client, http: hc, calls: calls, handler: h, log: log, ack: client.AckCtx}
}

// Observe has observe told of each call that asks Slack for a websocket. Call it
// before Run.
func (s *Socket) Observe(observe Observer) { s.calls.observe = observe }

// Run connects and handles what arrives until ctx is done, then waits for
// the calls to the handler in flight and returns nil. It returns an error
// if Slack refuses the app-level token. Any other failure to connect is
// logged and tried again.
func (s *Socket) Run(ctx context.Context) error {
	defer s.connection(false)
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- s.client.RunContext(runCtx) }()

	// Calls to the handler are not cut off by a shutdown. Each has its own
	// limit instead, and Run waits for them.
	handlerCtx := context.WithoutCancel(ctx)
	var refused, stopped error
	finished := false
loop:
	for {
		select {
		case <-ctx.Done():
			break loop
		case stopped = <-done:
			finished = true
			break loop
		case evt := <-s.client.Events:
			if refused = s.event(runCtx, handlerCtx, evt); refused != nil {
				break loop
			}
		}
	}
	cancel()
	if !finished {
		stopped = <-done
	}
	s.handlers.Wait()
	switch {
	case refused != nil:
		return fmt.Errorf("slack socket: %w", refused)
	case ctx.Err() != nil:
		s.log.Info("Slack socket closed")
		return nil
	case stopped != nil:
		return fmt.Errorf("slack socket: %w", stopped)
	}
	return errors.New("slack socket: stopped for no reason")
}

// event handles one event from the Socket Mode client: a change in the
// connection, which is logged and reported to OnConnection, or a request from Slack, which is dispatched
// in its own goroutine. It returns an error only if Slack refused the
// app-level token.
func (s *Socket) event(ctx, handlerCtx context.Context, evt socketmode.Event) error {
	switch evt.Type {
	case socketmode.EventTypeConnected:
		n := 0
		if c, ok := evt.Data.(*socketmode.ConnectedEvent); ok {
			n = c.ConnectionCount
		}
		s.log.Info("Slack socket connected", "connection", n+1)
		s.connection(true)
	case socketmode.EventTypeConnecting:
		s.connection(false)
	case socketmode.EventTypeConnectionError:
		s.connection(false)
		if c, ok := evt.Data.(*slack.ConnectionErrorEvent); ok {
			if IsRefused(c.ErrorObj) {
				return c.ErrorObj
			}
			s.log.Warn("could not connect the Slack socket, trying again", "attempt", c.Attempt, "backoff", c.Backoff, "err", c.ErrorObj)
		}
	case socketmode.EventTypeIncomingError:
		s.connection(false)
		if e, ok := evt.Data.(*slack.IncomingEventError); ok {
			s.log.Warn("the Slack socket failed to read, reconnecting", "err", e.ErrorObj)
		}
	case socketmode.EventTypeErrorWriteFailed:
		if e, ok := evt.Data.(*socketmode.ErrorWriteFailed); ok {
			s.log.Warn("could not send an acknowledgement to Slack", "err", e.Cause)
		}
	case socketmode.EventTypeErrorBadMessage:
		// The message is not logged: it can hold a trigger or a response URL.
		// If it has an envelope, it is acknowledged, so that Slack does not
		// send it again.
		if e, ok := evt.Data.(*socketmode.ErrorBadMessage); ok {
			s.log.Warn("could not read a message from Slack", "err", e.Cause)
			var req socketmode.Request
			if json.Unmarshal(e.Message, &req) == nil && req.EnvelopeID != "" {
				s.acknowledge(ctx, req.EnvelopeID, nil)
			}
		}
	case socketmode.EventTypeSlashCommand, socketmode.EventTypeInteractive, socketmode.EventTypeEventsAPI:
		if evt.Request == nil {
			return nil
		}
		req := *evt.Request
		s.handlers.Go(func() { s.dispatch(ctx, handlerCtx, req) })
	}
	return nil
}

// acknowledge sends an acknowledgement and logs a failure.
func (s *Socket) acknowledge(ctx context.Context, envelopeID string, payload any) {
	if err := s.ack(ctx, envelopeID, payload); err != nil {
		s.log.Warn("could not acknowledge a request from Slack", "err", err)
	}
}

// commandAck is the acknowledgement of a command that answers it.
type commandAck struct {
	ResponseType string `json:"response_type"`
	Text         string `json:"text"`
}

// optionsAck is the acknowledgement of a menu that asked for its options. An empty
// list is sent as one.
type optionsAck struct {
	Options []*slack.OptionBlockObject `json:"options"`
}

// dispatch decodes one request, calls the handler and acknowledges the
// request: a command, a submitted form or a menu when the handler answers it, and
// anything else at once and before the handler is called. A change to a user's
// account that did not deactivate it goes no further than the acknowledgement.
// For a request it passes to the handler, it writes one log line, which says
// how long the answer took and how long the whole call did. For a menu, which
// asks at each character that is typed, the line is a debug one.
func (s *Socket) dispatch(ackCtx, handlerCtx context.Context, req socketmode.Request) {
	start := time.Now()
	ev, err := decode(req)
	if err != nil {
		s.acknowledge(ackCtx, req.EnvelopeID, nil)
		s.log.Warn("could not decode a request from Slack", "type", req.Type, "err", err)
		return
	}
	if ev == nil {
		s.acknowledge(ackCtx, req.EnvelopeID, nil)
		s.log.Debug("Slack request not used", "type", req.Type)
		return
	}
	if u, ok := ev.(UserChange); ok && !u.Deactivated {
		// Slack sends this for everyone in the workspace whose profile changes.
		// Most of them have nothing to do with PullCue, so the log leaves them out.
		s.acknowledge(ackCtx, req.EnvelopeID, nil)
		s.log.Debug("Slack request not used", "type", req.Type)
		return
	}

	ctx, cancel := context.WithTimeout(handlerCtx, handlerTimeout)
	defer cancel()
	var once sync.Once
	var answered time.Duration
	reply := "none"
	// ack acknowledges the request the first time it is called. as names the
	// answer in the log.
	ack := func(as string, payload any) {
		once.Do(func() {
			reply, answered = as, time.Since(start)
			s.acknowledge(ackCtx, req.EnvelopeID, payload)
		})
	}
	defer func() {
		p := recover()
		ack("none", nil)
		if p != nil {
			s.log.Error("Slack request handler panicked", slog.Any("", ev), "panic", fmt.Sprint(p), "answered", answered, "duration", time.Since(start))
			return
		}
		level := slog.LevelInfo
		if _, menu := ev.(Suggestion); menu {
			level = slog.LevelDebug
		}
		s.log.Log(ctx, level, "Slack request", slog.Any("", ev), "reply", reply, "answered", answered, "duration", time.Since(start))
	}()

	switch ev := ev.(type) {
	case Command:
		s.handler.Command(ctx, ev, func(msg chat.Message) {
			if len(msg.AllLines()) == 0 {
				ack("none", nil)
				return
			}
			ack("ephemeral", commandAck{ResponseType: "ephemeral", Text: render(msg)})
		})
	case Submission:
		s.handler.Submission(ctx, ev, func(r SubmissionReply) {
			switch {
			case len(r.Errors) > 0:
				ack("errors", slack.NewErrorsViewSubmissionResponse(r.Errors))
			case r.View != nil:
				ack("view", slack.NewUpdateViewSubmissionResponse(r.View))
			case r.CloseAll:
				ack("clear", slack.NewClearViewSubmissionResponse())
			default:
				ack("none", nil)
			}
		})
	case Suggestion:
		// An empty list is not null.
		ack("options", optionsAck{append([]*slack.OptionBlockObject{}, s.handler.Suggest(ctx, ev)...)})
	case Action:
		ack("none", nil)
		s.handler.Action(ctx, ev)
	case HomeOpened:
		ack("none", nil)
		s.handler.HomeOpened(ctx, ev)
	case UserChange:
		ack("none", nil)
		s.handler.UserChanged(ctx, ev)
	}
}
