// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package pass

import (
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/settings"
)

// logged has the passes and the worker write their log to the returned builder.
func (e *env) logged() *strings.Builder {
	var log strings.Builder
	e.log = slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug}))
	e.r = e.runner()
	return &log
}

// takeLines gives the lines written since the last call, from the message on.
func takeLines(log *strings.Builder) []string {
	var out []string
	for line := range strings.Lines(log.String()) {
		_, line, _ = strings.Cut(strings.TrimSpace(line), " msg=")
		out = append(out, regexp.MustCompile(` late=\S+`).ReplaceAllString(line, ""))
	}
	log.Reset()
	return out
}

func wantLines(t *testing.T, when string, log *strings.Builder, want ...string) {
	t.Helper()
	if got := takeLines(log); !slices.Equal(got, want) {
		t.Errorf("%s: logged\n%s\nwant\n%s", when, strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// Every line about a pull request names it in the fields that a webhook's line has
// for it.
func TestPullRequestsInTheLog(t *testing.T) {
	const about = " installation=7 repository=acme/api repository_id=100 pr=5 "
	e := newEnv(t)
	log := e.logged()

	e.gh.set(approvedPR())
	e.event(aboutPR)
	const toAuthor = "delivery=desk to=T1/U42 github_delivery=guid-1 outcome="
	wantLines(t, "an approval", log,
		`"notification queued"`+" key=complete/1"+about+toAuthor+"queued",
		`"notification sent"`+" key=complete/1"+about+toAuthor+"told")

	e.choose(t, func(r *records.PersonRepo) { setBox(r, settings.WorkflowFailed, false) })
	e.gh.set(mergedPR())
	e.event(aboutPR)
	e.event(failedRun(time.Minute))
	wantLines(t, "a workflow that is not ticked", log,
		`"notification skipped"`+" key=workflow_failed"+about+toAuthor+`skipped reason="`+settings.WhyNotTicked+`"`)
}

// What an earlier pass left owed names the webhook of that pass, and not the one whose
// pass puts it in the queue.
func TestAnOwedEntryInTheLog(t *testing.T) {
	e := newEnv(t)
	e.deliver(t, open())
	pr, _ := e.record(t)
	pr.Owed = []records.Entry{{Event: records.EventWorkflowFailed, Key: "run/900", Life: pr.Life, Account: 42, Run: 900, Queued: clock, Happened: clock,
		GitHubDelivery: "guid-owed", QueuePlace: records.QueuePlace{Delivery: desk, Destination: authorDMs, Saved: pr.Saved, PR: ref}}}
	if _, err := e.db.SavePR(ctx, pr); err != nil {
		t.Fatal(err)
	}
	log := e.logged()
	if err := e.handle(aboutPR); err != nil {
		t.Fatal(err)
	}
	wantLines(t, "what was owed", log,
		`"notification queued"`+" key=run/900 installation=7 repository=acme/api repository_id=100 pr=5 delivery=desk to=T1/U42 github_delivery=guid-owed outcome=queued")
}

// A failure that came before its pull request had the commit names the webhook that
// brought the commit.
func TestAnEarlierFailureInTheLog(t *testing.T) {
	const about = " installation=7 repository=acme/api repository_id=100 pr=5 "
	e := newEnv(t)
	log := e.logged()
	e.event(failedOn("aaa"))
	wantLines(t, "a check before its pull request", log)
	e.gh.set(withChecks(requiredFailed))
	if err := e.r.Handle(ctx, githubapp.Delivery{GUID: "guid-2", Event: aboutPR}, e.now); err != nil {
		t.Fatal(err)
	}
	wantLines(t, "the pull request", log, `"notification queued"`+" key=checks_failed"+about+"delivery=desk to=T1/U42 github_delivery=guid-2 outcome=queued")
}

// What waited for labels names the webhook that began the wait.
func TestAWaitForLabelsInTheLog(t *testing.T) {
	const about = " installation=7 repository=acme/api repository_id=100 pr=5 "
	e := newEnv(t)
	log := e.logged()
	e.addRule(t, skipping(rule(chan1, false), "wip"))
	e.gh.set(created(open(), clock))
	e.event(aboutPR)
	wantLines(t, "opened", log, `"a post waits for the labels that a workflow may add"`+about+"until=2026-12-17T15:01:00.000Z github_delivery=guid-1")
	e.waitsOver(t, time.Minute)
	wantLines(t, "once the wait is over", log,
		`"notification queued"`+" key=post"+about+"delivery=desk to="+chan1.ID+" github_delivery=guid-1 outcome=queued",
		`"notification sent"`+" key=post"+about+"delivery=desk to="+chan1.ID+" github_delivery=guid-1 outcome=told")
}

// A pull request that is not there is named by its webhook.
func TestAPullRequestNotFoundInTheLog(t *testing.T) {
	e := newEnv(t)
	log := e.logged()
	if err := e.handle(githubapp.PullRequestEvent{InstallationID: 7, Repository: repoRef, Number: 6}); err != nil {
		t.Fatal(err)
	}
	wantLines(t, "no such pull request", log, `"pull request not found, so nothing to do" installation=7 repository=acme/api repository_id=100 pr=6 github_delivery=guid-1`)
}
