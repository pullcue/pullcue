// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"bytes"
	"cmp"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// The Postgres backend keeps every record as one row of the table
// pullcue_records: the key, the value as text, a random UUID that is new on
// every write, and the expiry. PullCue creates the table if it is missing, and
// never changes it.
const postgresCreateTable = `CREATE TABLE IF NOT EXISTS pullcue_records (
    key     text COLLATE "C" PRIMARY KEY,
    value   text NOT NULL,
    version uuid NOT NULL,
    expires timestamptz
)`

// The statements of the operations. Each is sent by itself, so Postgres commits
// it by itself.
const (
	postgresGet    = `SELECT value, version, expires FROM pullcue_records WHERE key = $1`
	postgresCreate = `INSERT INTO pullcue_records (key, value, version, expires) VALUES ($1, $2, $3, $4)
ON CONFLICT (key) DO NOTHING`
	postgresPut = `INSERT INTO pullcue_records (key, value, version, expires) VALUES ($1, $2, $3, $4)
ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, version = EXCLUDED.version, expires = EXCLUDED.expires`
	postgresPutVersion = `UPDATE pullcue_records SET value = $2, version = $3, expires = $4 WHERE key = $1 AND version = $5`
	postgresDelete     = `DELETE FROM pullcue_records WHERE key = $1`
	// The two lists are completed with a page's size.
	postgresList    = `SELECT key, value, version, expires FROM pullcue_records WHERE key %s ORDER BY key LIMIT %d`
	postgresExpired = `SELECT key FROM pullcue_records WHERE expires < $1 AND key > $2 ORDER BY key LIMIT %d`
)

// postgresOldest is the oldest major version of Postgres that PullCue starts on.
const postgresOldest = 15

// postgresMaxKey is the longest key the store takes, in bytes. Postgres itself
// takes up to 2,704 bytes in the primary key's index.
const postgresMaxKey = 1500

// postgresPageSize is how many rows one statement of a list reads.
const postgresPageSize = 500

const (
	// postgresMaxConns is the most connections one copy of PullCue opens.
	postgresMaxConns = 4
	// postgresStatementTimeout limits each statement, with the wait for a
	// connection, as well as the caller's context.
	postgresStatementTimeout = 10 * time.Second
	// postgresConnectTimeout limits the opening of a connection, unless the
	// store URL sets connect_timeout.
	postgresConnectTimeout = 15 * time.Second
	// postgresDialTimeout limits the part of it in which the server takes the
	// connection. The driver's requests to cancel a statement have this limit too.
	postgresDialTimeout = 5 * time.Second
	// postgresPingTimeout limits the test of a connection that has been idle.
	postgresPingTimeout = 2 * time.Second
)

// The SQLSTATE codes of Postgres's errors that the backend tells apart.
const (
	pgInvalidPassword       = "28P01"
	pgInvalidAuthorization  = "28000"
	pgInsufficientPrivilege = "42501"
	pgNoDatabase            = "3D000"
)

// cloudSQLRefusal starts Cloud SQL's message when it refuses a token. It gives the
// same one whether the role, the instance's flag or the token's scope is wrong.
// Postgres's own messages with that code have other reasons.
const cloudSQLRefusal = "Cloud SQL IAM "

// postgresTokenScope is the OAuth scope of a login to Cloud SQL.
const postgresTokenScope = "https://www.googleapis.com/auth/sqlservice.login"

// postgresTokenTimeout limits each request for a token that is made with a
// credentials file, unless Options has another limit.
const postgresTokenTimeout = 10 * time.Second

// postgresTokenWarning is the least time between two warnings that there is no
// token.
const postgresTokenWarning = 5 * time.Minute

// PullCue's variables, named here only in messages: the values arrive in Open's
// arguments.
const (
	storeURLVariable            = "PULLCUE_STORE_URL"
	postgresPasswordVariable    = "PULLCUE_POSTGRES_PASSWORD"
	postgresAuthVariable        = "PULLCUE_POSTGRES_AUTH"
	postgresCredentialsVariable = "PULLCUE_POSTGRES_GOOGLE_CREDENTIALS_FILE"
)

// postgresParameters are the parameters that a Postgres store URL may have. All
// of them are libpq's.
var postgresParameters = []string{"sslmode", "sslrootcert", "sslcert", "sslkey", "connect_timeout", "options", "application_name"}

// postgresVariables are the environment variables from which the driver takes
// what the store URL leaves out.
var postgresVariables = []string{
	"PGHOST", "PGPORT", "PGDATABASE", "PGUSER", "PGPASSWORD", "PGPASSFILE", "PGAPPNAME", "PGCONNECT_TIMEOUT",
	"PGSSLMODE", "PGSSLKEY", "PGSSLCERT", "PGSSLCERTMODE", "PGSSLSNI", "PGSSLROOTCERT", "PGSSLPASSWORD", "PGSSLNEGOTIATION",
	"PGTARGETSESSIONATTRS", "PGSERVICE", "PGSERVICEFILE", "PGTZ", "PGOPTIONS",
	"PGMINPROTOCOLVERSION", "PGMAXPROTOCOLVERSION", "PGCHANNELBINDING", "PGREQUIREAUTH",
}

// postgresAddress is what a Postgres store URL names.
type postgresAddress struct {
	user string
	// host has the port if the URL gives one.
	host     string
	database string
	params   map[string]string
}

// isPostgresURL reports whether a store URL has one of Postgres's two schemes.
func isPostgresURL(storeURL string) bool {
	return strings.HasPrefix(storeURL, schemePostgres) || strings.HasPrefix(storeURL, schemePostgresql)
}

// passwordInURL finds a password that is given by name, wherever it is in the
// URL. It also finds sslpassword.
var passwordInURL = regexp.MustCompile(`(?i)password\s*=`)

// parsePostgresURL reads a store URL of the form
// postgres://<user>@<host>:<port>/<database>, with parameters. No error shows
// the URL, which may have a password in it by mistake.
func parsePostgresURL(storeURL string) (postgresAddress, error) {
	bad := func(format string, args ...any) (postgresAddress, error) {
		return postgresAddress{}, fmt.Errorf("the store URL "+format, args...)
	}
	const form = "is not of the form postgres://<user>@<host>:<port>/<database>"
	hasPassword := func() (postgresAddress, error) {
		return bad("has a password in it: take it out. The password of the database user goes in %s", postgresPasswordVariable)
	}
	decoded, err := url.PathUnescape(storeURL)
	if err != nil {
		decoded = storeURL
	}
	if passwordInURL.MatchString(decoded) {
		return hasPassword()
	}
	_, rest, _ := strings.Cut(storeURL, "://")
	// A password can hold any character, so what follows its first / or ? would
	// be read as another part of the URL. With one @ at most, and no colon before
	// it, there is no password before the host.
	user, tail, hasUser := strings.Cut(rest, "@")
	switch {
	case hasUser && strings.Contains(user, ":"):
		return hasPassword()
	case strings.Contains(tail, "@"):
		return bad("has more than one @: write %%40 for an @ in the user name, and set a password in %s", postgresPasswordVariable)
	case !hasUser || strings.ContainsAny(user, "/?") || strings.Contains(rest, "#"):
		return bad(form)
	}
	if end := strings.IndexAny(tail, "/?"); end >= 0 && strings.Contains(tail[:end], ",") {
		return bad("names more than one host")
	}
	// The error of url.Parse shows the URL.
	u, err := url.Parse(storeURL)
	if err != nil {
		return bad(form)
	}
	if strings.Contains(u.User.Username(), ":") {
		// The colon was written as %3A.
		return hasPassword()
	}
	a := postgresAddress{user: u.User.Username(), host: u.Host, database: strings.TrimPrefix(u.Path, "/"), params: map[string]string{}}
	if a.user == "" || u.Hostname() == "" || a.database == "" {
		return bad(form)
	}
	if strings.Contains(a.database, "=") && strings.ContainsAny(a.database, "&;") {
		return bad("has a parameter in the name of the database: write a ? before the first parameter, and an & before each other one")
	}
	if u.RawQuery == "" {
		return a, nil
	}
	for pair := range strings.SplitSeq(u.RawQuery, "&") {
		rawName, rawValue, hasValue := strings.Cut(pair, "=")
		if !hasValue {
			return bad("has a parameter without a value, and PullCue accepts only %s", strings.Join(postgresParameters, ", "))
		}
		name, err := url.PathUnescape(rawName)
		if err != nil {
			return bad(form)
		}
		if !slices.Contains(postgresParameters, name) {
			return bad("has the parameter %q, and PullCue accepts only %s", name, strings.Join(postgresParameters, ", "))
		}
		value, err := url.PathUnescape(rawValue)
		if err != nil || strings.Contains(rawValue, "=") {
			return bad("has a value of %s that cannot be read: write %%3D for an = in it, and %%25 for a %%", name)
		}
		a.params[name] = value
	}
	return a, nil
}

// postgresConfig gives the driver's configuration for a Postgres store URL.
func postgresConfig(storeURL string, a postgresAddress, opts Options) (*pgxpool.Config, error) {
	for _, v := range postgresVariables {
		// The driver ignores one that is empty, but for PGSSLCERTMODE.
		if value, ok := os.LookupEnv(v); value != "" || ok && v == "PGSSLCERTMODE" {
			return nil, fmt.Errorf("%s is set, and PullCue does not use Postgres's own variables: unset it, and use %s and %s", v, storeURLVariable, postgresPasswordVariable)
		}
	}
	for _, name := range []string{"sslrootcert", "sslcert", "sslkey"} {
		path := a.params[name]
		if path == "" || name == "sslrootcert" && path == "system" {
			continue
		}
		if _, err := os.ReadFile(path); err != nil {
			return nil, fmt.Errorf("reading the file that %s in the store URL names: %w", name, err)
		}
	}
	// The driver's own error can show a part of a password.
	refused := errors.New("the Postgres driver does not accept the store URL: check the port, the values of sslmode and connect_timeout, and that the files of certificates and keys are PEM files that belong together")
	// The pool reads the URL without a list of allowed keys, so the list is
	// checked first.
	allowed := pgx.ParseConfigOptions{ParseConfigOptions: pgconn.ParseConfigOptions{
		ConnStringAllowedKeys: append([]string{"user", "host", "port", "database"}, postgresParameters...),
	}}
	if _, err := pgx.ParseConfigWithOptions(storeURL, allowed); err != nil {
		return nil, refused
	}
	cfg, err := pgxpool.ParseConfig(storeURL)
	if err != nil {
		return nil, refused
	}
	cfg.MaxConns = postgresMaxConns
	cfg.PingTimeout = postgresPingTimeout
	cfg.BeforeClose = closeAtOnce
	conn := cfg.ConnConfig
	// This also replaces a password from a password file, which the driver reads.
	conn.Password = opts.PostgresPassword
	if conn.ConnectTimeout == 0 {
		conn.ConnectTimeout = postgresConnectTimeout
	}
	conn.DialFunc = (&net.Dialer{Timeout: postgresDialTimeout}).DialContext
	// A Put with a version relies on this isolation: when it has waited for
	// another writer, it looks at the row again and finds another version.
	conn.RuntimeParams["default_transaction_isolation"] = "read committed"
	// The database or the role can have another encoding as its default, and
	// Postgres would then convert the values.
	conn.RuntimeParams["client_encoding"] = "UTF8"
	cfg.AfterConnect = warnUnencrypted(opts.log(), a.host)
	if opts.PostgresGoogleIAM {
		if !verifiesServer(conn) {
			return nil, fmt.Errorf("with %s=google-iam PullCue sends the Postgres server a Google token, so it has to check the server's certificate first: set sslmode=verify-ca or sslmode=verify-full in %s, and sslrootcert to the path of the server's CA certificate", postgresAuthVariable, storeURLVariable)
		}
		fetch, err := googleTokenFetcher(opts.PostgresGoogleCredentialsFile, postgresCredentialsVariable, postgresTokenScope, cmp.Or(opts.TokenTimeout, postgresTokenTimeout))
		if err != nil {
			return nil, err
		}
		asked := "the machine's metadata server, or the token service of the credentials that Google's discovery found,"
		if opts.PostgresGoogleCredentialsFile != "" {
			asked = "Google's token service"
		}
		cfg.BeforeConnect = tokenAsPassword(newGoogleTokens(fetch), asked, opts.log(), a.host)
	}
	return cfg, nil
}

// verifiesServer reports whether the driver checks the server's certificate in
// every attempt that it makes to connect. Without a TLS configuration an attempt
// is not encrypted. With sslmode=verify-ca the driver turns Go's own check off,
// and checks the certificate in a function.
func verifiesServer(c *pgx.ConnConfig) bool {
	verifies := func(t *tls.Config) bool {
		return t != nil && (!t.InsecureSkipVerify || t.VerifyPeerCertificate != nil)
	}
	return verifies(c.TLSConfig) && !slices.ContainsFunc(c.Fallbacks, func(f *pgconn.FallbackConfig) bool { return !verifies(f.TLSConfig) })
}

// tokenAsPassword gives a function that the pool calls before it opens a
// connection. It sets the connection's password to a Google token. A connection
// that is already open is left alone when its token ends, because Cloud SQL
// leaves it open too. asked says who gives the tokens.
//
// The function also logs a failure, but not one after another, and only once there
// has been a token: before that the store does not open, and gives the reason. The
// operation that waits for a connection can run out of time first, and its error
// then does not say why.
func tokenAsPassword(tokens *googleTokens, asked string, log *slog.Logger, host string) func(context.Context, *pgx.ConnConfig) error {
	var mu sync.Mutex
	var had bool
	var logged time.Time
	return func(ctx context.Context, c *pgx.ConnConfig) error {
		ctx, cancel := context.WithTimeout(ctx, c.ConnectTimeout)
		defer cancel()
		token, err := tokens.token(ctx)
		mu.Lock()
		defer mu.Unlock()
		if err == nil {
			had = true
			c.Password = token
			return nil
		}
		if errors.Is(err, context.Canceled) {
			return err
		}
		if errors.Is(err, context.DeadlineExceeded) {
			err = fmt.Errorf("%s did not answer in time: check that PullCue can reach it", asked)
		}
		if had && (logged.IsZero() || time.Since(logged) >= postgresTokenWarning) {
			logged = time.Now()
			log.Warn("could not get a Google token to sign in to the Postgres server, so no new connection can be opened", "server", host, "err", err)
		}
		return fmt.Errorf("PullCue could not get a Google token to sign in to the Postgres server: %w", err)
	}
}

// closeAtOnce closes the network connection of a connection that the driver has
// given up, because a statement or a test ran out of time. The driver asks the
// server to cancel the statement, and then waits up to 15 seconds for the server
// to end the connection. The pool gives the place to no other connection until
// then, and Close waits too.
//
// With it, an operation that finds the pool's 4 connections dead takes a little
// over 8 seconds, 2 for the test of each, and then succeeds on a new one. An
// address that takes no connections holds a place for 5 seconds,
// postgresDialTimeout. Only a server that takes the request to cancel and never
// answers it holds one for the 15.
func closeAtOnce(c *pgx.Conn) {
	if c.IsClosed() {
		_ = c.PgConn().Conn().Close()
	}
}

// warnUnencrypted gives a function that the pool calls with each new
// connection. It logs a warning, once, if a connection to another machine is
// not encrypted.
func warnUnencrypted(log *slog.Logger, host string) func(context.Context, *pgx.Conn) error {
	var once sync.Once
	return func(_ context.Context, c *pgx.Conn) error {
		info := c.PgConn().ConnectionInfo()
		if addr, err := netip.ParseAddrPort(info.Address); info.TLS != nil || err == nil && addr.Addr().Unmap().IsLoopback() {
			return nil
		}
		once.Do(func() {
			log.Warn("the connection to the Postgres server is not encrypted; to encrypt it, set sslmode in "+storeURLVariable, "server", host)
		})
		return nil
	}
}

// Postgres is a Store in one table of a Postgres database.
//
// A record's version is a random UUID that PullCue makes for each write, so a
// record that is deleted and created again does not repeat one.
//
// No statement is sent a second time. One that ran out of time, or whose
// connection broke, may have been carried out all the same.
type Postgres struct {
	pool *pgxpool.Pool
	addr postgresAddress
	// iam is set if PullCue signs in with a Google token.
	iam      bool
	pageSize int
	timeout  time.Duration
}

var (
	_ Store   = (*Postgres)(nil)
	_ Expirer = (*Postgres)(nil)
)

// openPostgres opens the database a Postgres store URL names, creates the table
// if it is missing, and checks that PullCue can use both.
func openPostgres(ctx context.Context, storeURL string, opts Options) (*Postgres, error) {
	addr, err := parsePostgresURL(storeURL)
	if err != nil {
		return nil, err
	}
	cfg, err := postgresConfig(storeURL, addr, opts)
	if err != nil {
		return nil, err
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("preparing the connections to the Postgres server: %w", err)
	}
	p := &Postgres{pool: pool, addr: addr, iam: opts.PostgresGoogleIAM, pageSize: postgresPageSize, timeout: postgresStatementTimeout}
	if err := p.check(ctx); err != nil {
		pool.Close()
		return nil, err
	}
	return p, nil
}

// check finds out whether PullCue can use the server, the table and its rows,
// so that a database it cannot use is reported when PullCue starts.
func (p *Postgres) check(ctx context.Context) error {
	c, err := p.pool.Acquire(ctx)
	if err != nil {
		return p.explain(err)
	}
	defer c.Release()
	if err := p.checkServer(ctx, c); err != nil {
		return err
	}
	t, err := p.checkTable(ctx, c)
	if err != nil {
		return err
	}
	return p.checkRights(ctx, c, t)
}

// postgresServer is what a server says of itself.
type postgresServer struct {
	// number is the version as a number, such as 180007 for 18.7.
	number            int
	version, encoding string
	replica           bool
}

func (p *Postgres) checkServer(ctx context.Context, c *pgxpool.Conn) error {
	ctx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()
	var s postgresServer
	err := c.QueryRow(ctx, `SELECT current_setting('server_version_num')::int, current_setting('server_version'),
current_setting('server_encoding'), pg_is_in_recovery()`).Scan(&s.number, &s.version, &s.encoding, &s.replica)
	if err != nil {
		return fmt.Errorf("asking the Postgres server for its version: %w", err)
	}
	return s.judge()
}

// judge says why PullCue cannot use the server, if it cannot.
func (s postgresServer) judge() error {
	switch {
	case s.number < postgresOldest*10000:
		return fmt.Errorf("the server runs Postgres %s, and PullCue needs Postgres %d or later", s.version, postgresOldest)
	case s.encoding != "UTF8":
		return fmt.Errorf("the database has the encoding %s, and PullCue needs a database with the encoding UTF8", s.encoding)
	case s.replica:
		return fmt.Errorf("the Postgres server is a replica, which can only be read: set the address of the primary in %s", storeURLVariable)
	}
	return nil
}

// postgresTable is the form of a table called pullcue_records.
type postgresTable struct {
	// kind and persistence are the letters of pg_class: r is an ordinary table,
	// p a permanent one and u an unlogged one.
	kind, persistence string
	columns           map[string]postgresColumn
	// rowSecurity is set if policies decide which rows the user can reach.
	rowSecurity bool
}

type postgresColumn struct {
	typ, collation string
	// primary is set if the column alone is the table's primary key.
	primary bool
}

// checkTable looks for the table, creates it if it is missing, and checks its
// form.
func (p *Postgres) checkTable(ctx context.Context, c *pgxpool.Conn) (postgresTable, error) {
	t, found, err := p.findTable(ctx, c)
	if err != nil {
		return t, err
	}
	if !found {
		createErr := p.createTable(ctx, c)
		// Another copy of PullCue may have created the table at the same time, and
		// Postgres then refuses one of the two in spite of IF NOT EXISTS.
		if t, found, err = p.findTable(ctx, c); err != nil {
			return t, errors.Join(createErr, err)
		}
		if !found {
			if pe, ok := errors.AsType[*pgconn.PgError](createErr); ok && pe.Code == pgInsufficientPrivilege {
				return t, fmt.Errorf("the table pullcue_records was not found in the schemas that the user %s looks in, in the database %s, and the user may not create it: have it created with the statement on the install page, or give the user the right to create tables in the schema. If the table is in another schema, name that one with options=-csearch_path%%3D<schema> in %s (%w)", p.addr.user, p.addr.database, storeURLVariable, createErr)
			}
			if createErr == nil {
				createErr = errors.New("Postgres reported no error")
			}
			return t, fmt.Errorf("the table pullcue_records was not found in the schemas that the user %s looks in, in the database %s, and could not be created: %w", p.addr.user, p.addr.database, createErr)
		}
	}
	return t, t.judge()
}

func (p *Postgres) createTable(ctx context.Context, c *pgxpool.Conn) error {
	ctx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()
	_, err := c.Exec(ctx, postgresCreateTable)
	return err
}

// findTable reads the form of the table that the statements use: the first one
// on the connection's search path.
func (p *Postgres) findTable(ctx context.Context, c *pgxpool.Conn) (t postgresTable, found bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()
	fail := func(err error) (postgresTable, bool, error) {
		return postgresTable{}, false, fmt.Errorf("looking for the table pullcue_records: %w", err)
	}
	err = c.QueryRow(ctx, `SELECT relkind::text, relpersistence::text, row_security_active(oid) FROM pg_class
WHERE oid = to_regclass('pullcue_records')`).Scan(&t.kind, &t.persistence, &t.rowSecurity)
	if errors.Is(err, pgx.ErrNoRows) {
		return postgresTable{}, false, nil
	}
	if err != nil {
		return fail(err)
	}
	rows, err := c.Query(ctx, `SELECT a.attname, format_type(a.atttypid, a.atttypmod), coalesce(l.collname, ''),
    EXISTS (SELECT FROM pg_index i WHERE i.indrelid = a.attrelid AND i.indisprimary AND i.indnkeyatts = 1 AND i.indkey[0] = a.attnum)
FROM pg_attribute a LEFT JOIN pg_collation l ON l.oid = a.attcollation
WHERE a.attrelid = to_regclass('pullcue_records') AND a.attnum > 0 AND NOT a.attisdropped`)
	if err != nil {
		return fail(err)
	}
	t.columns = map[string]postgresColumn{}
	var name string
	var col postgresColumn
	_, err = pgx.ForEachRow(rows, []any{&name, &col.typ, &col.collation, &col.primary}, func() error {
		t.columns[name] = col
		return nil
	})
	if err != nil {
		return fail(err)
	}
	return t, true, nil
}

// judge says why PullCue cannot use the table, if it cannot. Columns that
// PullCue does not know are left to whoever added them.
func (t postgresTable) judge() error {
	switch {
	case t.kind != "r":
		return errors.New("pullcue_records is not an ordinary table: PullCue needs one, created with the statement on the install page")
	case t.persistence != "p":
		return errors.New("the table pullcue_records is not logged, so the database can lose what PullCue has written there: correct it with ALTER TABLE pullcue_records SET LOGGED")
	}
	for _, want := range []struct{ name, typ string }{
		{"key", "text"}, {"value", "text"}, {"version", "uuid"}, {"expires", "timestamp with time zone"},
	} {
		switch col, ok := t.columns[want.name]; {
		case !ok:
			return fmt.Errorf("the table pullcue_records has no column %s: PullCue needs the table that the statement on the install page creates", want.name)
		case col.typ != want.typ:
			return fmt.Errorf("the column %s of the table pullcue_records has the type %s, and PullCue needs %s: PullCue needs the table that the statement on the install page creates", want.name, col.typ, want.typ)
		}
	}
	key := t.columns["key"]
	switch {
	case !key.primary:
		return errors.New("the column key is not the primary key of the table pullcue_records: PullCue needs the table that the statement on the install page creates")
	case key.collation != "C" && key.collation != "POSIX":
		return fmt.Errorf(`the column key of the table pullcue_records has the collation %q, and PullCue needs "C", which puts keys in the order of their bytes: correct it with ALTER TABLE pullcue_records ALTER COLUMN key TYPE text COLLATE "C"`, key.collation)
	}
	return nil
}

// checkRights adds a row, reads it, changes it and deletes it with the
// statements that the store uses, in a transaction that it rolls back.
func (p *Postgres) checkRights(ctx context.Context, c *pgxpool.Conn, t postgresTable) (err error) {
	ctx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()
	tx, err := c.Begin(ctx)
	if err != nil {
		return fmt.Errorf("checking the rights on the table pullcue_records: %w", err)
	}
	defer func() {
		if rollbackErr := tx.Rollback(ctx); err == nil && rollbackErr != nil {
			err = fmt.Errorf("checking the rights on the table pullcue_records: %w", rollbackErr)
		}
	}()
	// The key is one that no other copy of PullCue uses, which would have to wait
	// for this transaction.
	key, v1, v2 := "check/"+newVersion(), newVersion(), newVersion()
	for _, s := range []struct {
		what, sql string
		args      []any
	}{
		{"add", postgresCreate, []any{key, "{}", v1, nil}},
		{"read", postgresGet, []any{key}},
		{"change", postgresPutVersion, []any{key, "{}", v2, nil, v1}},
		{"change", postgresPut, []any{key, "{}", v1, nil}},
		{"delete", postgresDelete, []any{key}},
	} {
		tag, err := tx.Exec(ctx, s.sql, s.args...)
		pe, _ := errors.AsType[*pgconn.PgError](err)
		denied := pe != nil && pe.Code == pgInsufficientPrivilege
		grant := "GRANT SELECT, INSERT, UPDATE, DELETE ON pullcue_records TO " + pgx.Identifier{p.addr.user}.Sanitize()
		switch {
		case t.rowSecurity && (denied || err == nil && tag.RowsAffected() != 1):
			// Postgres leaves out the rows that no policy lets the user read, change or
			// delete, and reports no error.
			cause := ""
			if err != nil {
				cause = fmt.Sprintf(" (%s)", err)
			}
			return fmt.Errorf("the user %s may not %s rows in the table pullcue_records, which has row-level security: turn that off with ALTER TABLE pullcue_records DISABLE ROW LEVEL SECURITY, or give the user a policy for all rows, and give it the rights with %s%s", p.addr.user, s.what, grant, cause)
		case denied:
			return fmt.Errorf("the user %s may not %s rows in the table pullcue_records: give it the rights with %s (%w)", p.addr.user, s.what, grant, err)
		case err != nil:
			return fmt.Errorf("checking that PullCue can %s rows in the table pullcue_records: %w", s.what, err)
		case tag.RowsAffected() != 1:
			return fmt.Errorf("checking that PullCue can %s rows in the table pullcue_records: the statement reached %d rows, not 1", s.what, tag.RowsAffected())
		}
	}
	return nil
}

// ranOutOfTime reports whether err is a timeout. A connection attempt gives its
// socket the deadline of the context, and either of the two can end it first.
func ranOutOfTime(err error) bool {
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded)
}

// connectFailure leaves out of err the attempts that say less than another one. The
// driver tries each address of a name in turn, such as ::1 and 127.0.0.1 for
// localhost, and gives the errors of them all. An attempt that got an answer says
// most. After it comes one that ran out of time, although with a short
// connect_timeout it may not have connected either, and then one that could not
// connect.
func connectFailure(err error) error {
	attempts, ok := err.(interface{ Unwrap() []error })
	if !ok {
		return err
	}
	var answered, late []error
	for _, attempt := range attempts.Unwrap() {
		dial, isNet := errors.AsType[*net.OpError](attempt)
		switch {
		case ranOutOfTime(attempt):
			late = append(late, attempt)
		case !isNet || dial.Op != "dial":
			answered = append(answered, attempt)
		}
	}
	switch {
	case len(answered) > 0:
		return errors.Join(answered...)
	case len(late) > 0:
		return errors.Join(late...)
	}
	return err
}

// explain gives the reason why a connection could not be opened, in words that
// say what to look at. Any other error is returned as it is.
func (p *Postgres) explain(err error) error {
	connect, ok := errors.AsType[*pgconn.ConnectError](err)
	if !ok {
		return err
	}
	ce := connectFailure(errors.Unwrap(connect))
	if pe, ok := errors.AsType[*pgconn.PgError](ce); ok {
		switch {
		case p.iam && pe.Code == pgInvalidPassword:
			return fmt.Errorf("the Postgres server %s refused the login of %s, because the service account is not a database user of the instance: add it with gcloud sql users create %s --instance=<instance> --type=cloud_iam_service_account. The user in %s has to be the service account's email address without .gserviceaccount.com (%w)", p.addr.host, p.addr.user, p.addr.user, storeURLVariable, pe)
		case p.iam && pe.Code == pgInvalidAuthorization && strings.HasPrefix(pe.Message, cloudSQLRefusal):
			return fmt.Errorf("the Postgres server %s refused the Google token of %s: check that the service account has the role roles/cloudsql.instanceUser, that the instance has the flag cloudsql.iam_authentication turned on, and, if PullCue runs on a VM, that the access scopes of the machine include cloud-platform (%w)", p.addr.host, p.addr.user, pe)
		}
		switch pe.Code {
		case pgInvalidPassword:
			return fmt.Errorf("the Postgres server %s refused the password of the user %s: check %s, and the user in %s (%w)", p.addr.host, p.addr.user, postgresPasswordVariable, storeURLVariable, pe)
		case pgInvalidAuthorization, pgInsufficientPrivilege:
			return fmt.Errorf("the user %s may not sign in to the database %s on the Postgres server %s: %w", p.addr.user, p.addr.database, p.addr.host, pe)
		case pgNoDatabase:
			return fmt.Errorf("the database %s does not exist on the Postgres server %s: %w", p.addr.database, p.addr.host, pe)
		}
		return fmt.Errorf("the Postgres server %s refused the connection: %w", p.addr.host, pe)
	}
	if invalid, ok := errors.AsType[x509.CertificateInvalidError](ce); ok && invalid.Reason == x509.Expired {
		return fmt.Errorf("the certificate of the Postgres server %s, or the CA certificate that signed it, has expired or is not valid yet: replace it, and check the clock of the machine that PullCue runs on (%w)", p.addr.host, invalid)
	}
	name, isName := errors.AsType[x509.HostnameError](ce)
	cause := certificateError(ce)
	if root := p.addr.params["sslrootcert"]; (isName || cause != nil) && (root == "" || root == "system") {
		// The driver also checks the name with sslmode=verify-ca then, and the name
		// is checked first.
		if isName {
			cause = name
		}
		return fmt.Errorf("the certificate of the Postgres server %s was refused, and %s names no CA certificate: set sslrootcert to the path of the server's CA certificate, or, if the certificate is from a CA that the system trusts, use a host that is a name in it (%w)", p.addr.host, storeURLVariable, cause)
	}
	if isName {
		return fmt.Errorf("the certificate of the Postgres server %s is for another name: the host in %s has to be a name in the certificate, which on Cloud SQL ends with a dot (%w)", p.addr.host, storeURLVariable, name)
	}
	if cause != nil {
		return fmt.Errorf("the certificate of the Postgres server %s was refused: check that the file that sslrootcert names in %s has the server's CA certificate (%w)", p.addr.host, storeURLVariable, cause)
	}
	if dns, ok := errors.AsType[*net.DNSError](ce); ok {
		return fmt.Errorf("the Postgres server %s cannot be reached: %w", p.addr.host, dns)
	}
	if ranOutOfTime(ce) {
		return fmt.Errorf("the Postgres server %s cannot be reached, because it did not answer in time: %w", p.addr.host, context.DeadlineExceeded)
	}
	if dial, ok := errors.AsType[*net.OpError](ce); ok && dial.Op == "dial" {
		return fmt.Errorf("the Postgres server %s cannot be reached: %w", p.addr.host, dial)
	}
	// The driver's text has a line for each attempt.
	return fmt.Errorf("connecting to the Postgres server %s: %s", p.addr.host, strings.ReplaceAll(ce.Error(), "\n", "; "))
}

// certificateError gives the reason why a server's certificate was refused, or
// nil if err has another cause.
func certificateError(err error) error {
	if verify, ok := errors.AsType[*tls.CertificateVerificationError](err); ok {
		return verify.Err
	}
	// The driver checks the certificate itself with sslmode=verify-ca.
	if unknown, ok := errors.AsType[x509.UnknownAuthorityError](err); ok {
		return unknown
	}
	if invalid, ok := errors.AsType[x509.CertificateInvalidError](err); ok {
		return invalid
	}
	return nil
}

// wrap names the operation that failed.
func (p *Postgres) wrap(op string, err error) error {
	return fmt.Errorf("%s: %w", op, p.explain(err))
}

// checkPostgresText refuses text that Postgres would refuse. PullCue builds no
// such key or value, so this is a guard, as checkPostgresKey is.
func checkPostgresText(what string, b []byte) error {
	switch {
	case bytes.IndexByte(b, 0) >= 0:
		return fmt.Errorf("the Postgres store cannot hold %s with a NUL byte", what)
	case !utf8.Valid(b):
		return fmt.Errorf("the Postgres store cannot hold %s that is not UTF-8", what)
	}
	return nil
}

// checkPostgresKey refuses an empty key, one that is too long, and one that
// Postgres would refuse.
func checkPostgresKey(key string) error {
	switch {
	case key == "":
		return errors.New("the Postgres store cannot hold an empty key")
	case len(key) > postgresMaxKey:
		return fmt.Errorf("the Postgres store cannot hold the key %.40q…, which is longer than %d bytes", key, postgresMaxKey)
	}
	return checkPostgresText(fmt.Sprintf("the key %q,", key), []byte(key))
}

func checkPostgresRecord(r Record) error {
	if err := checkPostgresKey(r.Key); err != nil {
		return err
	}
	return checkPostgresText(fmt.Sprintf("a value, that of %q,", r.Key), r.Value)
}

// newVersion gives the version of one write.
func newVersion() string { return uuid.NewV4().String() }

// Get implements Store.
func (p *Postgres) Get(ctx context.Context, key string) (Record, error) {
	if err := checkPostgresKey(key); err != nil {
		return Record{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()
	r := Record{Key: key}
	err := scanRecord(p.pool.QueryRow(ctx, postgresGet, key), &r)
	if errors.Is(err, pgx.ErrNoRows) {
		return Record{}, ErrNotFound
	}
	if err != nil {
		return Record{}, p.wrap(fmt.Sprintf("reading %q", key), err)
	}
	return r, nil
}

// scanRecord reads a row's value, version and expiry into r, after the columns
// that first is for.
func scanRecord(row pgx.Row, r *Record, first ...any) error {
	var value []byte
	var version string
	var expires *time.Time
	if err := row.Scan(append(first, &value, &version, &expires)...); err != nil {
		return err
	}
	r.Value, r.Version = json.RawMessage(value), Version(version)
	if expires != nil {
		r.Expires = normalExpiry(*expires)
	}
	return nil
}

// Put implements Store.
func (p *Postgres) Put(ctx context.Context, r Record) (Version, error) {
	sql, more := postgresPut, []any(nil)
	if r.Version != "" {
		sql, more = postgresPutVersion, []any{string(r.Version)}
	}
	v, written, err := p.write(ctx, sql, r, more...)
	if err != nil {
		return "", p.wrap(fmt.Sprintf("writing %q", r.Key), err)
	}
	if !written {
		return "", ErrConflict
	}
	return v, nil
}

// Create implements Store.
func (p *Postgres) Create(ctx context.Context, r Record) (Version, error) {
	v, written, err := p.write(ctx, postgresCreate, r)
	if err != nil {
		return "", p.wrap(fmt.Sprintf("creating %q", r.Key), err)
	}
	if !written {
		return "", ErrExists
	}
	return v, nil
}

// write runs a statement that writes r under a new version, and reports whether
// it wrote a row. The statement's first four arguments are the row's columns,
// and more has any others.
func (p *Postgres) write(ctx context.Context, sql string, r Record, more ...any) (v Version, written bool, err error) {
	if err := checkPostgresRecord(r); err != nil {
		return "", false, err
	}
	ctx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()
	var expires *time.Time
	if exp := normalExpiry(r.Expires); !exp.IsZero() {
		expires = &exp
	}
	version := newVersion()
	tag, err := p.pool.Exec(ctx, sql, append([]any{r.Key, string(r.Value), version, expires}, more...)...)
	if err != nil {
		return "", false, err
	}
	return Version(version), tag.RowsAffected() > 0, nil
}

// Delete implements Store.
func (p *Postgres) Delete(ctx context.Context, key string) error {
	if err := checkPostgresKey(key); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()
	if _, err := p.pool.Exec(ctx, postgresDelete, key); err != nil {
		return p.wrap(fmt.Sprintf("deleting %q", key), err)
	}
	return nil
}

// prefixEnd gives the first string after every string that starts with prefix,
// in the order of their bytes, or "" if there is none. It raises the last code
// point and not the last byte, so that the result is UTF-8 like the prefix.
func prefixEnd(prefix string) string {
	for prefix != "" {
		last, size := utf8.DecodeLastRuneInString(prefix)
		prefix = prefix[:len(prefix)-size]
		switch last {
		case utf8.MaxRune:
			// Nothing comes after it, so the code point before it is raised.
			continue
		case 0xD7FF:
			// The code points from here to 0xDFFF are surrogates, which UTF-8 leaves
			// out.
			last = 0xDFFF
		}
		return prefix + string(last+1)
	}
	return ""
}

// List implements Store. It reads a page at a time, each with a statement of
// its own.
func (p *Postgres) List(ctx context.Context, prefix string) ([]Record, error) {
	if err := checkPostgresText(fmt.Sprintf("a key that starts with %q,", prefix), []byte(prefix)); err != nil {
		return nil, err
	}
	bound, args := "", []any{prefix}
	if end := prefixEnd(prefix); end != "" {
		bound, args = " AND key < $2", append(args, end)
	}
	var out []Record
	for from := ">= $1"; ; from = "> $1" {
		page, err := p.listPage(ctx, fmt.Sprintf(postgresList, from+bound, p.pageSize), args)
		if err != nil {
			return nil, p.wrap(fmt.Sprintf("listing %q", prefix), err)
		}
		out = append(out, page...)
		if len(page) < p.pageSize {
			return out, nil
		}
		args[0] = page[len(page)-1].Key
	}
}

func (p *Postgres) listPage(ctx context.Context, sql string, args []any) ([]Record, error) {
	ctx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()
	rows, err := p.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (r Record, err error) {
		err = scanRecord(row, &r, &r.Key)
		return r, err
	})
}

// Expired implements Expirer. The keys are in key order.
func (p *Postgres) Expired(ctx context.Context, before time.Time) ([]string, error) {
	var keys []string
	for last := ""; ; last = keys[len(keys)-1] {
		page, err := p.expiredPage(ctx, before, last)
		if err != nil {
			return nil, p.wrap("finding expired records", err)
		}
		keys = append(keys, page...)
		if len(page) < p.pageSize {
			return keys, nil
		}
	}
}

func (p *Postgres) expiredPage(ctx context.Context, before time.Time, last string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()
	rows, err := p.pool.Query(ctx, fmt.Sprintf(postgresExpired, p.pageSize), before, last)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// Close implements Store. It closes the connections.
func (p *Postgres) Close() error {
	p.pool.Close()
	return nil
}
