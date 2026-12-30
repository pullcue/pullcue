// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/status"
	"github.com/pullcue/pullcue/internal/store"
)

var uninstallNow = time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)

// testUninstaller returns an uninstaller that writes to a store in memory and
// logs to nowhere.
func testUninstaller(t *testing.T, gh *githubapp.App) *uninstaller {
	t.Helper()
	return newUninstaller(gh, records.New(store.NewMemory()), io.Discard)
}

// newUninstaller returns an uninstaller over a store, logging to w.
func newUninstaller(gh *githubapp.App, db *records.DB, w io.Writer) *uninstaller {
	return &uninstaller{gh: gh, db: db, now: func() time.Time { return uninstallNow },
		log: slog.New(slog.NewTextHandler(w, nil))}
}

// foreignGitHub stands in for GitHub where the app's owner can change and
// every uninstall is counted. Its fields are read and written under mu.
type foreignGitHub struct {
	mu       sync.Mutex
	owner    string
	ownerErr bool
	// installs are the installations, by ID, as JSON.
	installs map[string]string
	// gone are the installations already uninstalled.
	gone    map[string]bool
	deleted []string
	// failDelete are the installations whose uninstall fails, and "*" is
	// every one.
	failDelete map[string]bool
	// deleteAnswers, if set, is the status each DELETE gets in turn, before
	// the real behaviour.
	deleteAnswers []int
	// ownerReads counts the reads of the app's registration.
	ownerReads int
	// installReads counts the reads of one installation.
	installReads int
}

func (f *foreignGitHub) set(change func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change()
}

func (f *foreignGitHub) deletedIDs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.deleted)
}

func accountJSON(id int, login string) string {
	return fmt.Sprintf(`{"id":%d,"login":%q,"type":"Organization"}`, id, login)
}

func installJSON(id int, account string) string {
	return fmt.Sprintf(`{"id":%d,"account":%s}`, id, account)
}

var strangerJSON = accountJSON(66, "stranger")

func newForeignGitHub(t *testing.T, owner string, installs map[string]string) (*foreignGitHub, *githubapp.App) {
	t.Helper()
	f := &foreignGitHub{owner: owner, installs: installs, gone: map[string]bool{}, failDelete: map[string]bool{}}
	return f, ownedAppOn(t, func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		const prefix = "/app/installations/"
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/app":
			f.ownerReads++
			if f.ownerErr {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			_, _ = io.WriteString(w, `{"slug":"pullcue","owner":`+f.owner+`}`)
		case r.Method == http.MethodGet && r.URL.Path == "/app/hook/deliveries":
			_, _ = io.WriteString(w, "[]")
		case r.Method == http.MethodGet && r.URL.Path == "/apps/pullcue":
			w.WriteHeader(http.StatusNotFound) // private
		case r.Method == http.MethodGet && r.URL.Path == "/app/installations":
			var all []string
			for _, id := range slices.Sorted(maps.Keys(f.installs)) {
				if !f.gone[id] {
					all = append(all, f.installs[id])
				}
			}
			_, _ = io.WriteString(w, "["+strings.Join(all, ",")+"]")
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, prefix):
			f.installReads++
			id := strings.TrimPrefix(r.URL.Path, prefix)
			if body, ok := f.installs[id]; ok && !f.gone[id] {
				_, _ = io.WriteString(w, body)
				return
			}
			w.WriteHeader(http.StatusNotFound)
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, prefix):
			id := strings.TrimPrefix(r.URL.Path, prefix)
			switch {
			case len(f.deleteAnswers) > 0:
				code := f.deleteAnswers[0]
				f.deleteAnswers = f.deleteAnswers[1:]
				w.WriteHeader(code)
			case f.failDelete[id] || f.failDelete["*"]:
				w.WriteHeader(http.StatusInternalServerError)
			case f.gone[id] || f.installs[id] == "":
				w.WriteHeader(http.StatusNotFound)
			default:
				f.gone[id] = true
				f.deleted = append(f.deleted, id)
				w.WriteHeader(http.StatusNoContent)
			}
		default:
			t.Errorf("GitHub: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
}

// installedOn is the webhook that says the app was installed on an account.
func installedOn(account githubapp.UserRef, installation int64) githubapp.Delivery {
	return githubapp.Delivery{GUID: "g", From: account, Event: githubapp.InstallationEvent{Action: "created", InstallationID: installation}}
}

var (
	stranger = githubapp.UserRef{ID: 66, Login: "stranger", Type: "Organization"}
	owner    = githubapp.UserRef{ID: 370073078, Login: "pullcue", Type: "Organization"}
)

// counting is a handler that counts its calls.
func counting(n *int) eventHandler {
	return func(context.Context, githubapp.Delivery, time.Time) error { *n++; return nil }
}

// The same webhook arriving again, as a redelivery does, uninstalls once: one
// accepted call, one Warn line that names both accounts, one record.
func TestWebhookFromAnotherAccountUninstalls(t *testing.T) {
	f, gh := newForeignGitHub(t, orgOwner, map[string]string{"8": installJSON(8, strangerJSON)})
	var logs bytes.Buffer
	gone := newUninstaller(gh, records.New(store.NewMemory()), &logs)
	called := 0
	h := servedOnly(quietLog(), gh, gone, counting(&called))

	for range 3 {
		if err := h(t.Context(), installedOn(stranger, 8), uninstallNow); !errors.Is(err, githubapp.ErrIgnored) {
			t.Errorf("err = %v, want ErrIgnored", err)
		}
	}
	if called != 0 {
		t.Errorf("the handler was called %d times", called)
	}
	if got := f.deletedIDs(); !slices.Equal(got, []string{"8"}) {
		t.Errorf("uninstalled %v, want [8] once", got)
	}
	u, found, err := gone.db.Uninstalled(t.Context(), 8)
	if err != nil || !found || u.Login != "stranger" || u.AccountID != 66 || !u.At.Equal(uninstallNow) {
		t.Errorf("record %+v, %v, %v", u, found, err)
	}
	if n := strings.Count(logs.String(), "level=WARN"); n != 1 {
		t.Errorf("%d Warn lines, want 1:\n%s", n, &logs)
	}
	for _, want := range []string{"uninstalled from an account that does not own it, because PullCue serves only", "account=stranger", "installation=8", "owner=pullcue"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("the log lacks %q:\n%s", want, &logs)
		}
	}
}

// Two copies of PullCue receive the same webhook at once. GitHub accepts one
// call, so one logs it and writes the record.
func TestTwoCopiesUninstallOnce(t *testing.T) {
	f, gh := newForeignGitHub(t, orgOwner, map[string]string{"8": installJSON(8, strangerJSON)})
	db := records.New(store.NewMemory())
	var logs [2]bytes.Buffer
	var wg sync.WaitGroup
	for i := range 2 {
		h := servedOnly(quietLog(), gh, newUninstaller(gh, db, &logs[i]), counting(new(int)))
		wg.Go(func() {
			if err := h(t.Context(), installedOn(stranger, 8), uninstallNow); !errors.Is(err, githubapp.ErrIgnored) {
				t.Errorf("copy %d: err = %v", i, err)
			}
		})
	}
	wg.Wait()
	if got := f.deletedIDs(); len(got) != 1 {
		t.Errorf("uninstalled %v, want one call accepted", got)
	}
	if n := strings.Count(logs[0].String()+logs[1].String(), "level=WARN"); n != 1 {
		t.Errorf("%d Warn lines between the copies, want 1", n)
	}
	if _, found, _ := db.Uninstalled(t.Context(), 8); !found {
		t.Error("no record")
	}
}

func TestWebhookFromTheOwnerUninstallsNothing(t *testing.T) {
	f, gh := newForeignGitHub(t, orgOwner, map[string]string{"7": installJSON(7, accountJSON(370073078, "pullcue"))})
	called := 0
	h := servedOnly(quietLog(), gh, testUninstaller(t, gh), counting(&called))
	if err := h(t.Context(), installedOn(owner, 7), uninstallNow); err != nil || called != 1 {
		t.Errorf("err %v, handler called %d times", err, called)
	}
	if got := f.deletedIDs(); len(got) != 0 {
		t.Errorf("uninstalled %v", got)
	}
}

// The webhook's account is not trusted for the decision: the installation is
// read from GitHub. Here the webhook claims a foreign account for the
// owner's own installation.
func TestInstallationDecidesNotTheWebhook(t *testing.T) {
	f, gh := newForeignGitHub(t, orgOwner, map[string]string{"7": installJSON(7, accountJSON(370073078, "pullcue"))})
	called := 0
	h := servedOnly(quietLog(), gh, testUninstaller(t, gh), counting(&called))
	if err := h(t.Context(), installedOn(stranger, 7), uninstallNow); err != nil || called != 1 {
		t.Errorf("err %v, handler called %d times", err, called)
	}
	if got := f.deletedIDs(); len(got) != 0 {
		t.Errorf("uninstalled %v", got)
	}
}

// An enterprise's app can be installed only on the enterprise's own
// organisations, so every account is served.
func TestEnterpriseAppUninstallsNothing(t *testing.T) {
	f, gh := newForeignGitHub(t, enterpriseOwner, map[string]string{"8": installJSON(8, strangerJSON)})
	gone := testUninstaller(t, gh)
	called := 0
	if err := servedOnly(quietLog(), gh, gone, counting(&called))(t.Context(), installedOn(stranger, 8), uninstallNow); err != nil || called != 1 {
		t.Errorf("err %v, handler called %d times", err, called)
	}
	if err := gone.sweep(t.Context()); err != nil {
		t.Error(err)
	}
	if got := f.deletedIDs(); len(got) != 0 {
		t.Errorf("uninstalled %v", got)
	}
}

// When GitHub cannot say who owns the app, nothing is uninstalled and the
// webhook fails, so that it is asked for again.
func TestNothingUninstalledWhenTheOwnerIsUnknown(t *testing.T) {
	f, gh := newForeignGitHub(t, orgOwner, map[string]string{"8": installJSON(8, strangerJSON)})
	gone := testUninstaller(t, gh)
	if _, err := gh.Registration(t.Context()); err != nil { // startup
		t.Fatal(err)
	}
	f.set(func() { f.ownerErr = true })
	h := servedOnly(quietLog(), gh, gone, counting(new(int)))
	if err := h(t.Context(), installedOn(stranger, 8), uninstallNow); err == nil || errors.Is(err, githubapp.ErrIgnored) {
		t.Errorf("webhook err = %v, want a failure", err)
	}
	if err := gone.sweep(t.Context()); err == nil {
		t.Error("the sweep did not fail")
	}
	if got := f.deletedIDs(); len(got) != 0 {
		t.Errorf("uninstalled %v", got)
	}
}

// The app was transferred after PullCue started. The account that owns it now
// is served, and the webhook that says it installed the app is handled. The old owner's installation is not
// served: it is uninstalled, by a webhook and by the sweep.
func TestTransferredApp(t *testing.T) {
	f, gh := newForeignGitHub(t, orgOwner, map[string]string{
		"7": installJSON(7, accountJSON(370073078, "pullcue")),
		"9": installJSON(9, accountJSON(99, "acme")),
		"6": installJSON(6, accountJSON(370073078, "pullcue")),
	})
	gone := testUninstaller(t, gh)
	if _, err := gh.Registration(t.Context()); err != nil { // startup
		t.Fatal(err)
	}
	f.set(func() { f.owner = otherOwner }) // acme, ID 99
	acme := githubapp.UserRef{ID: 99, Login: "acme", Type: "Organization"}
	called := 0
	h := servedOnly(quietLog(), gh, gone, counting(&called))
	if err := h(t.Context(), installedOn(acme, 9), uninstallNow); err != nil || called != 1 {
		t.Errorf("the new owner's webhook: err %v, handler called %d times, want it handled", err, called)
	}
	if got := f.deletedIDs(); len(got) != 0 {
		t.Fatalf("uninstalled %v", got)
	}
	if err := h(t.Context(), installedOn(owner, 7), uninstallNow); !errors.Is(err, githubapp.ErrIgnored) {
		t.Errorf("the old owner's webhook: err %v", err)
	}
	if err := gone.sweep(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := f.deletedIDs(); !slices.Equal(got, []string{"7", "6"}) {
		t.Errorf("uninstalled %v, want the old owner's two installations", got)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.gone["9"] {
		t.Error("the new owner's installation was uninstalled")
	}
}

// A webhook that says an installation was deleted has nothing to uninstall. It is
// handled whoever it is from, so that what PullCue stored for an old owner goes.
func TestDeletedInstallationIsNotUninstalledAgain(t *testing.T) {
	f, gh := newForeignGitHub(t, orgOwner, map[string]string{"8": installJSON(8, strangerJSON)})
	called := 0
	h := servedOnly(quietLog(), gh, testUninstaller(t, gh), counting(&called))
	d := githubapp.Delivery{From: stranger, Event: githubapp.InstallationEvent{Action: "deleted", InstallationID: 8}}
	if err := h(t.Context(), d, uninstallNow); err != nil || called != 1 {
		t.Errorf("err %v, handler called %d times", err, called)
	}
	if got := f.deletedIDs(); len(got) != 0 {
		t.Errorf("uninstalled %v", got)
	}
}

// The sweep tries every installation, and returns the errors together.
func TestSweepTriesEveryInstallation(t *testing.T) {
	f, gh := newForeignGitHub(t, orgOwner, map[string]string{
		"7":  installJSON(7, accountJSON(370073078, "pullcue")),
		"8":  installJSON(8, strangerJSON),
		"10": installJSON(10, accountJSON(67, "other")),
		"11": installJSON(11, accountJSON(68, "third")),
	})
	f.failDelete["8"] = true
	gone := testUninstaller(t, gh)
	err := gone.sweep(t.Context())
	if err == nil || !strings.Contains(err.Error(), "stranger") {
		t.Errorf("sweep err = %v, want the failure for stranger", err)
	}
	if got := f.deletedIDs(); !slices.Equal(got, []string{"10", "11"}) {
		t.Errorf("uninstalled %v, want [10 11] despite the failure", got)
	}
}

func installedRequest(a *App, query string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	a.Handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/github/installed"+query, nil))
	return w
}

// The person who installed the app on another account is told, and the
// installation is gone even though its webhook has not arrived.
func TestInstalledPageUninstalls(t *testing.T) {
	f, gh := newForeignGitHub(t, orgOwner, map[string]string{"8": installJSON(8, strangerJSON)})
	a := testAppOn(t, gh)
	for i := range 2 {
		w := installedRequest(a, "?installation_id=8&setup_action=install")
		body := w.Body.String()
		if w.Code != http.StatusOK ||
			!strings.Contains(body, "PullCue doesn&#39;t support multiple organisations for one PullCue installation, and will now uninstall itself from stranger.") ||
			!strings.Contains(body, "This PullCue serves pullcue, which owns the GitHub App.") ||
			!strings.Contains(body, "If this account and the one that owns the GitHub App are organisations of one GitHub enterprise") || !strings.Contains(body, "/github-app-manual/") {
			t.Errorf("request %d: %d\n%s", i, w.Code, body)
		}
	}
	if got := f.deletedIDs(); !slices.Equal(got, []string{"8"}) {
		t.Errorf("uninstalled %v, want [8] once", got)
	}
}

// The webhook came first: the record is there, and the page names the
// account without asking GitHub to remove anything.
func TestInstalledPageAfterTheWebhook(t *testing.T) {
	f, gh := newForeignGitHub(t, orgOwner, map[string]string{"8": installJSON(8, strangerJSON)})
	a := testAppOn(t, gh)
	h := servedOnly(quietLog(), gh, a.uninstall, counting(new(int)))
	if err := h(t.Context(), installedOn(stranger, 8), uninstallNow); !errors.Is(err, githubapp.ErrIgnored) {
		t.Fatal(err)
	}
	if w := installedRequest(a, "?installation_id=8"); !strings.Contains(w.Body.String(), "uninstall itself from stranger") {
		t.Errorf("the page does not name the account:\n%s", w.Body)
	}
	if got := f.deletedIDs(); len(got) != 1 {
		t.Errorf("uninstalled %v, want once", got)
	}
}

// For a number that is not an installation on another account, the page is
// the usual one, and what the number says is never shown.
func TestInstalledPageForOtherNumbers(t *testing.T) {
	f, gh := newForeignGitHub(t, orgOwner, map[string]string{"1": installJSON(1, accountJSON(370073078, "pullcue"))})
	a := testAppOn(t, gh)
	for _, q := range []string{"", "?installation_id=", "?installation_id=-3", "?installation_id=abc<b>", "?installation_id=99", "?installation_id=1"} {
		w := installedRequest(a, q)
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "PullCue is installed") || strings.Contains(w.Body.String(), "<b>") {
			t.Errorf("%q: %d\n%s", q, w.Code, w.Body)
		}
	}
	// GitHub cannot be asked: the usual page, and nothing removed.
	f.set(func() { f.ownerErr = true; f.installs["8"] = installJSON(8, strangerJSON) })
	if w := installedRequest(a, "?installation_id=8"); !strings.Contains(w.Body.String(), "PullCue is installed") {
		t.Errorf("GitHub down:\n%s", w.Body)
	}
	if got := f.deletedIDs(); len(got) != 0 {
		t.Errorf("uninstalled %v", got)
	}
}

// An installation that names no account ID is left alone, whoever owns the
// app.
func TestInstallationWithoutAnAccountIDIsLeftAlone(t *testing.T) {
	f, gh := newForeignGitHub(t, orgOwner, map[string]string{"8": installJSON(8, `{"login":"nobody","type":"Organization"}`)})
	gone := testUninstaller(t, gh)
	if err := gone.sweep(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := f.deletedIDs(); len(got) != 0 {
		t.Errorf("uninstalled %v", got)
	}
}

// With many installations that PullCue serves, as an enterprise's app has, a
// sweep reads the owner once and not for each.
func TestSweepReadsTheOwnerOnceForServedInstallations(t *testing.T) {
	installs := map[string]string{}
	for i := 1; i <= 40; i++ {
		installs[strconv.Itoa(i)] = installJSON(i, accountJSON(1000+i, fmt.Sprintf("org%d", i)))
	}
	f, gh := newForeignGitHub(t, enterpriseOwner, installs)
	if err := testUninstaller(t, gh).sweep(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ownerReads != 1 || len(f.deleted) != 0 {
		t.Errorf("the owner was read %d times and %v uninstalled, want 1 and none", f.ownerReads, f.deleted)
	}
}

// The owner is read again before each removal, not once for all.
func TestSweepReadsTheOwnerBeforeEachRemoval(t *testing.T) {
	f, gh := newForeignGitHub(t, orgOwner, map[string]string{
		"8": installJSON(8, strangerJSON), "9": installJSON(9, accountJSON(67, "other")),
	})
	if err := testUninstaller(t, gh).sweep(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ownerReads != 3 || len(f.deleted) != 2 {
		t.Errorf("the owner was read %d times and %v uninstalled, want 3 reads and 2 removals", f.ownerReads, f.deleted)
	}
}

// The webhook's call removed the installation first, and no record has been
// written yet. The installer's page still names the account.
func TestInstalledPageWhenAnotherCallWon(t *testing.T) {
	f, gh := newForeignGitHub(t, orgOwner, map[string]string{"8": installJSON(8, strangerJSON)})
	f.deleteAnswers = []int{http.StatusNotFound}
	a := testAppOn(t, gh)
	w := installedRequest(a, "?installation_id=8")
	if !strings.Contains(w.Body.String(), "uninstall itself from stranger") || !strings.Contains(w.Body.String(), "serves pullcue") {
		t.Errorf("the page does not name the account:\n%s", w.Body)
	}
}

// A webhook that names no account is decided as any other, from what GitHub says
// of the installation. An early version uninstalled the owner's own here.
func TestWebhookWithoutAnAccount(t *testing.T) {
	f, gh := newForeignGitHub(t, orgOwner, map[string]string{
		"7": installJSON(7, accountJSON(370073078, "pullcue")), "8": installJSON(8, strangerJSON)})
	called := 0
	h := servedOnly(quietLog(), gh, testUninstaller(t, gh), counting(&called))
	if err := h(t.Context(), installedOn(githubapp.UserRef{}, 7), uninstallNow); err != nil || called != 1 {
		t.Errorf("the owner's: err %v, handler called %d times", err, called)
	}
	for _, id := range []int64{0, 99} {
		if err := h(t.Context(), installedOn(githubapp.UserRef{}, id), uninstallNow); !errors.Is(err, githubapp.ErrIgnored) {
			t.Errorf("installation %d: err %v", id, err)
		}
	}
	if got := f.deletedIDs(); len(got) != 0 {
		t.Errorf("uninstalled %v", got)
	}
	if err := h(t.Context(), installedOn(githubapp.UserRef{}, 8), uninstallNow); !errors.Is(err, githubapp.ErrIgnored) {
		t.Errorf("the stranger's: err %v", err)
	}
	if got := f.deletedIDs(); !slices.Equal(got, []string{"8"}) {
		t.Errorf("uninstalled %v, want [8]", got)
	}
}

// Every other webhook from another account is ignored and leads to no call to
// GitHub: the timer finds the installation.
func TestOtherWebhooksUninstallNothing(t *testing.T) {
	gh := ownedApp(t, orgOwner, nil) // any call but the owner's fails the test
	h := servedOnly(quietLog(), gh, testUninstaller(t, gh), counting(new(int)))
	for _, e := range []githubapp.Event{githubapp.PullRequestEvent{InstallationID: 8}, githubapp.CheckRunEvent{InstallationID: 8},
		githubapp.InstallationRepositoriesEvent{InstallationID: 8}, githubapp.OrganizationEvent{InstallationID: 8}} {
		if err := h(t.Context(), githubapp.Delivery{From: stranger, Event: e}, uninstallNow); !errors.Is(err, githubapp.ErrIgnored) {
			t.Errorf("%T: err %v", e, err)
		}
	}
}

// The webhook is not asked for again when the uninstall fails, since the timer
// tries again. It is ignored, with a warning, and there is no record.
func TestFailedUninstallIgnoresTheWebhook(t *testing.T) {
	f, gh := newForeignGitHub(t, orgOwner, map[string]string{"8": installJSON(8, strangerJSON)})
	f.failDelete["*"] = true
	var logs bytes.Buffer
	gone := testUninstaller(t, gh)
	h := servedOnly(slog.New(slog.NewTextHandler(&logs, nil)), gh, gone, counting(new(int)))
	if err := h(t.Context(), installedOn(stranger, 8), uninstallNow); !errors.Is(err, githubapp.ErrIgnored) {
		t.Errorf("err = %v, want ErrIgnored", err)
	}
	if !strings.Contains(logs.String(), "level=WARN") || !strings.Contains(logs.String(), "stranger") {
		t.Errorf("log: %s", &logs)
	}
	if _, found, _ := gone.db.Uninstalled(t.Context(), 8); found {
		t.Error("a record was written for an installation that is still there")
	}
	f.set(func() { delete(f.failDelete, "*") })
	if err := gone.sweep(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := f.deletedIDs(); !slices.Equal(got, []string{"8"}) {
		t.Errorf("uninstalled %v, want [8]", got)
	}
}

// GitHub answers 404 to the removal when someone else got there first: no log
// line and no record.
func TestAlreadyGoneLeavesNoTrace(t *testing.T) {
	f, gh := newForeignGitHub(t, orgOwner, map[string]string{"8": installJSON(8, strangerJSON)})
	f.deleteAnswers = []int{http.StatusNotFound}
	var logs bytes.Buffer
	gone := newUninstaller(gh, records.New(store.NewMemory()), &logs)
	if _, o, err := gone.remove(t.Context(), 8); err != nil || o != foreign {
		t.Errorf("outcome %v, err %v", o, err)
	}
	if _, found, _ := gone.db.Uninstalled(t.Context(), 8); found || logs.Len() > 0 {
		t.Errorf("record %v, log: %s", found, &logs)
	}
}

// An owner that GitHub does not name fully, or that has the marks of both an
// account and an enterprise, removes nothing.
func TestNothingUninstalledForAnUnclearOwner(t *testing.T) {
	for _, o := range []string{
		`{"login":"pullcue","type":"Organization"}`,
		`{"id":5,"type":"Organization"}`,
		`{"id":5,"login":"acme-ent","slug":"acme-ent","type":"Organization"}`,
	} {
		f, gh := newForeignGitHub(t, o, map[string]string{"8": installJSON(8, strangerJSON)})
		gone := testUninstaller(t, gh)
		if err := gone.sweep(t.Context()); err == nil {
			t.Errorf("%s: the sweep did not fail", o)
		}
		if _, o, err := gone.remove(t.Context(), 8); err == nil || o != nothing {
			t.Errorf("outcome %v, err %v", o, err)
		}
		if got := f.deletedIDs(); len(got) != 0 {
			t.Errorf("%s: uninstalled %v", o, got)
		}
	}
	// One with neither a type nor a slug is not an account, so nothing is
	// removed either.
	for _, o := range []string{`{}`, `null`, `{"id":5,"type":"Enterprise","slug":"acme-ent"}`} {
		f, gh := newForeignGitHub(t, o, map[string]string{"8": installJSON(8, strangerJSON)})
		if err := testUninstaller(t, gh).sweep(t.Context()); err != nil {
			t.Errorf("%s: %v", o, err)
		}
		if got := f.deletedIDs(); len(got) != 0 {
			t.Errorf("%s: uninstalled %v", o, got)
		}
	}
}

// PullCue as it is built uninstalls on a webhook, and on a timer from its start.
func TestBuildUninstallsFromOtherAccounts(t *testing.T) {
	f, gh := newForeignGitHub(t, orgOwner, map[string]string{
		"3": installJSON(3, strangerJSON),
		"4": installJSON(4, accountJSON(67, "other")),
		"7": installJSON(7, accountJSON(370073078, "pullcue")),
	})
	a := testAppOn(t, gh)
	body := []byte(`{"action":"created","installation":{"id":3,"account":` + strangerJSON + `}}`)
	w := httptest.NewRecorder()
	a.Handler.ServeHTTP(w, webhookRequest("installation", body))
	if w.Code != http.StatusOK {
		t.Errorf("status %d", w.Code)
	}
	if got := f.deletedIDs(); !slices.Equal(got, []string{"3"}) {
		t.Errorf("after the webhook uninstalled %v, want [3]", got)
	}
	i := slices.IndexFunc(a.timers(), func(tm timer) bool { return tm.what == "uninstalling from other accounts" })
	if i < 0 {
		t.Fatal("no timer")
	}
	if err := a.timers()[i].first(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := f.deletedIDs(); !slices.Equal(got, []string{"3", "4"}) {
		t.Errorf("after the timer uninstalled %v, want [3 4]", got)
	}
}

// Anyone can open the page after installing, so it asks GitHub a few times a
// minute at most. An installation with a record is named all the same.
func TestInstalledPageAsksGitHubSeldom(t *testing.T) {
	f, gh := newForeignGitHub(t, orgOwner, map[string]string{"8": installJSON(8, strangerJSON), "9": installJSON(9, accountJSON(67, "other"))})
	a := testAppOn(t, gh)
	now := uninstallNow
	a.now = func() time.Time { return now }
	installedRequest(a, "?installation_id=8")
	for n := range 3 * installedChecks {
		installedRequest(a, fmt.Sprintf("?installation_id=%d", 100+n))
	}
	if w := installedRequest(a, "?installation_id=9"); !strings.Contains(w.Body.String(), "PullCue is installed") {
		t.Errorf("past the limit:\n%s", w.Body)
	}
	if w := installedRequest(a, "?installation_id=8"); !strings.Contains(w.Body.String(), "uninstall itself from stranger") {
		t.Errorf("past the limit, with a record:\n%s", w.Body)
	}
	f.mu.Lock()
	reads := f.installReads
	f.mu.Unlock()
	if reads != installedChecks {
		t.Errorf("GitHub was asked about %d installations, want %d", reads, installedChecks)
	}
	now = now.Add(time.Minute)
	if w := installedRequest(a, "?installation_id=9"); !strings.Contains(w.Body.String(), "uninstall itself from other") {
		t.Errorf("a minute later:\n%s", w.Body)
	}
}

// An installation of an enterprise's app that a webhook or a browser names stays,
// also when PullCue still holds the organisation that owned the app before.
func TestEnterpriseInstallationNamedByABrowserStays(t *testing.T) {
	for _, before := range []string{enterpriseOwner, orgOwner} {
		f, gh := newForeignGitHub(t, before, map[string]string{"8": installJSON(8, strangerJSON)})
		a := testAppOn(t, gh)
		if _, err := gh.Registration(t.Context()); err != nil {
			t.Fatal(err)
		}
		f.set(func() { f.owner = enterpriseOwner })
		if _, o, err := a.uninstall.remove(t.Context(), 8); err != nil || o != served {
			t.Errorf("outcome %v, err %v", o, err)
		}
		if w := installedRequest(a, "?installation_id=8"); !strings.Contains(w.Body.String(), "PullCue is installed") {
			t.Errorf("the page:\n%s", w.Body)
		}
		if got := f.deletedIDs(); len(got) != 0 {
			t.Errorf("uninstalled %v", got)
		}
	}
}

// The browser that asked goes away as GitHub takes the call. The removal is still
// logged and recorded.
func TestRemovalIsFinishedWithoutTheBrowser(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	gh := ownedAppOn(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodDelete:
			cancel()
			time.Sleep(50 * time.Millisecond)
			w.WriteHeader(http.StatusAccepted)
		case r.URL.Path == "/app":
			_, _ = io.WriteString(w, `{"slug":"pullcue","owner":`+orgOwner+`}`)
		default:
			_, _ = io.WriteString(w, installJSON(8, strangerJSON))
		}
	})
	var logs bytes.Buffer
	gone := newUninstaller(gh, records.New(store.NewMemory()), &logs)
	if _, o, err := gone.remove(ctx, 8); err != nil || o != foreign {
		t.Errorf("outcome %v, err %v", o, err)
	}
	if _, found, _ := gone.db.Uninstalled(t.Context(), 8); !found || !strings.Contains(logs.String(), "GitHub App uninstalled") {
		t.Errorf("record %v, log: %s", found, &logs)
	}
}

// Each run of the timer looks at the installations, and it runs more often than
// the time an alert about one waits.
func TestUninstallTimer(t *testing.T) {
	if uninstallInterval >= status.UsualWait {
		t.Errorf("PullCue tries every %v, and the alert waits only %v", uninstallInterval, status.UsualWait)
	}
	f, gh := newForeignGitHub(t, orgOwner, map[string]string{"8": installJSON(8, strangerJSON)})
	ts := testAppOn(t, gh).timers()
	i := slices.IndexFunc(ts, func(tm timer) bool { return tm.what == "uninstalling from other accounts" })
	if ts[i].interval != uninstallInterval {
		t.Errorf("the interval is %v", ts[i].interval)
	}
	if err := ts[i].next(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := f.deletedIDs(); !slices.Equal(got, []string{"8"}) {
		t.Errorf("uninstalled %v, want [8]", got)
	}
}

// Past its limit the page does not read the store either.
func TestInstalledPageReadsTheStoreSeldom(t *testing.T) {
	_, gh := newForeignGitHub(t, orgOwner, map[string]string{"8": installJSON(8, strangerJSON)})
	a := testAppOn(t, gh)
	now := uninstallNow
	a.now = func() time.Time { return now }
	for range installedReads {
		if w := installedRequest(a, "?installation_id=8"); !strings.Contains(w.Body.String(), "uninstall itself from stranger") {
			t.Fatalf("within the limit:\n%s", w.Body)
		}
	}
	if w := installedRequest(a, "?installation_id=8"); !strings.Contains(w.Body.String(), "PullCue is installed") {
		t.Errorf("past the limit:\n%s", w.Body)
	}
	now = now.Add(30 * time.Second)
	if w := installedRequest(a, "?installation_id=8"); !strings.Contains(w.Body.String(), "PullCue is installed") {
		t.Errorf("half a minute later:\n%s", w.Body)
	}
}

// What is stored about an installation is deleted if there is none, so one that PullCue
// does not serve exists, and an answer that is not clear is an error.
func TestInstallationExists(t *testing.T) {
	owner := accountJSON(1, "acme")
	_, gh := newForeignGitHub(t, owner, map[string]string{"7": installJSON(7, owner), "8": installJSON(8, strangerJSON)})
	g := installations{gh}
	if served, err := g.Installations(t.Context()); err != nil || len(served) != 1 || served[0].ID != 7 {
		t.Fatalf("serves %+v, %v; want 7 alone", served, err)
	}
	for id, want := range map[int64]bool{7: true, 8: true, 9: false} {
		if got, err := g.InstallationExists(t.Context(), id); err != nil || got != want {
			t.Errorf("the installation %d exists: %v, %v; want %v", id, got, err, want)
		}
	}
	for _, code := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusGone, http.StatusBadGateway} {
		gh := ownedAppOn(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(code) })
		if got, err := (installations{gh}).InstallationExists(t.Context(), 9); err == nil {
			t.Errorf("with the answer %d the installation exists: %v, and no error", code, got)
		}
	}
}
