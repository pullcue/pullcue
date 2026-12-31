// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package app

import (
	"log/slog"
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
