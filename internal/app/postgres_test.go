// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package app

import (
	"log/slog"
	"strings"
	"testing"

	"github.com/pullcue/pullcue/internal/config"
	"github.com/pullcue/pullcue/internal/postgrestest"
)

// The store opens with the password that the configuration has.
func TestPostgresPassword(t *testing.T) {
	db := postgrestest.New(t)
	cfg := config.Config{StoreURL: db.URL(db.User, ""), Postgres: config.Postgres{Password: config.NewSecret(db.Password)}}
	st, err := openStore(t.Context(), cfg, storeOptions(cfg, slog.New(slog.DiscardHandler)))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Error(err)
	}
}

// The store is told to sign in with a Google token, and with which credentials.
func TestPostgresGoogleIAMOptions(t *testing.T) {
	const url = "postgres://pullcue@127.0.0.1:1/pullcue"
	for storeURL, want := range map[string]string{
		url:                          "with PULLCUE_POSTGRES_AUTH=google-iam",
		url + "?sslmode=verify-full": "/missing/credentials.json",
	} {
		cfg := config.Config{StoreURL: storeURL, Postgres: config.Postgres{GoogleIAM: true, GoogleCredentialsFile: "/missing/credentials.json"}}
		_, err := openStore(t.Context(), cfg, storeOptions(cfg, slog.New(slog.DiscardHandler)))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: error %v, want %q in it", storeURL, err, want)
		}
	}
}
