// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

// Package postgrestest gives a test an empty database on the Postgres server
// that dev/postgres/postgres.sh starts. Only tests import it.
package postgrestest

import (
	"context"
	"net/url"
	"os"
	"strings"
	"testing"
	"uuid"

	"github.com/jackc/pgx/v5"
)

// Variable names the server for the tests that need one, as
// postgres://<superuser>:<password>@<host>:<port>/<database>. Without it they
// are skipped.
const Variable = "PULLCUE_TEST_POSTGRES_URL"

// DB is a database that is deleted when its test ends.
type DB struct {
	// Name is the database's name, and Host the server's host and port.
	Name, Host string
	// User and Password are the superuser's.
	User, Password string
	// Conn is the superuser's connection to the database.
	Conn *pgx.Conn
}

// New creates an empty database, or skips the test if no server is named.
func New(t testing.TB) *DB {
	t.Helper()
	server := os.Getenv(Variable)
	if server == "" {
		t.Skip(Variable + " is not set")
	}
	u, err := url.Parse(server)
	if err != nil {
		t.Fatalf("%s is not an address", Variable)
	}
	db := &DB{Name: Unique("db"), Host: u.Host, User: u.User.Username()}
	db.Password, _ = u.User.Password()
	ctx := context.Background()
	run := func(sql string) {
		t.Helper()
		c := connect(t, u)
		defer func() { _ = c.Close(ctx) }()
		if _, err := c.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	// Nothing is ever connected to template0, so several databases can be made
	// from it at once.
	run("CREATE DATABASE " + db.Name + " TEMPLATE template0")
	t.Cleanup(func() { run("DROP DATABASE " + db.Name + " WITH (FORCE)") })
	mine := *u
	mine.Path = "/" + db.Name
	db.Conn = connect(t, &mine)
	t.Cleanup(func() { _ = db.Conn.Close(ctx) })
	return db
}

func connect(t testing.TB, u *url.URL) *pgx.Conn {
	t.Helper()
	c, err := pgx.Connect(context.Background(), u.String())
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// Unique gives a name that no other test uses, for a database or a user.
func Unique(kind string) string {
	return "test_" + kind + "_" + strings.ReplaceAll(uuid.NewV4().String(), "-", "")
}

// URL gives the database's store URL for a user, with parameters such as
// "sslmode=disable".
func (db *DB) URL(user, params string) string {
	u := url.URL{Scheme: "postgres", User: url.User(user), Host: db.Host, Path: "/" + db.Name, RawQuery: params}
	return u.String()
}

// Exec runs a statement as the superuser.
func (db *DB) Exec(t testing.TB, sql string) {
	t.Helper()
	if _, err := db.Conn.Exec(context.Background(), sql); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}
