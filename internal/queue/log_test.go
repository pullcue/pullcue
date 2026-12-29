// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package queue

import (
	"context"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/settings"
	"github.com/pullcue/pullcue/internal/store"
)

// logTo has a worker write its log to the returned builder.
func logTo(w *Worker) *strings.Builder {
	var log strings.Builder
	w.Log = slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug}))
	return &log
}

// notifications gives the messages of a log's lines about notifications, from the
// second word on, after their level, and their fields, without what is only in some
// of them.
func notifications(log string) []string {
	var out []string
	for line := range strings.Lines(log) {
		if before, fields, ok := strings.Cut(strings.TrimSpace(line), ` msg="notification `); ok {
			_, level, _ := strings.Cut(before, "level=")
			out = append(out, level+" "+regexp.MustCompile(` (late|err|queued)=("[^"]*"|\S+)`).ReplaceAllString(strings.Replace(fields, `"`, "", 1), ""))
		}
	}
	return out
}

// traced is run with the ID of a webhook.
func traced(id int64) records.Entry {
	e := run(id)
	e.GitHubDelivery = "guid-1"
	return e
}

// Every line about a notification names the pull request in the fields that a
// webhook's line has for it, and the webhook that led to it. Nothing wakes the
// worker here, so it may see the entry only when it next reads the queue.
func TestNotificationsInTheLog(t *testing.T) {
	const (
		named = "installation=7 repository=acme/api repository_id=100 pr="
		bare  = "installation=7 repository_id=100 pr="
		to    = " delivery=fake to=T1/U42 github_delivery=guid-1 outcome="
	)
	for name, tt := range map[string]struct {
		do   func(fx *fixture)
		want []string
	}{
		"told": {func(fx *fixture) {
			fx.queue(fx.forSarah(1, traced(1)))
			fx.wait(readEvery)
		}, []string{"INFO sent key=run/1 " + named + "1" + to + "told"}},
		"refused": {func(fx *fixture) {
			fx.rec.answers(func(_ context.Context, job Job, _ Result) Result { return refuseAll(job, "too long") })
			fx.queue(fx.forSarah(1, traced(1)))
			fx.wait(readEvery)
		}, []string{"WARN refused, and it is not tried again key=run/1 " + named + "1" + to + "refused"}},
		"not told": {func(fx *fixture) {
			fx.changeRepo(func(r *records.PersonRepo) { r.State = records.RepoIgnored })
			fx.queue(fx.forSarah(1, traced(1)))
			fx.wait(readEvery)
		}, []string{"INFO no longer needed key=run/1 " + named + "1" + to + `not_told reason="` + settings.WhyNotOn + `"`}},
		"the record has gone": {func(fx *fixture) {
			fx.queue(fx.forSarah(2, traced(1)))
			fx.wait(readEvery)
		}, []string{"INFO no longer needed key=run/1 " + bare + "2" + to + `not_told reason="` + whyLife + `"`}},
		"expired": {func(fx *fixture) {
			fx.rec.answers(func(_ context.Context, job Job, _ Result) Result { return failAll(job, "HTTP 503") })
			fx.queue(fx.forSarah(1, traced(1)))
			fx.wait(expireAfter + time.Hour)
		}, []string{"ERROR expired, because it could not be sent for 24 hours key=run/1 " + named + "1" + to + "expired"}},
	} {
		t.Run(name, func(t *testing.T) {
			scenario(t, store.NewMemory(), func(fx *fixture) {
				fx.subscribe(fake)
				fx.pr(1, nil)
				w := fx.worker("a")
				log := logTo(w)
				stop := fx.start(w)
				tt.do(fx)
				stop()
				if got := notifications(log.String()); !slices.Equal(got, tt.want) {
					t.Errorf("logged %q\nwant   %q", got, tt.want)
				}
			})
		})
	}
}

// An entry that only had a message to bring up to date was no notification that
// is now missing, so its line does not say so.
func TestRefusedEditInTheLog(t *testing.T) {
	scenario(t, store.NewMemory(), func(fx *fixture) {
		fx.subscribe(fake)
		fx.pr(1, nil)
		fx.rec.answers(func(_ context.Context, job Job, _ Result) Result {
			res := refuseAll(job, "message_not_found")
			res.Items[0].EditOnly = true
			return res
		})
		fx.queue(fx.forSarah(1, traced(1)))
		w := fx.worker("a")
		log := logTo(w)
		stop := fx.start(w)
		fx.wait(readEvery)
		stop()
		got := log.String()
		if !strings.Contains(got, `level=WARN msg="the change of a message was refused" key=run/1`) || strings.Contains(got, `outcome=refused`) {
			t.Errorf("logged %s", got)
		}
	})
}
