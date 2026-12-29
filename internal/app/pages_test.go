// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package app

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/config"
	"github.com/pullcue/pullcue/internal/installpages"
)

// The path table on network.md has a row for every path PullCue serves, in
// either mode, and names who reaches it as the route table does. A row
// covers the paths below its own, as /setup covers the setup page's steps.
// Every row is a path PullCue serves.
func TestNetworkPagePaths(t *testing.T) {
	page := installpages.Read(t, "network.md")
	tables := page.Section(t, "Paths").TablesHeaded("Path")
	if len(tables) != 1 {
		t.Fatalf("%s has %d tables headed Path under \"Paths\", want 1", page.Path(), len(tables))
	}
	type row struct{ path, who string }
	var rows []row
	for _, r := range tables[0].Rows {
		spans := installpages.CodeSpans(r[0])
		if len(spans) != 1 || len(r) < 2 {
			t.Fatalf("%s's path table has a row this test cannot read: %q", page.Path(), r)
		}
		rows = append(rows, row{spans[0], r[1]})
	}

	served := map[string]bool{}
	for _, rt := range routes {
		_, path, _ := strings.Cut(rt.pattern, " ")
		served[path] = true
		covering := -1
		for i, r := range rows {
			if path == r.path || strings.HasPrefix(path, r.path+"/") {
				covering = i
				break
			}
		}
		if covering < 0 {
			t.Errorf("PullCue serves %s, and %s's path table has no row for it", rt.pattern, page.Path())
			continue
		}
		if r := rows[covering]; r.who != rt.who {
			t.Errorf("%s says %s is reached by %q, and the route table says %s is reached by %q", page.Path(), r.path, r.who, rt.pattern, rt.who)
		}
	}
	for _, r := range rows {
		if !served[r.path] {
			t.Errorf("%s's path table lists %s, and PullCue serves no such path", page.Path(), r.path)
		}
	}
}

// messageLog is a log handler that keeps the message of each record at Info
// or above, in order.
type messageLog struct {
	mu   sync.Mutex
	msgs []string
}

func (l *messageLog) Enabled(_ context.Context, level slog.Level) bool {
	return level >= slog.LevelInfo
}
func (l *messageLog) WithAttrs([]slog.Attr) slog.Handler { return l }
func (l *messageLog) WithGroup(string) slog.Handler      { return l }

func (l *messageLog) Handle(_ context.Context, r slog.Record) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.msgs = append(l.msgs, r.Message)
	return nil
}

func (l *messageLog) messages() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.msgs)
}

// missingInOrder returns the index of the first of want that msgs does not
// hold after the ones before it, or -1 if msgs holds them all in order.
func missingInOrder(msgs, want []string) int {
	at := 0
	for i, w := range want {
		j := slices.Index(msgs[at:], w)
		if j < 0 {
			return i
		}
		at += j + 1
	}
	return -1
}

// The lines verify.md gives for a healthy start are logged by a healthy
// start, in the page's order.
func TestVerifyPageLogLines(t *testing.T) {
	page := installpages.Read(t, "verify.md")
	tables := page.Section(t, "2. Read the log").TablesHeaded("Line")
	if len(tables) != 1 {
		t.Fatalf("%s has %d tables headed Line under \"2. Read the log\", want 1", page.Path(), len(tables))
	}
	var want []string
	for _, row := range tables[0].Rows {
		want = append(want, installpages.CodeSpans(row[0])...)
	}
	if len(want) == 0 {
		t.Fatalf("%s's table of log lines lists none", page.Path())
	}

	gh, slack, key := standIns(t, http.StatusOK)
	cfg := fullConfig(t)
	cfg.GitHub.PrivateKey = config.NewSecret(key)
	logs := &messageLog{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- start(ctx, slog.New(logs), "dev", cfg, gh, slack) }()

	// Wait until every line is logged, PullCue stops, or long enough has
	// passed for a healthy start against the stand-ins.
	stopped := false
	deadline := time.After(10 * time.Second)
wait:
	for missingInOrder(logs.messages(), want) >= 0 {
		select {
		case err := <-done:
			t.Logf("PullCue stopped: %v", err)
			stopped = true
			break wait
		case <-deadline:
			break wait
		case <-time.After(10 * time.Millisecond):
		}
	}
	cancel()
	if !stopped {
		if err := <-done; err != nil {
			t.Logf("PullCue stopped: %v", err)
		}
	}

	msgs := logs.messages()
	if i := missingInOrder(msgs, want); i >= 0 {
		after := "the start"
		if i > 0 {
			after = fmt.Sprintf("%q", want[i-1])
		}
		t.Errorf("%s lists %q as line %d of a healthy start, and a healthy start of PullCue does not log it after %s. It logged, in order:\n  %s",
			page.Path(), want[i], i+1, after, strings.Join(msgs, "\n  "))
	}
}
