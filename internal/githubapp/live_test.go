//go:build live

package githubapp

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/config"
)

// liveApp returns an App built from the configuration in the repository
// root, so that no credential passes through whoever runs the test.
func liveApp(t *testing.T) (*App, config.Config) {
	t.Helper()
	cfg, _, err := config.Load("../..", os.Environ())
	if err != nil {
		t.Fatalf("loading the configuration: %v", err)
	}
	if cfg.GitHub.AppID == 0 || !cfg.GitHub.PrivateKey.IsSet() {
		t.Skip("the GitHub App's ID or private key is not set")
	}
	return NewApp(cfg.GitHub.AppID, cfg.GitHub.PrivateKey.Reveal(), cfg.GitHub.APIURL, time.Now), cfg
}

func TestLiveApp(t *testing.T) {
	a, cfg := liveApp(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	reg, err := a.Registration(ctx)
	if err != nil {
		t.Fatalf("registration: %v", err)
	}
	t.Logf("app %s owned by %s, %d permissions, events %v", reg.Slug, reg.Owner.Login, len(reg.Permissions), reg.Events)
	if diffs := CurrentSpec().Diff(reg); len(diffs) != 0 {
		t.Errorf("the registration differs from the spec:\n%q", diffs)
	}

	insts, err := a.Installations(ctx)
	if err != nil {
		t.Fatalf("installations: %v", err)
	}
	t.Logf("%d installations", len(insts))

	sandbox, ok, err := a.RepositoryInstallation(ctx, "pullcue", "sandbox")
	if err != nil || !ok {
		t.Fatalf("the sandbox's installation: %v, installed %v", err, ok)
	}
	found := false
	for _, inst := range insts {
		found = found || inst.ID == sandbox.ID
	}
	if !found {
		t.Errorf("installation %d covers the sandbox and is not in the list", sandbox.ID)
	}
	t.Logf("the sandbox is covered by installation %d on %s (%s)", sandbox.ID, sandbox.Account.Login, sandbox.Account.Type)

	if _, ok, err := a.RepositoryInstallation(ctx, "pullcue", "no-such-repository-here"); err != nil || ok {
		t.Errorf("an unknown repository: installed %v, %v", ok, err)
	}

	// The installation token works for a call made as the installation.
	if _, err := a.Client(sandbox.ID).call(ctx, http.MethodGet, "/installation/repositories", nil, nil); err != nil {
		t.Errorf("a call as the installation: %v", err)
	}

	attempts, next, err := a.Deliveries(ctx, "")
	if err != nil {
		t.Fatalf("deliveries: %v", err)
	}
	if len(attempts) == 0 {
		t.Fatal("the delivery log is empty")
	}
	t.Logf("first page: %d attempts, newest %s %s %q, another page: %v",
		len(attempts), attempts[0].Event, attempts[0].Action, attempts[0].Status, next != "")
	if next != "" {
		more, _, err := a.Deliveries(ctx, next)
		if err != nil || len(more) == 0 {
			t.Errorf("second page: %d attempts, %v", len(more), err)
		}
	}
	d, err := a.DeliveryAttempt(ctx, attempts[0].ID)
	if err != nil {
		t.Fatalf("one delivery: %v", err)
	}
	if d.GUID != attempts[0].GUID || len(d.Payload) == 0 || d.Headers[http.CanonicalHeaderKey("X-GitHub-Event")] == "" {
		t.Errorf("delivery %d: guid %q, %d bytes of payload, %d headers", d.ID, d.GUID, len(d.Payload), len(d.Headers))
	}

	// A key GitHub does not know is refused as unauthorized.
	other, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewApp(cfg.GitHub.AppID, other, cfg.GitHub.APIURL, time.Now).Registration(ctx); !IsUnauthorized(err) {
		t.Errorf("a wrong key: %v", err)
	}
}
