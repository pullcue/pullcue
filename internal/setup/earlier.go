// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package setup

import (
	"context"
	"maps"
	"slices"
	"time"

	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
)

// retire records that the GitHub App prev, which PullCue held until now, still
// exists, and that another one with the ID next replaces it. run is the app
// created in this run, if prev is that one: PullCue keeps its client while it
// still holds the key. The caller holds w.mu.
func (w *Wizard) retire(run *createdApp, prev *records.SetupGitHubApp, next int64) {
	replaced := w.replacedApp(prev, next)
	if replaced == nil {
		return
	}
	w.setEarlier(joinEarlier(next, replaced, w.progress.EarlierGitHubApps))
	if run != nil && run.app.ID == prev.ID && run.client != nil && w.d.Now().Before(run.at.Add(heldFor)) {
		if w.earlierRuns == nil {
			w.earlierRuns = make(map[int64]earlierRun)
		}
		// Only the client is kept, which holds the key until the hour has
		// passed. The app's other credentials are not.
		w.earlierRuns[prev.ID] = earlierRun{client: run.client, until: run.at.Add(heldFor)}
	}
}

// replacedApp is the GitHub App prev as an earlier app, once the one with the ID
// next has replaced it. It is empty if there is nothing to keep: no app, the same
// app, or one that GitHub said it does not know, also if it said so of the stored
// variables' app and that is the one. The caller holds w.mu.
func (w *Wizard) replacedApp(prev *records.SetupGitHubApp, next int64) []records.SetupEarlierApp {
	if prev == nil || prev.ID == next || prev.Deleted {
		return nil
	}
	if c := w.github; c != nil && c.AppID == prev.ID && c.NoSuchApp() {
		return nil
	}
	return []records.SetupEarlierApp{{ID: prev.ID, Name: prev.Name, Slug: prev.Slug, Owner: prev.Owner, CreatedAt: prev.CreatedAt}}
}

// joinEarlier puts lists of earlier apps, the newest first, into one: each app
// once, without the one with the ID current, and no more than are kept.
func joinEarlier(current int64, lists ...[]records.SetupEarlierApp) []records.SetupEarlierApp {
	seen := map[int64]bool{current: true}
	var joined []records.SetupEarlierApp
	for _, e := range slices.Concat(lists...) {
		if !seen[e.ID] {
			seen[e.ID] = true
			joined = append(joined, e)
		}
	}
	return joined[:min(len(joined), records.EarlierAppsKept)]
}

// earlierRun is what PullCue keeps of an app created in this run and replaced:
// a client that calls GitHub as the app, until its key must go.
type earlierRun struct {
	client *githubapp.App
	until  time.Time
}

// dropEarlierRuns lets go of the clients whose hour has passed. The caller
// holds w.mu.
func (w *Wizard) dropEarlierRuns(now time.Time) {
	for id, r := range w.earlierRuns {
		if !now.Before(r.until) {
			delete(w.earlierRuns, id)
		}
	}
}

// checkEarlier asks GitHub, as each earlier app whose key PullCue still holds,
// whether it still knows the app, and keeps that it does not. After the key
// is gone, which is at most an hour after the app was created, PullCue cannot
// tell: GitHub shows a private app to nobody without its credentials. exist has
// the ID of each app that GitHub says it knows. The caller bounds ctx.
func (w *Wizard) checkEarlier(ctx context.Context) (exist map[int64]bool) {
	w.mu.Lock()
	w.dropEarlierRuns(w.d.Now())
	asked := maps.Clone(w.earlierRuns)
	w.mu.Unlock()
	exist = make(map[int64]bool)
	changed := false
	for id, run := range asked {
		if _, err := run.client.Registration(ctx); !githubapp.IsNotFound(err) {
			if err == nil {
				exist[id] = true
			}
			continue
		}
		w.mu.Lock()
		delete(w.earlierRuns, id)
		w.markEarlierDeleted(id)
		w.mu.Unlock()
		changed = true
	}
	if changed {
		w.keepProgress(ctx)
	}
	return exist
}

// markEarlierDeleted keeps that GitHub knows no earlier app with this ID. The
// caller holds w.mu.
func (w *Wizard) markEarlierDeleted(id int64) {
	earlier := slices.Clone(w.progress.EarlierGitHubApps)
	for n := range earlier {
		if earlier[n].ID == id {
			earlier[n].Deleted = true
		}
	}
	w.setEarlier(earlier)
}

// earlierApp is an earlier GitHub App that has not been deleted as far as PullCue
// knows, as a page says it.
type earlierApp struct {
	// Exists is whether GitHub has just said that it knows the app. If not,
	// PullCue could not ask.
	Exists bool
	// App is its name, linked to where it is deleted on GitHub.
	App link
	On  string
}

// earlierApps lists the earlier GitHub Apps that GitHub has not said are
// gone, newest first, except the one the stored variables name, which is in
// use. It first asks about those whose key PullCue holds.
func (w *Wizard) earlierApps(ctx context.Context) []earlierApp {
	exist := w.checkEarlier(ctx)
	var inUse int64
	if gc, _ := w.checks(); gc != nil {
		inUse = gc.AppID
	}
	w.mu.Lock()
	kept := slices.Clone(w.progress.EarlierGitHubApps)
	w.mu.Unlock()
	var out []earlierApp
	for _, e := range kept {
		if e.Deleted || e.ID == inUse {
			continue
		}
		settings := w.rememberedSettings(ctx, &records.SetupGitHubApp{Owner: e.Owner, Slug: e.Slug}, false)
		if settings == "" {
			settings = appPage(w.d.GitHubWeb, e.Slug)
		}
		out = append(out, earlierApp{Exists: exist[e.ID], App: link{URL: settings, Text: appName(e.Name, e.Slug), Away: true}, On: day(e.CreatedAt)})
	}
	return out
}
