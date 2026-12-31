// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pullcue/pullcue/internal/postgrestest"
)

// openPostgresDB opens the store on a test's database as its superuser.
func openPostgresDB(t *testing.T, db *postgrestest.DB, params string) *Postgres {
	t.Helper()
	p, err := openPostgres(context.Background(), db.URL(db.User, params), Options{PostgresPassword: db.Password})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	return p
}

// newRole makes a user whose password is its own name, deleted when the test
// ends. It must be made before anything else that uses db.
func newRole(t *testing.T, db *postgrestest.DB) string {
	t.Helper()
	name := postgrestest.Unique("user")
	db.Exec(t, fmt.Sprintf("CREATE ROLE %s LOGIN PASSWORD '%s'", name, name))
	t.Cleanup(func() {
		db.Exec(t, "DROP OWNED BY "+name)
		db.Exec(t, "DROP ROLE "+name)
	})
	return name
}

func TestPostgres(t *testing.T) {
	testStore(t, func(t *testing.T) Store { return openPostgresDB(t, postgrestest.New(t), "") })
}

func TestPostgresSweep(t *testing.T) {
	testSweep(t, openPostgresDB(t, postgrestest.New(t), ""))
}

// Keys come back in the order of their bytes, and a prefix ends where it
// should, whatever the characters.
func TestPostgresListOrder(t *testing.T) {
	p := openPostgresDB(t, postgrestest.New(t), "")
	keys := []string{"a.b", "a/b", "a-b", "a", "A/b", "a/%2F", "a/a/c", "b", "a/é", "a/z", "a/\uD7FF", "a/\uD7FFx", "a/\uE000", "a/\U0010FFFF", "a/\U0010FFFFx", "a0", "\U0010FFFF"}
	for _, k := range keys {
		mustPut(t, p, Record{Key: k, Value: json.RawMessage(`1`)})
	}
	slices.Sort(keys)
	for _, prefix := range []string{"", "a", "a/", "a/a", "a/\uD7FF", "a/\U0010FFFF", "\U0010FFFF", "é", "A"} {
		var want, got []string
		for _, k := range keys {
			if strings.HasPrefix(k, prefix) {
				want = append(want, k)
			}
		}
		for _, r := range mustList(t, p, prefix) {
			got = append(got, r.Key)
		}
		if !slices.Equal(got, want) {
			t.Errorf("List(%q) gave %q, want %q", prefix, got, want)
		}
	}
}

func TestPrefixEnd(t *testing.T) {
	for prefix, want := range map[string]string{
		"": "", "a": "b", "prs/": "prs0", "é": "ê", "a\x7f": "a\u0080", "a\uD7FF": "a\uE000", "a\uFFFF": "a\U00010000",
		"a\U0010FFFF": "b", "\U0010FFFF\U0010FFFF": "",
	} {
		if got := prefixEnd(prefix); got != want {
			t.Errorf("prefixEnd(%q) = %q, want %q", prefix, got, want)
		}
	}
}

// A list is read in pages, and one whose last page is full ends too.
func TestPostgresPages(t *testing.T) {
	ctx := context.Background()
	db := postgrestest.New(t)
	p := openPostgresDB(t, db, "")
	db.Exec(t, `INSERT INTO pullcue_records SELECT 'big/' || n, n::text, gen_random_uuid(), CASE WHEN n <= 1000 THEN timestamptz '2020-01-01' END FROM generate_series(1, 1203) n`)
	mustCreate(t, p, "bigger", `1`)
	for _, size := range []int{postgresPageSize, 401, 1203, 1204} {
		p.pageSize = size
		recs := mustList(t, p, "big/")
		if len(recs) != 1203 || !slices.IsSortedFunc(recs, func(a, b Record) int { return strings.Compare(a.Key, b.Key) }) {
			t.Errorf("in pages of %d, List gave %d records, want 1203 in key order", size, len(recs))
		}
		for _, r := range recs {
			if r.Key != "big/"+string(r.Value) || r.Version == "" {
				t.Fatalf("List gave %+v", r)
			}
		}
	}
	for _, size := range []int{postgresPageSize, 300, 1000} {
		p.pageSize = size
		keys, err := p.Expired(ctx, time.Now())
		if err != nil || len(keys) != 1000 || !slices.IsSorted(keys) {
			t.Errorf("in pages of %d, Expired gave %d keys, %v, want 1000 in key order", size, len(keys), err)
		}
	}
	if keys, err := p.Expired(ctx, time.Date(2019, 1, 1, 0, 0, 0, 0, time.UTC)); err != nil || len(keys) != 0 {
		t.Errorf("Expired gave %v, %v, want none", keys, err)
	}
}

// Values come back byte for byte, whatever the encoding that the role has as its
// default.
func TestPostgresValues(t *testing.T) {
	db := postgrestest.New(t)
	db.Exec(t, "ALTER DATABASE "+db.Name+" SET client_encoding = 'LATIN1'")
	p := openPostgresDB(t, db, "")
	for _, v := range []string{`{"b":1,  "a" : 2,"a":3}`, `"\u0000"`, `"é 😀 \\ ' "`, " 1\n", ``} {
		mustPut(t, p, Record{Key: "é", Value: json.RawMessage(v)})
		if got := mustGet(t, p, "é"); string(got.Value) != v {
			t.Errorf("Get gave %q, want %q", got.Value, v)
		}
	}
	var inTable string
	mustPut(t, p, Record{Key: "k", Value: json.RawMessage(`"é"`)})
	if err := db.Conn.QueryRow(context.Background(), `SELECT encode(convert_to(value, 'UTF8'), 'hex') FROM pullcue_records WHERE key = 'k'`).Scan(&inTable); err != nil || inTable != "22c3a922" {
		t.Errorf("the table has the bytes %s, %v", inTable, err)
	}
}

func TestPostgresTextRefused(t *testing.T) {
	ctx := context.Background()
	// The guards come before the pool is used, so there is none.
	p := &Postgres{}
	for _, k := range []string{"", strings.Repeat("k", postgresMaxKey+1), "a\x00b", "a\xffb"} {
		_, getErr := p.Get(ctx, k)
		_, putErr := p.Put(ctx, Record{Key: k})
		_, createErr := p.Create(ctx, Record{Key: k})
		for op, err := range map[string]error{"Get": getErr, "Put": putErr, "Create": createErr, "Delete": p.Delete(ctx, k)} {
			if err == nil || !strings.Contains(err.Error(), "the Postgres store cannot hold") {
				t.Errorf("%s of the key %.10q: %v", op, k, err)
			}
		}
	}
	for _, v := range []string{"a\x00b", "a\xffb"} {
		if _, err := p.Put(ctx, Record{Key: "k", Value: json.RawMessage(v)}); err == nil || !strings.Contains(err.Error(), "the Postgres store cannot hold a value") {
			t.Errorf("Put of the value %q: %v", v, err)
		}
	}
	for _, prefix := range []string{"a\x00", "a\xff"} {
		if _, err := p.List(ctx, prefix); err == nil {
			t.Errorf("List(%q) succeeded", prefix)
		}
	}
}

// The longest key that the guard lets through fits in the index, even if it
// cannot be compressed.
func TestPostgresLongestKey(t *testing.T) {
	p := openPostgresDB(t, postgrestest.New(t), "")
	b := make([]byte, postgresMaxKey)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	for i := range b {
		b[i] = b[i]%94 + 33
	}
	mustCreate(t, p, string(b), `1`)
	if r := mustGet(t, p, string(b)); string(r.Value) != `1` {
		t.Errorf("Get gave %s", r.Value)
	}
}

// Two copies of PullCue share the table, whatever isolation the database has as
// its default.
func TestPostgresTwoCopies(t *testing.T) {
	ctx := context.Background()
	for _, isolation := range []string{"read committed", "repeatable read", "serializable"} {
		t.Run(isolation, func(t *testing.T) {
			db := postgrestest.New(t)
			db.Exec(t, "ALTER DATABASE "+db.Name+" SET default_transaction_isolation = '"+isolation+"'")
			a, b := openPostgresDB(t, db, ""), openPostgresDB(t, db, "")
			v := mustCreate(t, a, "counter", `0`)
			if r := mustGet(t, b, "counter"); r.Version != v {
				t.Fatalf("the second copy read %+v", r)
			}
			if _, err := b.Create(ctx, Record{Key: "counter", Value: json.RawMessage(`2`)}); !errors.Is(err, ErrExists) {
				t.Fatalf("Create on the second copy: %v, want ErrExists", err)
			}
			var wg sync.WaitGroup
			errs := make([]error, 40)
			for i := range errs {
				wg.Go(func() {
					for range 5 {
						errs[i] = errors.Join(errs[i], increment(ctx, []Store{a, b}[i%2], "counter"))
					}
				})
			}
			wg.Wait()
			if err := errors.Join(errs...); err != nil {
				t.Fatal(err)
			}
			if r := mustGet(t, a, "counter"); string(r.Value) != "200" {
				t.Errorf("the counter is %s, want 200", r.Value)
			}
		})
	}
}

func TestPostgresCreatesTable(t *testing.T) {
	ctx := context.Background()
	open := func(db *postgrestest.DB, user, params string) error {
		p, err := openPostgres(ctx, db.URL(user, params), Options{PostgresPassword: user})
		if err != nil {
			return err
		}
		defer func() { _ = p.Close() }()
		if _, err := p.Create(ctx, Record{Key: "k", Value: json.RawMessage(`1`)}); err != nil {
			t.Error(err)
		}
		return nil
	}
	schema := func(t *testing.T, db *postgrestest.DB) (schema string) {
		t.Helper()
		err := db.Conn.QueryRow(ctx, `SELECT relnamespace::regnamespace::text FROM pg_class WHERE relname = 'pullcue_records'`).Scan(&schema)
		if err != nil {
			t.Fatal(err)
		}
		return schema
	}

	t.Run("without the right to", func(t *testing.T) {
		db := postgrestest.New(t)
		err := open(db, newRole(t, db), "")
		if err == nil || !strings.Contains(err.Error(), "the table pullcue_records was not found in the schemas that the user ") || !strings.Contains(err.Error(), "options=-csearch_path%3D<schema> in PULLCUE_STORE_URL") ||
			!strings.Contains(err.Error(), "may not create it") || !strings.Contains(err.Error(), "permission denied for schema public") {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("with the right to", func(t *testing.T) {
		db := postgrestest.New(t)
		user := newRole(t, db)
		db.Exec(t, "GRANT CREATE ON SCHEMA public TO "+user)
		if err := open(db, user, ""); err != nil {
			t.Fatal(err)
		}
		if s := schema(t, db); s != "public" {
			t.Errorf("the table is in the schema %s", s)
		}
		// The check leaves nothing behind.
		var rows int
		if err := db.Conn.QueryRow(ctx, "SELECT count(*) FROM pullcue_records").Scan(&rows); err != nil || rows != 1 {
			t.Errorf("the table has %d rows, %v, want the one that was created", rows, err)
		}
	})
	t.Run("in the schema of the role's search path", func(t *testing.T) {
		db := postgrestest.New(t)
		user := newRole(t, db)
		db.Exec(t, "CREATE SCHEMA apps AUTHORIZATION "+user)
		db.Exec(t, "ALTER ROLE "+user+" SET search_path = apps")
		if err := open(db, user, ""); err != nil {
			t.Fatal(err)
		}
		if s := schema(t, db); s != "apps" {
			t.Errorf("the table is in the schema %s", s)
		}
	})
	t.Run("in the schema that options names", func(t *testing.T) {
		db := postgrestest.New(t)
		user := newRole(t, db)
		db.Exec(t, "CREATE SCHEMA apps AUTHORIZATION "+user)
		if err := open(db, user, "options=-c%20search_path%3Dapps"); err != nil {
			t.Fatal(err)
		}
		if s := schema(t, db); s != "apps" {
			t.Errorf("the table is in the schema %s", s)
		}
	})
	t.Run("in the schema named after the user", func(t *testing.T) {
		db := postgrestest.New(t)
		user := newRole(t, db)
		db.Exec(t, "CREATE SCHEMA AUTHORIZATION "+user)
		if err := open(db, user, ""); err != nil {
			t.Fatal(err)
		}
		if s := schema(t, db); s != user {
			t.Errorf("the table is in the schema %s, want %s", s, user)
		}
	})
	t.Run("with no schema to create it in", func(t *testing.T) {
		db := postgrestest.New(t)
		user := newRole(t, db)
		if err := open(db, user, "options=-csearch_path%3Dnowhere"); err == nil || !strings.Contains(err.Error(), "could not be created: ERROR: no schema has been selected") {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("by several copies at once", func(t *testing.T) {
		db := postgrestest.New(t)
		var wg sync.WaitGroup
		errs := make([]error, 20)
		for i := range errs {
			wg.Go(func() {
				p, err := openPostgres(ctx, db.URL(db.User, ""), Options{PostgresPassword: db.Password})
				if err == nil {
					err = p.Close()
				}
				errs[i] = err
			})
		}
		wg.Wait()
		if err := errors.Join(errs...); err != nil {
			t.Fatal(err)
		}
	})
}

// A table that the database's administrators created needs no more than the
// four rights, and each that is missing is reported.
func TestPostgresRights(t *testing.T) {
	ctx := context.Background()
	db := postgrestest.New(t)
	user := newRole(t, db)
	db.Exec(t, postgresCreateTable)
	open := func() (*Postgres, error) {
		return openPostgres(ctx, db.URL(user, ""), Options{PostgresPassword: user})
	}
	db.Exec(t, "GRANT SELECT, INSERT, UPDATE, DELETE ON pullcue_records TO "+user)
	p, err := open()
	if err != nil {
		t.Fatal(err)
	}
	mustCreate(t, p, "k", `1`)
	_ = p.Close()
	for _, right := range []string{"SELECT", "INSERT", "UPDATE", "DELETE"} {
		db.Exec(t, "REVOKE "+right+" ON pullcue_records FROM "+user)
		if p, err := open(); err == nil || !strings.Contains(err.Error(), "may not ") ||
			!strings.Contains(err.Error(), `GRANT SELECT, INSERT, UPDATE, DELETE ON pullcue_records TO "`+user+`"`) {
			if err == nil {
				_ = p.Close()
			}
			t.Errorf("without %s: %v", right, err)
		}
		db.Exec(t, "GRANT "+right+" ON pullcue_records TO "+user)
	}
}

// With row-level security, Postgres leaves out the rows that no policy lets the
// user reach, and the rights alone are not enough.
func TestPostgresRowSecurity(t *testing.T) {
	ctx := context.Background()
	db := postgrestest.New(t)
	user := newRole(t, db)
	db.Exec(t, postgresCreateTable)
	db.Exec(t, "GRANT SELECT, INSERT, UPDATE, DELETE ON pullcue_records TO "+user)
	db.Exec(t, "ALTER TABLE pullcue_records ENABLE ROW LEVEL SECURITY")
	open := func() error {
		p, err := openPostgres(ctx, db.URL(user, ""), Options{PostgresPassword: user})
		if err != nil {
			return err
		}
		return p.Close()
	}
	// Each step lets the check go further. In the later ones it has added a row when
	// it fails, which it must not leave in the table.
	for _, step := range []struct{ policy, may string }{
		{"", "add"},
		{"CREATE POLICY a ON pullcue_records FOR INSERT WITH CHECK (true); CREATE POLICY r ON pullcue_records FOR SELECT USING (true)", "change"},
		{"CREATE POLICY w ON pullcue_records FOR UPDATE USING (true)", "delete"},
	} {
		if step.policy != "" {
			db.Exec(t, step.policy)
		}
		err := open()
		if err == nil || !strings.Contains(err.Error(), "may not "+step.may+" rows in the table pullcue_records, which has row-level security: turn that off with") {
			t.Errorf("after %q: %v, want that the user may not %s rows", step.policy, err, step.may)
		}
		var rows int
		if err := db.Conn.QueryRow(ctx, "SELECT count(*) FROM pullcue_records").Scan(&rows); err != nil || rows != 0 {
			t.Errorf("after %q the check left %d rows, %v", step.policy, rows, err)
		}
	}
	db.Exec(t, "CREATE POLICY d ON pullcue_records FOR DELETE USING (true)")
	if err := open(); err != nil {
		t.Errorf("with a policy for everything: %v", err)
	}
}

// A store that did not open leaves no connection behind: setup mode tries again
// whenever its page is drawn.
func TestPostgresFailedOpenCloses(t *testing.T) {
	ctx := context.Background()
	db := postgrestest.New(t)
	user := newRole(t, db)
	for range 3 {
		if _, err := openPostgres(ctx, db.URL(user, ""), Options{PostgresPassword: user}); err == nil {
			t.Fatal("the store opened without its table")
		}
	}
	// The server ends its side of a connection a moment later.
	var open int
	for range 100 {
		if err := db.Conn.QueryRow(ctx, "SELECT count(*) FROM pg_stat_activity WHERE usename = $1", user).Scan(&open); err != nil {
			t.Fatal(err)
		}
		if open == 0 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Errorf("%d connections are open after the store failed to open", open)
}

func TestPostgresTableForm(t *testing.T) {
	const good = `key text COLLATE "C" PRIMARY KEY, value text NOT NULL, version uuid NOT NULL, expires timestamptz`
	for _, tt := range []struct {
		name, create, want string
		// correct is the statement that the message gives.
		correct string
	}{
		{"as it should be", "CREATE TABLE pullcue_records (" + good + ")", "", ""},
		{"the other collation", "CREATE TABLE pullcue_records (" + strings.Replace(good, `"C"`, `"POSIX"`, 1) + ")", "", ""},
		{"one more column", "CREATE TABLE pullcue_records (" + good + ", changed timestamptz DEFAULT now())", "", ""},
		{"no collation", "CREATE TABLE pullcue_records (" + strings.Replace(good, `COLLATE "C"`, "", 1) + ")",
			`the collation "default"`, `ALTER TABLE pullcue_records ALTER COLUMN key TYPE text COLLATE "C"`},
		{"unlogged", "CREATE UNLOGGED TABLE pullcue_records (" + good + ")", "is not logged", "ALTER TABLE pullcue_records SET LOGGED"},
		{"a view", "CREATE VIEW pullcue_records AS SELECT 1 AS key", "not an ordinary table", ""},
		{"partitioned", "CREATE TABLE pullcue_records (" + good + ") PARTITION BY HASH (key)", "not an ordinary table", ""},
		{"no expiry", "CREATE TABLE pullcue_records (" + strings.Replace(good, ", expires timestamptz", "", 1) + ")", "has no column expires", ""},
		{"jsonb", "CREATE TABLE pullcue_records (" + strings.Replace(good, "value text", "value jsonb", 1) + ")", "the column value of the table pullcue_records has the type jsonb, and PullCue needs text", ""},
		{"a coarser expiry", "CREATE TABLE pullcue_records (" + strings.Replace(good, "timestamptz", "timestamptz(0)", 1) + ")", "the type timestamp(0) with time zone", ""},
		{"no primary key", "CREATE TABLE pullcue_records (" + strings.Replace(good, "PRIMARY KEY", "", 1) + ")", "is not the primary key", ""},
		{"a longer primary key", "CREATE TABLE pullcue_records (" + strings.Replace(good, "PRIMARY KEY", "", 1) + ", PRIMARY KEY (key, version))", "is not the primary key", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			db := postgrestest.New(t)
			db.Exec(t, tt.create)
			open := func() error {
				p, err := openPostgres(context.Background(), db.URL(db.User, ""), Options{PostgresPassword: db.Password})
				if err != nil {
					return err
				}
				return p.Close()
			}
			err := open()
			if tt.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.want) || !strings.Contains(err.Error(), tt.correct) {
				t.Fatalf("got %v, want %q and %q", err, tt.want, tt.correct)
			}
			if tt.correct != "" {
				db.Exec(t, tt.correct)
				if err := open(); err != nil {
					t.Errorf("after the correction: %v", err)
				}
			}
		})
	}
}

func TestPostgresServerJudged(t *testing.T) {
	for _, tt := range []struct {
		s    postgresServer
		want string
	}{
		{postgresServer{150000, "15.0", "UTF8", false}, ""},
		{postgresServer{190000, "19.0", "UTF8", false}, ""},
		{postgresServer{140025, "14.25", "UTF8", false}, "the server runs Postgres 14.25, and PullCue needs Postgres 15 or later"},
		{postgresServer{180007, "18.7", "LATIN1", false}, "the encoding LATIN1"},
		{postgresServer{180007, "18.7", "UTF8", true}, "is a replica"},
	} {
		err := tt.s.judge()
		if tt.want == "" && err != nil || tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)) {
			t.Errorf("%+v: %v, want %q", tt.s, err, tt.want)
		}
	}
}

func TestPostgresEncodingRefused(t *testing.T) {
	db := postgrestest.New(t)
	name := postgrestest.Unique("db")
	db.Exec(t, "CREATE DATABASE "+name+" TEMPLATE template0 ENCODING 'LATIN1' LOCALE 'C'")
	t.Cleanup(func() { db.Exec(t, "DROP DATABASE "+name+" WITH (FORCE)") })
	latin := *db
	latin.Name = name
	_, err := openPostgres(context.Background(), latin.URL(db.User, ""), Options{PostgresPassword: db.Password})
	if err == nil || !strings.Contains(err.Error(), "the encoding LATIN1") {
		t.Errorf("got %v", err)
	}
}

// Each reason why a connection cannot be opened has a sentence of its own.
func TestPostgresConnectionRefused(t *testing.T) {
	db := postgrestest.New(t)
	user := newRole(t, db)
	locked := newRole(t, db)
	db.Exec(t, "ALTER ROLE "+locked+" NOLOGIN")
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_ = closed.Close()
	noServer := *db
	noServer.Host = closed.Addr().String()
	noDatabase := *db
	noDatabase.Name = "nowhere"
	for _, tt := range []struct{ name, url, password, want string }{
		{"no server", noServer.URL(user, ""), user, "the Postgres server " + noServer.Host + " cannot be reached: dial tcp"},
		{"no such host", "postgres://" + user + "@db.invalid/x", user, "the Postgres server db.invalid cannot be reached: "},
		{"a wrong password", db.URL(user, ""), "hunter2", "refused the password of the user " + user + ": check PULLCUE_POSTGRES_PASSWORD"},
		{"no password", db.URL(user, ""), "", "refused the password of the user " + user},
		{"a user who may not sign in", db.URL(locked, ""), locked, "the user " + locked + " may not sign in to the database " + db.Name},
		{"no such database", noDatabase.URL(user, ""), user, "the database nowhere does not exist on the Postgres server " + db.Host},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := openPostgres(context.Background(), tt.url, Options{PostgresPassword: tt.password})
			if err == nil || !strings.Contains(err.Error(), tt.want) || strings.Contains(err.Error(), "\n") {
				t.Fatalf("got %v, want %q on one line", err, tt.want)
			}
			if strings.Contains(err.Error(), "hunter2") {
				t.Errorf("the error shows the password: %v", err)
			}
		})
	}
}

// writePEM writes a file with one PEM block.
func writePEM(t *testing.T, kind string, der []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "file.pem")
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// newCA gives the paths of the certificate and the key of a new CA, which is
// valid until a time.
func newCA(t *testing.T, until time.Time) (cert, key string) {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "another CA"}, NotBefore: until.Add(-2 * time.Hour), NotAfter: until, DNSNames: []string{"localhost"}, IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &k.PublicKey, k)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		t.Fatal(err)
	}
	return writePEM(t, "CERTIFICATE", der), writePEM(t, "PRIVATE KEY", keyDER)
}

// The server's certificate names localhost, and no address.
func TestPostgresCertificate(t *testing.T) {
	db := postgrestest.New(t)
	ca := containerCA(t, db)
	other, otherKey := newCA(t, time.Now().Add(time.Hour))
	_, port, err := net.SplitHostPort(db.Host)
	if err != nil {
		t.Fatal(err)
	}
	const (
		refused = "was refused: check that the file that sslrootcert names in PULLCUE_STORE_URL has the server's CA certificate"
		name    = "is for another name: the host in PULLCUE_STORE_URL has to be a name in the certificate"
		noCA    = "was refused, and PULLCUE_STORE_URL names no CA certificate: set sslrootcert to the path of the server's CA certificate"
	)
	for _, tt := range []struct{ host, params, want string }{
		{"127.0.0.1", "sslmode=verify-ca&sslrootcert=" + ca, ""},
		{"127.0.0.1", "sslmode=require&sslrootcert=" + ca, ""},
		{"127.0.0.1", "sslmode=require", ""},
		{"localhost", "sslmode=verify-full&sslrootcert=" + ca, ""},
		{"127.0.0.1", "sslmode=verify-full&sslrootcert=" + ca, name},
		{"127.0.0.1", "sslmode=verify-ca&sslrootcert=" + other, refused},
		{"127.0.0.1", "sslmode=require&sslrootcert=" + other, refused},
		{"localhost", "sslmode=verify-full&sslrootcert=" + other, refused},
		// Without a CA the driver uses the system's.
		{"localhost", "sslmode=verify-ca", noCA},
		{"localhost", "sslmode=verify-full&sslrootcert=system", noCA},
		// It then checks the name too, and before the CA.
		{"127.0.0.1", "sslmode=verify-ca", noCA},
		{"127.0.0.1", "sslmode=verify-full", noCA},
		// Every parameter that is accepted, at once.
		{"localhost", "sslmode=verify-full&sslrootcert=" + ca + "&sslcert=" + other + "&sslkey=" + otherKey +
			"&connect_timeout=5&options=-csearch_path%3Dpublic&application_name=pullcue", ""},
	} {
		at := *db
		at.Host = net.JoinHostPort(tt.host, port)
		p, err := openPostgres(context.Background(), at.URL(db.User, tt.params), Options{PostgresPassword: db.Password})
		switch {
		case tt.want == "" && err != nil:
			t.Errorf("%s with %s: %v", tt.host, tt.params, err)
		case tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)):
			t.Errorf("%s with %s: %v, want %q", tt.host, tt.params, err, tt.want)
		}
		if err == nil {
			_ = p.Close()
		}
	}
}

// The server here says yes to encryption, shows a certificate that has expired,
// and does no more.
func TestPostgresCertificateExpired(t *testing.T) {
	cert, key := newCA(t, time.Now().Add(-time.Minute))
	pair, err := tls.LoadX509KeyPair(cert, key)
	if err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = c.Close() }()
				if _, err := io.ReadFull(c, make([]byte, 8)); err != nil {
					return
				}
				_, _ = c.Write([]byte("S"))
				_ = tls.Server(c, &tls.Config{Certificates: []tls.Certificate{pair}}).Handshake()
			}()
		}
	}()
	_, port, err := net.SplitHostPort(l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	for _, params := range []string{"sslmode=verify-ca&sslrootcert=" + cert, "sslmode=verify-full&sslrootcert=" + cert, "sslmode=verify-full"} {
		_, err := openPostgres(context.Background(), "postgres://u@localhost:"+port+"/db?"+params, Options{})
		if err == nil || !strings.Contains(err.Error(), "has expired or is not valid yet: replace it, and check the clock") {
			t.Errorf("%s: %v", params, err)
		}
	}
}

func TestPostgresURL(t *testing.T) {
	const form = "is not of the form postgres://<user>@<host>:<port>/<database>"
	const password = "has a password in it: take it out. The password of the database user goes in PULLCUE_POSTGRES_PASSWORD"
	const inName = "has a parameter in the name of the database: write a ? before the first"
	const noValue = "has a parameter without a value, and PullCue accepts only sslmode"
	for _, tt := range []struct {
		url  string
		want postgresAddress
		err  string
	}{
		{"postgres://u@h/db", postgresAddress{user: "u", host: "h", database: "db"}, ""},
		{"postgresql://u@h:5433/db", postgresAddress{user: "u", host: "h:5433", database: "db"}, ""},
		{"postgres://u@[::1]:5433/db", postgresAddress{user: "u", host: "[::1]:5433", database: "db"}, ""},
		{"postgres://pullcue%40my-project.iam@10.20.0.5/pullcue?sslmode=verify-ca&sslrootcert=/etc/ca%2Bcerts/a+b.pem",
			postgresAddress{user: "pullcue@my-project.iam", host: "10.20.0.5", database: "pullcue", params: map[string]string{"sslmode": "verify-ca", "sslrootcert": "/etc/ca+certs/a+b.pem"}}, ""},
		{"postgres://u@abc.sql.goog./db", postgresAddress{user: "u", host: "abc.sql.goog.", database: "db"}, ""},
		{"postgres://u@h/a=b", postgresAddress{user: "u", host: "h", database: "a=b"}, ""},

		{"postgres://", postgresAddress{}, form},
		{"postgres://h/db", postgresAddress{}, form},
		{"postgres://@h/db", postgresAddress{}, form},
		{"postgres://u@/db", postgresAddress{}, form},
		{"postgres://u@:5432/db", postgresAddress{}, form},
		{"postgres://u@h", postgresAddress{}, form},
		{"postgres://u@h/", postgresAddress{}, form},
		{"postgres://u@h?host=x", postgresAddress{}, form},
		{"postgres://u@h:port/db", postgresAddress{}, form},
		{"postgres://u@%2Frun%2Fpostgresql/db", postgresAddress{}, form},
		{"postgres://u@h/db#x", postgresAddress{}, form},
		{"postgres://u@h/db?%zz=x", postgresAddress{}, form},
		{"postgres://u@h1,h2/db", postgresAddress{}, "names more than one host"},
		{"postgres://u@h1:1,h2:2/db", postgresAddress{}, "names more than one host"},
		{"postgres://pullcue@my-project.iam@h/db", postgresAddress{}, "has more than one @: write %40 for an @ in the user name"},

		{"postgres://u:hunter2@h/db", postgresAddress{}, password},
		{"postgres://u:@h/db", postgresAddress{}, password},
		{"postgres://u@h/db?password=hunter2", postgresAddress{}, password},
		{"postgres://u@h/db?pass%77ord=hunter2", postgresAddress{}, password},
		{"postgres://u%3Ahunter2@h/db", postgresAddress{}, password},
		{"postgres://u@h/db&password=hunter2", postgresAddress{}, password},
		{"postgres://u@h/db;PASSWORD=hunter2", postgresAddress{}, password},
		{"postgres://u@h/db password = hunter2", postgresAddress{}, password},
		{"postgres://u@h/db%3Fpassword=hunter2", postgresAddress{}, password},
		{"postgres://u@h/db&pwd=hunter2", postgresAddress{}, inName},
		{"postgres://u@h/db%26pwd=hunter2", postgresAddress{}, inName},
		{"postgres://u@h/db;pwd=hunter2?sslmode=disable", postgresAddress{}, inName},
		{"postgres://u@h;password=hunter2/db", postgresAddress{}, password},
		{"postgres://u@h/db?sslrootcert=/ca.pem;password%3Dhunter2", postgresAddress{}, password},

		{"postgres://u@h/db?passfile=/x", postgresAddress{}, `has the parameter "passfile", and PullCue accepts only sslmode, sslrootcert, sslcert, sslkey, connect_timeout, options, application_name`},
		{"postgres://u@h/db?ssl=true", postgresAddress{}, `has the parameter "ssl"`},
		{"postgres://u@h/db?servicefile=/x", postgresAddress{}, `has the parameter "servicefile"`},
		{"postgres://u@h/db?host=x", postgresAddress{}, `has the parameter "host"`},
		{"postgres://u@h/db?pool_max_conns=50", postgresAddress{}, `has the parameter "pool_max_conns"`},
		{"postgres://u@h/db?SSLMODE=disable", postgresAddress{}, `has the parameter "SSLMODE"`},
		{"postgres://u@h/db?sslmode=disable&", postgresAddress{}, noValue},
		{"postgres://u@h/db?sslmode", postgresAddress{}, noValue},
		{"postgres://u@h/db?hunter2", postgresAddress{}, noValue},
		{"postgres://u@h/db?options=-csearch_path=x", postgresAddress{}, "has a value of options that cannot be read: write %3D for an = in it"},
		{"postgres://u@h/db?options=%zz", postgresAddress{}, "has a value of options that cannot be read"},
	} {
		got, err := parsePostgresURL(tt.url)
		if tt.err != "" {
			if err == nil || !strings.Contains(err.Error(), tt.err) {
				t.Errorf("%s: %v, want %q", tt.url, err, tt.err)
			}
			continue
		}
		if tt.want.params == nil {
			tt.want.params = map[string]string{}
		}
		if err != nil || !reflect.DeepEqual(got, tt.want) {
			t.Errorf("%s: %+v, %v, want %+v", tt.url, got, err, tt.want)
		}
		// The driver reads the same from the URL.
		cfg, err := pgx.ParseConfig(strings.Split(tt.url, "?")[0])
		if err != nil {
			t.Fatal(err)
		}
		if host := strings.Trim(strings.TrimSuffix(got.host, ":5433"), "[]"); cfg.User != got.user || cfg.Database != got.database || cfg.Host != host {
			t.Errorf("%s: the driver reads the user %s, the host %s and the database %s", tt.url, cfg.User, cfg.Host, cfg.Database)
		}
	}
}

// What the driver refuses is refused with an error of PullCue's own.
func TestPostgresDriverRefusals(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing.pem")
	notPEM := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(notPEM, []byte("text"), 0o600); err != nil {
		t.Fatal(err)
	}
	cert, _ := newCA(t, time.Now().Add(time.Hour))
	const driver = "the Postgres driver does not accept the store URL"
	for params, want := range map[string]string{
		"/db?sslmode=yes":              driver,
		"/db?connect_timeout=soon":     driver,
		"/db?sslrootcert=" + notPEM:    driver,
		"/db?sslcert=" + cert:          driver,
		":99999/db":                    driver,
		"/db?sslmode=":                 "",
		"/db?sslrootcert=" + missing:   "reading the file that sslrootcert in the store URL names: open " + missing,
		"/db?sslkey=" + missing:        "reading the file that sslkey in the store URL names: open " + missing,
		"/db?application_name=a%00b":   driver,
		"/db?options=-c%20a%3Db%20-cc": "",
	} {
		url := "postgres://someone@db.invalid" + params
		a, err := parsePostgresURL(url)
		if err != nil {
			t.Errorf("%s: %v", url, err)
			continue
		}
		_, err = postgresConfig(url, a, Options{})
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "someone")) {
			t.Errorf("%s: %v, want %q and not the URL", url, err, want)
		}
	}
}

// The driver has a list of its own of what the URL may have, for a name that
// parsePostgresURL lets through and should not.
func TestPostgresDriverAllowedKeys(t *testing.T) {
	a := postgresAddress{user: "u", host: "h", database: "db"}
	for _, param := range []string{"pool_max_conns=50", "service=x", "search_path=x"} {
		if _, err := postgresConfig("postgres://u@h/db?"+param, a, Options{}); err == nil || !strings.Contains(err.Error(), "the Postgres driver does not accept the store URL") {
			t.Errorf("%s: %v", param, err)
		}
	}
}

func TestPostgresConfig(t *testing.T) {
	// A password file that fits every server is not used.
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.WriteFile(filepath.Join(home, ".pgpass"), []byte("*:*:*:*:from-a-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	config := func(url, password string) *pgx.ConnConfig {
		t.Helper()
		a, err := parsePostgresURL(url)
		if err != nil {
			t.Fatal(err)
		}
		cfg, err := postgresConfig(url, a, Options{PostgresPassword: password})
		if err != nil {
			t.Fatal(err)
		}
		if cfg.MaxConns != 4 || cfg.PingTimeout != 2*time.Second || cfg.MaxConnLifetime != time.Hour || cfg.MaxConnIdleTime != 30*time.Minute {
			t.Errorf("the pool's settings are %+v", cfg)
		}
		return cfg.ConnConfig
	}
	if c := config("postgres://u@h/db", ""); c.Password != "" || c.ConnectTimeout != 15*time.Second || c.Port != 5432 {
		t.Errorf("password %q, timeout %s, port %d", c.Password, c.ConnectTimeout, c.Port)
	}
	if c := config("postgres://u@h/db?connect_timeout=3", "secret"); c.Password != "secret" || c.ConnectTimeout != 3*time.Second {
		t.Errorf("password %q, timeout %s", c.Password, c.ConnectTimeout)
	}
}

// Every variable that the driver takes settings from is refused. The list is
// compared with the driver's own source, since a new version can add one.
func TestPostgresVariablesRefused(t *testing.T) {
	file, _ := runtime.FuncForPC(reflect.ValueOf(pgconn.ParseConfig).Pointer()).FileLine(0)
	source, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("reading the driver's source: %v", err)
	}
	var driver []string
	for _, m := range regexp.MustCompile(`"(PG[A-Z_]+)":`).FindAllSubmatch(source, -1) {
		driver = append(driver, string(m[1]))
	}
	ours := slices.Clone(postgresVariables)
	slices.Sort(driver)
	slices.Sort(ours)
	if !slices.Equal(ours, driver) {
		t.Errorf("PullCue refuses %v, and the driver reads %v", ours, driver)
	}
	for _, v := range postgresVariables {
		t.Run(v, func(t *testing.T) {
			t.Setenv(v, "")
			a := postgresAddress{user: "u", host: "db.invalid", database: "db"}
			if _, err := postgresConfig("postgres://u@db.invalid/db", a, Options{}); (err != nil) != (v == "PGSSLCERTMODE") || err != nil && !strings.HasPrefix(err.Error(), v+" is set") {
				t.Errorf("empty: %v", err)
			}
			t.Setenv(v, "hunter2")
			_, err := Open(context.Background(), "postgres://u@db.invalid/db", Options{})
			if err == nil || !strings.HasPrefix(err.Error(), v+" is set") || strings.Contains(err.Error(), "hunter2") {
				t.Errorf("got %v", err)
			}
		})
	}
}

// A password that somebody puts in the URL is in no error and in no name,
// however it breaks the URL.
func TestPostgresPasswordNotShown(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, password := range []string{"hunter2", "12hunter2", "hunt/er2", "hunt?er2", "hunt#er2", "hunt@er2", "hunt:er2", "hunt%er2", "hunt er2", "12/er2=hunt", "12?er2=hunt", "12/x?er2=hunt", "12?hunt&er2=x", "[hunt]er2", "hunt\ner2", "hunt,er2"} {
		for _, form := range []string{
			"postgres://u:%s@h.invalid/db", "postgresql://u:%s@h.invalid:5432/db?sslmode=disable", "postgres://u@my.iam:%s@h.invalid/db", "postgres://u%%40my.iam:%s@h.invalid/db",
			"postgres://:%s@h.invalid/db", "postgres://u:%s@h.invalid", "postgres://u:%s/db", "postgres://u:%s@", "postgres://u@h.invalid/db?password=%s",
			"postgres://u@h.invalid/db?sslmode=disable&password=%s", "postgres://u@h.invalid/db?sslpassword=%s",
			"postgres://u%%3A%s@h.invalid/db", "postgres://u@h.invalid/db&password=%s", "postgres://u@h.invalid/db&pwd=%s", "postgres://u@h.invalid/db;password=%s", "postgres://u@h.invalid/db password=%s",
			"postgres://u@h.invalid/db%%3Fpassword=%s", "postgres://u@h.invalid;password=%s/db", "postgres://u@h.invalid/db?sslrootcert=/ca.pem;password=%s",
			"host=h.invalid port=5439 user=u password=%s dbname=db", "u:%s@h.invalid/db", "postgres:/u:%s@h.invalid/db", "postgres:u:%s@h.invalid/db",
			"postgres//u:%s@h.invalid/db", "POSTGRES://u:%s@h.invalid/db", "mysql://u:%s@h.invalid/db", "%s://u@h.invalid/db",
		} {
			url := fmt.Sprintf(form, password)
			var log bytes.Buffer
			_, err := Open(ctx, url, Options{Log: slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug}))})
			if err == nil {
				t.Errorf("Open(%q) succeeded", url)
				continue
			}
			name, _ := Describe(url)
			for _, part := range []string{"hunt", "er2"} {
				for what, text := range map[string]string{"error": err.Error(), "error with its parts": fmt.Sprintf("%+v", err), "name": name, "log": log.String()} {
					if strings.Contains(text, part) {
						t.Errorf("%q: the %s shows a part of the password: %s", url, what, text)
					}
				}
			}
		}
	}
}

// The password that PullCue is given is in no error, in no name and not in the
// log.
func TestPostgresConfiguredPasswordNotShown(t *testing.T) {
	db := postgrestest.New(t)
	user := newRole(t, db)
	const password = "hunter2"
	db.Exec(t, "ALTER ROLE "+user+" PASSWORD '"+password+"'")
	db.Exec(t, "GRANT CREATE ON SCHEMA public TO "+user)
	var log bytes.Buffer
	opts := Options{PostgresPassword: password, Log: slog.New(slog.NewJSONHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug}))}
	url := db.URL(user, "sslmode=disable")
	p, err := openPostgres(context.Background(), url, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.Close() }()
	// The user may not sign in any more, and its connections are closed.
	db.Exec(t, "ALTER ROLE "+user+" NOLOGIN")
	db.Exec(t, "SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE usename = '"+user+"'")
	_, getErr := p.Get(context.Background(), "k")
	for range 4 {
		if getErr != nil && strings.Contains(getErr.Error(), "may not sign in") {
			break
		}
		_, getErr = p.Get(context.Background(), "k")
	}
	if getErr == nil || !strings.Contains(getErr.Error(), `reading "k": the user `+user+" may not sign in") {
		t.Errorf("got %v", getErr)
	}
	_, openErr := openPostgres(context.Background(), url, opts)
	if openErr == nil {
		t.Error("the store opened for a user who may not sign in")
	}
	opts.Log.Error("failed", "err", getErr)
	opts.Log.Error("failed", "err", openErr)
	name, _ := Describe(url)
	for _, text := range []string{fmt.Sprintf("%+v", getErr), fmt.Sprintf("%+v", openErr), name, log.String()} {
		if strings.Contains(text, password) {
			t.Errorf("the password is shown: %s", text)
		}
	}
}

// proxy passes connections on to a server until it is told to stop, when those
// that are open go on without passing anything.
type proxy struct {
	listener net.Listener

	mu    sync.Mutex
	conns []net.Conn
	stuck map[net.Conn]bool
}

// newProxy starts a proxy to a server, on a free port of the address host.
func newProxy(t *testing.T, host, to string) *proxy {
	t.Helper()
	l, err := net.Listen("tcp", net.JoinHostPort(host, "0"))
	if err != nil {
		t.Fatal(err)
	}
	x := &proxy{listener: l, stuck: map[net.Conn]bool{}}
	t.Cleanup(x.close)
	go func() {
		for {
			in, err := l.Accept()
			if err != nil {
				return
			}
			out, err := net.Dial("tcp", to)
			if err != nil {
				_ = in.Close()
				continue
			}
			x.mu.Lock()
			x.conns = append(x.conns, in, out)
			x.mu.Unlock()
			go x.pass(in, out, in)
			go x.pass(out, in, in)
		}
	}()
	return x
}

// pass copies from one connection to the other. in names the pair.
func (x *proxy) pass(from, to, in net.Conn) {
	b := make([]byte, 32<<10)
	for {
		n, err := from.Read(b)
		x.mu.Lock()
		stuck := x.stuck[in]
		x.mu.Unlock()
		if stuck {
			if err != nil {
				return
			}
			continue
		}
		if err != nil {
			_ = to.Close()
			return
		}
		if _, err := to.Write(b[:n]); err != nil {
			return
		}
	}
}

// close closes every connection.
func (x *proxy) close() {
	_ = x.listener.Close()
	x.mu.Lock()
	defer x.mu.Unlock()
	for _, c := range x.conns {
		_ = c.Close()
	}
}

// stop leaves the connections that are open without an answer from here on.
func (x *proxy) stop() {
	x.mu.Lock()
	defer x.mu.Unlock()
	for _, c := range x.conns {
		x.stuck[c] = true
	}
}

// A connection that died while it was idle costs an operation the 2 seconds of
// its test, and not the operation.
func TestPostgresIdleConnectionTested(t *testing.T) {
	db := postgrestest.New(t)
	x := newProxy(t, "127.0.0.1", db.Host)
	through := *db
	through.Host = x.listener.Addr().String()
	p := openPostgresDB(t, &through, "sslmode=disable")
	mustCreate(t, p, "k", `1`)
	time.Sleep(1200 * time.Millisecond)
	x.stop()
	start := time.Now()
	mustGet(t, p, "k")
	if took := time.Since(start); took < postgresPingTimeout || took > 2*postgresPingTimeout {
		t.Errorf("the operation took %s, want a little over %s", took, postgresPingTimeout)
	}
}

// After a failover that ends no connection, every one in the pool is dead. The
// first operation tests them one after another, and then opens a new one.
func TestPostgresAllConnectionsDead(t *testing.T) {
	for _, params := range []string{"sslmode=disable", "sslmode=require"} {
		t.Run(params, func(t *testing.T) {
			ctx := context.Background()
			db := postgrestest.New(t)
			t.Parallel()
			x := newProxy(t, "127.0.0.1", db.Host)
			through := *db
			through.Host = x.listener.Addr().String()
			p := openPostgresDB(t, &through, params)
			mustPut(t, p, Record{Key: "k", Value: json.RawMessage(`1`)})
			var conns []*pgxpool.Conn
			for range postgresMaxConns {
				c, err := p.pool.Acquire(ctx)
				if err != nil {
					t.Fatal(err)
				}
				conns = append(conns, c)
			}
			for _, c := range conns {
				c.Release()
			}
			time.Sleep(1200 * time.Millisecond)
			x.stop()
			// The operation has more time than PullCue gives it, so that a slow machine
			// does not fail the test. The driver alone needs 17 seconds.
			p.timeout = 30 * time.Second
			start := time.Now()
			mustGet(t, p, "k")
			took := time.Since(start)
			t.Logf("the operation took %s", took)
			if least := postgresMaxConns * postgresPingTimeout; took < least || took > least+4*time.Second {
				t.Errorf("the operation took %s, want a little over %s", took, least)
			}
			start = time.Now()
			if err := p.Close(); err != nil || time.Since(start) > 5*time.Second {
				t.Errorf("closing the store took %s, %v", time.Since(start), err)
			}
		})
	}
}

// fullAddress gives an address on which every new connection waits: its server
// takes none, and the system's queue for it is full.
func fullAddress(t *testing.T) string {
	t.Helper()
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Close(fd) })
	if err := syscall.Bind(fd, &syscall.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}}); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Listen(fd, 0); err != nil {
		t.Fatal(err)
	}
	name, err := syscall.Getsockname(fd)
	if err != nil {
		t.Fatal(err)
	}
	addr := fmt.Sprintf("127.0.0.1:%d", name.(*syscall.SockaddrInet4).Port)
	for range 20 {
		c, err := net.DialTimeout("tcp", addr, 200*time.Millisecond)
		if err != nil {
			return addr
		}
		t.Cleanup(func() { _ = c.Close() })
	}
	t.Fatal("the queue does not fill up")
	return ""
}

// An address that takes no connections is given up after 5 seconds, or sooner if
// connect_timeout says so.
func TestPostgresAddressSilent(t *testing.T) {
	addr := fullAddress(t)
	for params, want := range map[string]time.Duration{"sslmode=disable": postgresDialTimeout, "sslmode=disable&connect_timeout=1": time.Second} {
		start := time.Now()
		_, err := openPostgres(context.Background(), "postgres://u@"+addr+"/db?"+params, Options{})
		if took := time.Since(start); err == nil || !strings.Contains(err.Error(), "the Postgres server "+addr+" cannot be reached") || took < want-100*time.Millisecond || took > want+3*time.Second {
			t.Errorf("%s: %v after %s, want it after %s", params, err, took, want)
		}
	}
}

// A server that takes a connection and says nothing is given up on after
// connect_timeout.
func TestPostgresSilentServer(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() { _, _ = io.Copy(io.Discard, c) }()
		}
	}()
	start := time.Now()
	_, err = openPostgres(context.Background(), "postgres://u@"+l.Addr().String()+"/db?connect_timeout=1", Options{})
	if took := time.Since(start); err == nil || !strings.Contains(err.Error(), "did not answer in time") || took > 5*time.Second {
		t.Errorf("after %s: %v", took, err)
	}
}

// A name can have several addresses, and the message is about the one where
// something answered. The server here refuses encryption, at 127.0.0.2 alone. At
// ::1 the connection is refused, and at 127.0.0.1 it runs out of time.
func TestPostgresAddressThatAnswered(t *testing.T) {
	_, port, err := net.SplitHostPort(fullAddress(t))
	if err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", "127.0.0.2:"+port)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			_, _ = io.ReadFull(c, make([]byte, 8))
			_, _ = c.Write([]byte("N"))
			_ = c.Close()
		}
	}()
	const noTLS, late = "server refused TLS connection", "did not answer in time"
	for _, tt := range []struct {
		addresses []string
		want      string
	}{
		{[]string{"::1", "127.0.0.2"}, noTLS},
		{[]string{"127.0.0.2", "::1"}, noTLS},
		{[]string{"127.0.0.1", "127.0.0.2"}, noTLS},
		{[]string{"127.0.0.2", "127.0.0.1"}, noTLS},
		{[]string{"::1", "127.0.0.1"}, late},
	} {
		cfg, err := pgconn.ParseConfig("postgres://u@localhost:" + port + "/db?sslmode=require&connect_timeout=1")
		if err != nil {
			t.Fatal(err)
		}
		cfg.LookupFunc = func(context.Context, string) ([]string, error) { return tt.addresses, nil }
		_, err = pgconn.ConnectConfig(context.Background(), cfg)
		if err == nil || strings.Count(err.Error(), "\n") < 2 {
			t.Fatalf("%v: %v, want the errors of two attempts", tt.addresses, err)
		}
		p := &Postgres{addr: postgresAddress{host: "localhost:" + port}}
		err = p.explain(err)
		if !strings.Contains(err.Error(), tt.want) || strings.Contains(err.Error(), "dial") || tt.want == noTLS && strings.Contains(err.Error(), "deadline") {
			t.Errorf("%v: %v, want only %q", tt.addresses, err, tt.want)
		}
	}
}

// The socket's deadline can end an attempt just before the context's does. The
// message is the same.
func TestPostgresSocketDeadline(t *testing.T) {
	cfg, err := pgconn.ParseConfig("postgres://u@h/db?sslmode=require")
	if err != nil {
		t.Fatal(err)
	}
	cfg.LookupFunc = func(context.Context, string) ([]string, error) { return []string{"::1", "127.0.0.1"}, nil }
	cfg.DialFunc = func(_ context.Context, network, addr string) (net.Conn, error) {
		cause := error(syscall.ECONNREFUSED)
		if strings.HasPrefix(addr, "127.") {
			cause = os.ErrDeadlineExceeded
		}
		return nil, &net.OpError{Op: "dial", Net: network, Err: cause}
	}
	_, err = pgconn.ConnectConfig(context.Background(), cfg)
	p := &Postgres{addr: postgresAddress{host: "h"}}
	if err = p.explain(err); !strings.Contains(err.Error(), "did not answer in time") || !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("got %v", err)
	}
}

// A statement that runs out of time fails, and the store works afterwards.
func TestPostgresStatementTimeout(t *testing.T) {
	ctx := context.Background()
	db := postgrestest.New(t)
	p := openPostgresDB(t, db, "")
	v := mustCreate(t, p, "k", `1`)
	tx, err := db.Conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `UPDATE pullcue_records SET value = '2' WHERE key = 'k'`); err != nil {
		t.Fatal(err)
	}
	p.timeout = 500 * time.Millisecond
	if _, err := p.Put(ctx, Record{Key: "k", Value: json.RawMessage(`3`), Version: v}); !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), `writing "k"`) {
		t.Errorf("a Put that waits for a lock: %v", err)
	}
	// The driver asks Postgres to cancel the statement. If the lock went first, the
	// Put would still be made.
	for waiting := true; waiting; {
		err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT FROM pg_locks WHERE NOT granted AND pg_backend_pid() = ANY (pg_blocking_pids(pid)))`).Scan(&waiting)
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	p.timeout = postgresStatementTimeout
	if r := mustGet(t, p, "k"); string(r.Value) != `1` {
		t.Errorf("the value is %s", r.Value)
	}
}

// outsideAddress gives an address of this machine that is not a loopback one.
func outsideAddress(t *testing.T) string {
	t.Helper()
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && n.IP.IsGlobalUnicast() {
			return n.IP.String()
		}
	}
	t.Skip("this machine has only loopback addresses")
	return ""
}

// The warning is for a connection to another machine alone, and it comes once.
func TestPostgresUnencryptedWarning(t *testing.T) {
	db := postgrestest.New(t)
	warned := func(host, params string) int {
		t.Helper()
		var log bytes.Buffer
		at := *db
		at.Host = host
		p, err := openPostgres(context.Background(), at.URL(db.User, params), Options{PostgresPassword: db.Password, Log: slog.New(slog.NewTextHandler(&log, nil))})
		if err != nil {
			t.Fatal(err)
		}
		// Several connections give one warning.
		var wg sync.WaitGroup
		for range 20 {
			wg.Go(func() { _, _ = p.Get(context.Background(), "k") })
		}
		wg.Wait()
		_ = p.Close()
		return strings.Count(log.String(), "the connection to the Postgres server is not encrypted")
	}
	if n := warned(db.Host, "sslmode=disable"); n != 0 {
		t.Errorf("%d warnings for this machine", n)
	}
	host := newProxy(t, outsideAddress(t), db.Host).listener.Addr().String()
	if n := warned(host, "sslmode=disable"); n != 1 {
		t.Errorf("%d warnings for a connection to %s without encryption, want 1", n, host)
	}
	// Without sslmode the driver tries encryption first, and the server has it.
	if n := warned(host, ""); n != 0 {
		t.Errorf("%d warnings for a connection to %s with encryption", n, host)
	}
}
