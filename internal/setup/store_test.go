// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package setup

import (
	"context"
	"errors"
	"html"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/githubapp"
)

const (
	testFile = "the file /var/lib/pullcue/pullcue.db"
	// storeHeading is how the home heads its section on the data store.
	storeHeading = "<h2>Data store</h2>"
)

// opens is a Store.Open that always succeeds.
func opens(context.Context) (Progress, error) { return &fakeProgress{}, nil }

// storePart is the part of the setup home that is about the data store.
func storePart(t *testing.T, page string) string {
	t.Helper()
	_, part, ok := strings.Cut(page, storeHeading)
	if !ok {
		t.Fatalf("the home has no section on the data store:\n%s", page)
	}
	part, _, _ = strings.Cut(part, "</section>")
	return html.UnescapeString(part)
}

func TestStoreSection(t *testing.T) {
	lost := errors.New("opening the store: the disk is gone.")
	const (
		volume = "The file has to be on a disk that is kept when PullCue is restarted or upgraded. On Kubernetes or in a container, that means a persistent volume."
		change = `<a href="https://pullcue.dev/docs/installation/datastore/#changing-to-another-store" target="_blank" rel="noopener">Change data store</a>`
	)
	tests := []struct {
		name  string
		store Store
		want  []string
		not   []string
	}{
		{"a file", Store{Name: testFile, InFile: true, Open: opens},
			[]string{`<p class="state done">Working</p>`, "PullCue opened its data store, " + testFile + ", and can write to it.", volume},
			[]string{"Cannot be opened", "carry on"}},
		{"memory", Store{Name: "memory", InMemory: true, Open: opens},
			[]string{"Working", "PullCue keeps its data in memory, as <code>PULLCUE_STORE_URL</code> says, and loses it when it stops."},
			[]string{"can write to it", "volume"}},
		{"Firestore", Store{Name: "the database (default) of the Google Cloud project example", Open: opens},
			[]string{"PullCue opened its data store, the database (default) of the Google Cloud project example, and can write to it."},
			[]string{"volume"}},
		{"Postgres", Store{Name: "the database pullcue on the Postgres server db.example.com, as pullcue", Open: opens},
			[]string{"PullCue opened its data store, the database pullcue on the Postgres server db.example.com, as pullcue, and can write to it."},
			[]string{"volume"}},
		{"not open", Store{Name: testFile, InFile: true, Open: func(context.Context) (Progress, error) { return nil, lost }, Err: lost},
			[]string{`<p class="state wrong">Cannot be opened</p>`,
				"PullCue could not open its data store, " + testFile + ": opening the store: the disk is gone.</p>",
				"You can carry on with setup. Until this is fixed, PullCue forgets what was done on this page when it restarts, and it will not start without the setup token.",
				"This page tries again each time it is loaded.", `href="https://pullcue.dev/docs/installation/troubleshooting/"`, "How to fix the data store"},
			[]string{"Working", "volume"}},
		{"no kind of store", Store{Open: func(context.Context) (Progress, error) { return nil, lost }, Err: lost},
			[]string{"PullCue could not open its data store: opening the store: the disk is gone."}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w, _, _ := newWizard(t, Deps{Store: tt.store})
			rec := get(w, signIn(t, w))
			checkHeaders(t, rec)
			part := storePart(t, rec.Body.String())
			for _, s := range append(tt.want, change) {
				if !strings.Contains(part, s) {
					t.Errorf("the section lacks %q:\n%s", s, part)
				}
			}
			for _, s := range tt.not {
				if strings.Contains(part, s) {
					t.Errorf("the section has %q:\n%s", s, part)
				}
			}
			slack, store := strings.Index(rec.Body.String(), "<h2>Slack App</h2>"), strings.Index(rec.Body.String(), storeHeading)
			if guide := strings.Index(rec.Body.String(), installGuide.Text); slack > store || store > guide {
				t.Error("the section is not between the cards and the link to the install guide")
			}
		})
	}

	w, _, _ := newWizard(t, Deps{})
	if page := get(w, signIn(t, w)).Body.String(); strings.Contains(page, storeHeading) {
		t.Errorf("a wizard with no store has a section on it:\n%s", page)
	}
}

// Only a store that is not open is tried again, and only for someone signed
// in.
func TestStoreOpensLater(t *testing.T) {
	tries, err := 0, errors.New("the file is held by another process")
	w, _, _ := newWizard(t, Deps{Store: Store{Name: testFile, Err: err, Open: func(context.Context) (Progress, error) {
		tries++
		if err != nil {
			return nil, err
		}
		return &fakeProgress{}, nil
	}}})
	get(w, nil)
	if tries != 0 {
		t.Error("the sign-in form tries the store")
	}
	c := signIn(t, w)
	err = errors.New("the file cannot be read")
	if part := storePart(t, get(w, c).Body.String()); !strings.Contains(part, "the file cannot be read") {
		t.Errorf("the section does not give the reason of the latest try:\n%s", part)
	}
	err = nil
	for range 2 {
		if part := storePart(t, get(w, c).Body.String()); !strings.Contains(part, "Working") {
			t.Errorf("the store opened and the section says:\n%s", part)
		}
	}
	if tries != 2 {
		t.Errorf("%d tries, want 2: a store that is open is not opened again", tries)
	}
}

// Of two pages drawn at once, one can see the store open while the other
// still holds the reason it was not. The store stays open.
func TestStoreOpenStands(t *testing.T) {
	var w *Wizard
	c := (*http.Cookie)(nil)
	outer := true
	w, _, _ = newWizard(t, Deps{Store: Store{Name: testFile, Err: errors.New("held"), Open: func(context.Context) (Progress, error) {
		if !outer {
			return &fakeProgress{}, nil
		}
		outer = false
		get(w, c)
		return nil, errors.New("held")
	}}})
	c = signIn(t, w)
	if part := storePart(t, get(w, c).Body.String()); !strings.Contains(part, "Working") {
		t.Errorf("an older reason replaced the success:\n%s", part)
	}
}

// The halves are checked before the store is tried, in the same time. If
// they use all of it, the home gives the reason of the try before, and not
// that the time ran out.
func TestStoreTriedWithinTheHomesTime(t *testing.T) {
	limit := recheckTimeout
	recheckTimeout = 20 * time.Millisecond
	t.Cleanup(func() { recheckTimeout = limit })
	w, _, _ := newWizard(t, Deps{
		GitHub: allGitHub,
		RecheckGitHub: func(ctx context.Context) githubapp.AppCheck {
			<-ctx.Done()
			return githubapp.AppCheck{Err: ctx.Err()}
		},
		Store: Store{Name: testFile, Err: errors.New("the role is missing"), Open: func(ctx context.Context) (Progress, error) { return nil, ctx.Err() }},
	})
	if part := storePart(t, get(w, signIn(t, w)).Body.String()); !strings.Contains(part, "the role is missing") {
		t.Errorf("the section does not give the reason:\n%s", part)
	}
}
