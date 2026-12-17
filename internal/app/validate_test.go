package app

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/githubapp"
)

const fullRegistration = `{"slug":"pullcue","owner":{"login":"pullcue"},
	"permissions":{"metadata":"read","pull_requests":"read","issues":"read","checks":"read","statuses":"read","actions":"read","members":"read"},
	"events":["check_run","organization","pull_request","pull_request_review","status","workflow_run"]}`

func TestValidateGitHub(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name     string
		status   int
		body     string
		wantErr  bool
		wantLogs []string
		notLogs  []string
	}{
		{"matching", 200, fullRegistration, false, []string{"GitHub App registration checked"}, []string{"WARN"}},
		{"missing an event", 200, strings.Replace(fullRegistration, `"status",`, "", 1), false,
			[]string{"WARN", "event status"}, []string{"registration checked"}},
		{"credentials refused", 401, `{"message":"A JSON web token could not be decoded"}`, true, nil, nil},
		{"GitHub failing", 502, ``, false, []string{"WARN", "could not read"}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/app" || !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
					t.Errorf("%s %s", r.Method, r.URL.Path)
				}
				w.WriteHeader(tt.status)
				_, _ = io.WriteString(w, tt.body)
			}))
			defer srv.Close()
			var buf bytes.Buffer
			log := slog.New(slog.NewTextHandler(&buf, nil))
			err := validateGitHub(context.Background(), log, githubapp.NewApp(1, key, srv.URL, srv.URL+"/graphql", time.Now))
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v", err)
			}
			if err != nil && !strings.Contains(err.Error(), "PULLCUE_GITHUB_PRIVATE_KEY") {
				t.Errorf("the error does not say what to check: %v", err)
			}
			for _, s := range tt.wantLogs {
				if !strings.Contains(buf.String(), s) {
					t.Errorf("log lacks %q:\n%s", s, buf.String())
				}
			}
			for _, s := range tt.notLogs {
				if strings.Contains(buf.String(), s) {
					t.Errorf("log has %q:\n%s", s, buf.String())
				}
			}
		})
	}
}
