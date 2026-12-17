package githubapp

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

const checkRegistration = `{"id":7,"slug":"pullcue-acme","name":"PullCue acme","owner":{"login":"acme","type":"Organization"},
	"permissions":{"metadata":"read","pull_requests":"read","issues":"read","checks":"read","statuses":"read","actions":"read","members":"read"},
	"events":["check_run","organization","pull_request","pull_request_review","status","workflow_run"]}`

// checkFake serves a registration, the installations, and a repository
// count for each installation from counts. An installation not in counts
// fails to count.
func checkFake(t *testing.T, registration, installations string, counts map[string]int) *fakeGitHub {
	f := newFake(t)
	f.handle("GET /app", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, registration)
	})
	f.handle("GET /app/installations", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, installations)
	})
	f.handle("GET /installation/repositories", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("per_page") != "1" {
			t.Errorf("per_page = %q", r.URL.Query().Get("per_page"))
		}
		// The token is ghs_<installation>_<n>.
		inst := strings.Split(strings.TrimPrefix(r.Header.Get("Authorization"), "token ghs_"), "_")[0]
		n, ok := counts[inst]
		if !ok {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = fmt.Fprintf(w, `{"total_count":%d,"repositories":[{"id":1,"full_name":"acme/one"}]}`, n)
	})
	return f
}

func TestCheckWorking(t *testing.T) {
	f := checkFake(t, checkRegistration, `[
		{"id":1,"account":{"login":"acme","type":"Organization"},"repository_selection":"all","suspended_at":null},
		{"id":2,"account":{"login":"jane","type":"User"},"repository_selection":"selected"}]`,
		map[string]int{"1": 12, "2": 3})
	c := f.app().Check(context.Background(), CurrentSpec())
	if !c.Accepted() || c.Refused() || c.Err != nil {
		t.Fatalf("err %v, accepted %v, refused %v", c.Err, c.Accepted(), c.Refused())
	}
	if c.Registration.Slug != "pullcue-acme" || c.Registration.Name != "PullCue acme" || c.Registration.Owner.Login != "acme" {
		t.Errorf("registration %+v", c.Registration)
	}
	if len(c.Differences) != 0 || c.InstallationsErr != nil {
		t.Errorf("differences %q, installations err %v", c.Differences, c.InstallationsErr)
	}
	if len(c.Installations) != 2 {
		t.Fatalf("installations %+v", c.Installations)
	}
	first, second := c.Installations[0], c.Installations[1]
	if first.ID != 1 || first.Account.Login != "acme" || first.RepositorySelection != "all" || first.Suspended() ||
		first.Repositories != 12 || first.RepositoriesErr != nil {
		t.Errorf("first %+v", first)
	}
	if second.ID != 2 || second.Account.Type != "User" || second.RepositorySelection != "selected" ||
		second.Repositories != 3 || second.RepositoriesErr != nil {
		t.Errorf("second %+v", second)
	}
}

func TestCheckRefused(t *testing.T) {
	f := newFake(t)
	f.handle("GET /app", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"message":"A JSON web token could not be decoded"}`)
	})
	f.handle("GET /app/installations", func(http.ResponseWriter, *http.Request) {
		t.Error("installations listed after the credentials were refused")
	})
	c := f.app().Check(context.Background(), CurrentSpec())
	if c.Accepted() || !c.Refused() || c.Registration.Slug != "" || c.Installations != nil {
		t.Errorf("check %+v", c)
	}
}

func TestCheckUnreachable(t *testing.T) {
	f := newFake(t)
	a := f.app()
	f.srv.Close()
	c := a.Check(context.Background(), CurrentSpec())
	if c.Accepted() || c.Refused() || c.Err == nil {
		t.Errorf("check %+v", c)
	}
}

func TestCheckMissingPermission(t *testing.T) {
	reg := strings.Replace(checkRegistration, `"members":"read"`, `"administration":"read"`, 1)
	f := checkFake(t, reg, `[]`, nil)
	c := f.app().Check(context.Background(), CurrentSpec())
	if !c.Accepted() || len(c.Differences) != 1 || !strings.Contains(c.Differences[0], "members") {
		t.Errorf("err %v, differences %q", c.Err, c.Differences)
	}
}

func TestCheckNoInstallations(t *testing.T) {
	f := checkFake(t, checkRegistration, `[]`, nil)
	c := f.app().Check(context.Background(), CurrentSpec())
	if !c.Accepted() || c.InstallationsErr != nil || c.Installations == nil || len(c.Installations) != 0 {
		t.Errorf("installations %+v, err %v", c.Installations, c.InstallationsErr)
	}
}

func TestCheckSuspendedInstallation(t *testing.T) {
	f := checkFake(t, checkRegistration, `[
		{"id":1,"account":{"login":"acme","type":"Organization"},"repository_selection":"all","suspended_at":"2026-12-01T10:00:00Z"},
		{"id":2,"account":{"login":"globex","type":"Organization"},"repository_selection":"all"}]`,
		map[string]int{"2": 4})
	c := f.app().Check(context.Background(), CurrentSpec())
	if len(c.Installations) != 2 {
		t.Fatalf("installations %+v, err %v", c.Installations, c.InstallationsErr)
	}
	suspended := c.Installations[0]
	if !suspended.Suspended() || !suspended.SuspendedAt.Equal(time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)) ||
		suspended.Repositories != 0 || suspended.RepositoriesErr != nil {
		t.Errorf("suspended %+v", suspended)
	}
	if f.tokenCount("1") != 0 {
		t.Error("a token was asked for a suspended installation")
	}
	if c.Installations[1].Suspended() || c.Installations[1].Repositories != 4 {
		t.Errorf("second %+v", c.Installations[1])
	}
}

func TestCheckCountFails(t *testing.T) {
	f := checkFake(t, checkRegistration, `[
		{"id":1,"account":{"login":"acme","type":"Organization"}},
		{"id":2,"account":{"login":"globex","type":"Organization"}}]`,
		map[string]int{"2": 5})
	c := f.app().Check(context.Background(), CurrentSpec())
	if len(c.Installations) != 2 || c.Installations[0].RepositoriesErr == nil || c.Installations[1].Repositories != 5 {
		t.Errorf("installations %+v", c.Installations)
	}
}

func TestCheckInstallationsFail(t *testing.T) {
	f := newFake(t)
	f.handle("GET /app", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, checkRegistration)
	})
	f.handle("GET /app/installations", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	})
	c := f.app().Check(context.Background(), CurrentSpec())
	if !c.Accepted() || c.InstallationsErr == nil || c.Installations != nil {
		t.Errorf("check %+v", c)
	}
}

func TestCheckRegistration(t *testing.T) {
	reg := strings.Replace(checkRegistration, `"members":"read"`, `"administration":"read"`, 1)
	f := newFake(t)
	f.handle("GET /app", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, reg)
	})
	f.handle("GET /app/installations", func(http.ResponseWriter, *http.Request) {
		t.Error("the installations were listed")
	})
	c := f.app().CheckRegistration(context.Background(), CurrentSpec())
	if !c.Accepted() || c.Registration.Slug != "pullcue-acme" || len(c.Differences) != 1 || c.Installations != nil || c.InstallationsErr != nil {
		t.Errorf("check %+v", c)
	}
}
