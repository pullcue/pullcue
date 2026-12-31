// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	mrand "math/rand/v2"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"

	"github.com/pullcue/pullcue/internal/httpclient"
)

// The Firestore backend keeps every record as one document in the
// collection firestoreCollection. Its ID is the record's key, escaped by
// escapeKey. The document has at most three fields: the value as a string,
// the expiry as a timestamp, and a random string that is new on every write.
const (
	firestoreCollection = "records"
	fieldValue          = "value"
	fieldExpires        = "expires"
	fieldWrite          = "write"
)

// firestoreMaxID is the longest document ID Firestore accepts, in bytes.
const firestoreMaxID = 1500

// firestoreCallTimeout limits each call to Firestore, as well as the
// caller's context.
const firestoreCallTimeout = 10 * time.Second

// firestoreIDEnd is a byte greater than every byte escapeKey writes. The IDs
// under a prefix are those from escapeKey(prefix) up to, but not including,
// escapeKey(prefix) followed by this byte.
const firestoreIDEnd = "~"

// idSafe reports whether escapeKey keeps byte c as it is.
func idSafe(c byte) bool {
	return 'A' <= c && c <= 'Z' || 'a' <= c && c <= 'z' || '0' <= c && c <= '9' ||
		c == '-' || c == '_' || c == '.'
}

// escapeKey gives the document ID of a key. Every byte that is not a letter,
// a digit, '-', '_' or '.' becomes '%' and two upper-case hex digits. The
// escaping works byte by byte, so a key starts with a prefix exactly when its
// ID starts with the prefix's ID. It changes the order: '/' sorts after '-'
// and '.', and "%2F" sorts before them.
func escapeKey(key string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	b.Grow(len(key))
	for i := 0; i < len(key); i++ {
		c := key[i]
		if idSafe(c) {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hex[c>>4])
		b.WriteByte(hex[c&0xF])
	}
	return b.String()
}

// unescapeID gives the key of a document ID that escapeKey wrote.
func unescapeID(id string) (string, error) {
	var b strings.Builder
	b.Grow(len(id))
	for i := 0; i < len(id); i++ {
		c := id[i]
		switch {
		case idSafe(c):
			b.WriteByte(c)
		case c == '%' && i+2 < len(id) && isUpperHex(id[i+1]) && isUpperHex(id[i+2]):
			b.WriteByte(unhex(id[i+1])<<4 | unhex(id[i+2]))
			i += 2
		default:
			return "", fmt.Errorf("the document ID %q is not an escaped key", id)
		}
	}
	return b.String(), nil
}

func isUpperHex(c byte) bool { return '0' <= c && c <= '9' || 'A' <= c && c <= 'F' }

func unhex(c byte) byte {
	if c <= '9' {
		return c - '0'
	}
	return c - 'A' + 10
}

// checkKey refuses a key whose document ID Firestore would refuse: an empty
// key, ".", "..", a key that matches __.*__, and a key whose ID is longer
// than 1,500 bytes. PullCue builds no such key, so this is a guard.
func checkKey(key string) error {
	id := escapeKey(key)
	switch {
	case key == "":
		return errors.New("the Firestore store cannot hold an empty key")
	case id == "." || id == "..":
		return fmt.Errorf("the Firestore store cannot hold the key %q", key)
	case len(id) >= 4 && strings.HasPrefix(id, "__") && strings.HasSuffix(id, "__"):
		return fmt.Errorf("the Firestore store cannot hold the key %q, which Firestore reserves", key)
	case len(id) > firestoreMaxID:
		return fmt.Errorf("the Firestore store cannot hold the key %.40q…, whose document ID would be longer than %d bytes", key, firestoreMaxID)
	}
	return nil
}

// idRange gives the document IDs of the keys that start with prefix: those
// from start up to, but not including, end.
func idRange(prefix string) (start, end string) {
	start = escapeKey(prefix)
	return start, start + firestoreIDEnd
}

// parseFirestoreURL reads a store URL of the form firestore://<project> or
// firestore://<project>/<database>. The database is "(default)" when the URL
// names none.
func parseFirestoreURL(storeURL string) (project, database string, err error) {
	rest, ok := strings.CutPrefix(storeURL, schemeFirestore)
	if !ok {
		return "", "", fmt.Errorf("the store URL %q is not a Firestore URL", storeURL)
	}
	bad := func() (string, string, error) {
		return "", "", fmt.Errorf("the store URL %q is not of the form firestore://<project> or firestore://<project>/<database>", storeURL)
	}
	project, database, hasDB := strings.Cut(rest, "/")
	if !validResourceName(project) {
		return bad()
	}
	if !hasDB {
		return project, "(default)", nil
	}
	if !validResourceName(database) {
		return bad()
	}
	return project, database, nil
}

// validResourceName reports whether s can be a project or database ID in a
// Firestore path: not empty, and only letters, digits and "-_.:()".
func validResourceName(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !idSafe(c) && !strings.ContainsRune(":()", rune(c)) {
			return false
		}
	}
	return true
}

// The JSON of Firestore's REST API, version 1, as far as the backend uses it.

// fsValue is one field's value. Exactly one member is set.
type fsValue struct {
	StringValue    *string `json:"stringValue,omitempty"`
	TimestampValue *string `json:"timestampValue,omitempty"`
	ReferenceValue *string `json:"referenceValue,omitempty"`
}

func fsString(s string) fsValue    { return fsValue{StringValue: &s} }
func fsTimestamp(s string) fsValue { return fsValue{TimestampValue: &s} }
func fsReference(s string) fsValue { return fsValue{ReferenceValue: &s} }

// fsDocument is a document, as read or as written.
type fsDocument struct {
	Name       string             `json:"name,omitempty"`
	Fields     map[string]fsValue `json:"fields,omitempty"`
	CreateTime string             `json:"createTime,omitempty"`
	UpdateTime string             `json:"updateTime,omitempty"`
}

// fsPrecondition is a write's currentDocument: the document must exist or
// not, or must have the update time.
type fsPrecondition struct {
	Exists     *bool  `json:"exists,omitempty"`
	UpdateTime string `json:"updateTime,omitempty"`
}

// fsWrite is one write of a commit: an update or a delete.
type fsWrite struct {
	Update          *fsDocument     `json:"update,omitempty"`
	Delete          string          `json:"delete,omitempty"`
	CurrentDocument *fsPrecondition `json:"currentDocument,omitempty"`
}

// key gives the store key of the document a write is for, for a log line.
func (w fsWrite) key() string {
	name := w.Delete
	if w.Update != nil {
		name = w.Update.Name
	}
	id := name[strings.LastIndexByte(name, '/')+1:]
	if k, err := unescapeID(id); err == nil {
		return k
	}
	return id
}

// fsCommitRequest is the body of documents:commit.
type fsCommitRequest struct {
	Writes []fsWrite `json:"writes"`
}

// fsCommitResponse is the answer of documents:commit. A delete's write
// result has no update time.
type fsCommitResponse struct {
	WriteResults []struct {
		UpdateTime string `json:"updateTime,omitempty"`
	} `json:"writeResults"`
	CommitTime string `json:"commitTime"`
}

// fsBatchGetRequest is the body of documents:batchGet.
type fsBatchGetRequest struct {
	Documents []string `json:"documents"`
}

// fsBatchGetResult is one element of the answer of documents:batchGet: the
// document, or the name of a document that does not exist.
type fsBatchGetResult struct {
	Found    *fsDocument `json:"found,omitempty"`
	Missing  string      `json:"missing,omitempty"`
	ReadTime string      `json:"readTime,omitempty"`
}

// fsQueryRequest is the body of documents:runQuery.
type fsQueryRequest struct {
	StructuredQuery fsQuery `json:"structuredQuery"`
}

type fsQuery struct {
	Select  *fsProjection  `json:"select,omitempty"`
	From    []fsCollection `json:"from"`
	Where   *fsFilter      `json:"where,omitempty"`
	OrderBy []fsOrder      `json:"orderBy,omitempty"`
	StartAt *fsCursor      `json:"startAt,omitempty"`
	Limit   int            `json:"limit,omitempty"`
}

type fsProjection struct {
	Fields []fsFieldRef `json:"fields"`
}

type fsCollection struct {
	CollectionID string `json:"collectionId"`
}

type fsFieldRef struct {
	FieldPath string `json:"fieldPath"`
}

type fsFilter struct {
	CompositeFilter *fsCompositeFilter `json:"compositeFilter,omitempty"`
	FieldFilter     *fsFieldFilter     `json:"fieldFilter,omitempty"`
}

type fsCompositeFilter struct {
	Op      string     `json:"op"`
	Filters []fsFilter `json:"filters"`
}

type fsFieldFilter struct {
	Field fsFieldRef `json:"field"`
	Op    string     `json:"op"`
	Value fsValue    `json:"value"`
}

type fsOrder struct {
	Field     fsFieldRef `json:"field"`
	Direction string     `json:"direction,omitempty"`
}

// fsCursor is a query's startAt. With Before false, the query starts after
// the position the values give.
type fsCursor struct {
	Values []fsValue `json:"values"`
	Before bool      `json:"before"`
}

// fsQueryResult is one element of the answer of documents:runQuery. An
// element may have no document: an empty result is one such element.
type fsQueryResult struct {
	Document *fsDocument `json:"document,omitempty"`
	ReadTime string      `json:"readTime,omitempty"`
	Done     bool        `json:"done,omitempty"`
}

// fsErrorBody is the body Google sends with an error.
type fsErrorBody struct {
	Error struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Status  string `json:"status"`
	} `json:"error"`
}

// collectionName is the name of the records collection in a database:
// projects/<project>/databases/<database>/documents/records.
func collectionName(project, database string) string {
	return "projects/" + project + "/databases/" + database + "/documents/" + firestoreCollection
}

// encodeDocument gives the document that holds r, with the name and the
// write value given. The expiry is written to the microsecond.
func encodeDocument(name string, r Record, write string) fsDocument {
	fields := map[string]fsValue{
		fieldValue: fsString(string(r.Value)),
		fieldWrite: fsString(write),
	}
	if exp := normalExpiry(r.Expires); !exp.IsZero() {
		fields[fieldExpires] = fsTimestamp(exp.Format(time.RFC3339Nano))
	}
	return fsDocument{Name: name, Fields: fields}
}

// decodeDocument gives the record a document holds. collection is the
// collection's name, from collectionName. A document outside the
// collection, with no update time, or with no value is damaged.
func decodeDocument(collection string, doc fsDocument) (Record, error) {
	id, ok := strings.CutPrefix(doc.Name, collection+"/")
	if !ok || id == "" || strings.Contains(id, "/") {
		return Record{}, fmt.Errorf("the stored document %q is damaged: it is not in the collection %s", doc.Name, collection)
	}
	key, err := unescapeID(id)
	if err != nil {
		return Record{}, fmt.Errorf("the stored document %q is damaged: %w", doc.Name, err)
	}
	v, ok := doc.Fields[fieldValue]
	if !ok || v.StringValue == nil {
		return Record{}, fmt.Errorf("the stored record %q is damaged: it has no value", key)
	}
	if doc.UpdateTime == "" {
		return Record{}, fmt.Errorf("the stored record %q is damaged: it has no update time", key)
	}
	r := Record{Key: key, Value: json.RawMessage(*v.StringValue), Version: Version(doc.UpdateTime)}
	if e, ok := doc.Fields[fieldExpires]; ok {
		if e.TimestampValue == nil {
			return Record{}, fmt.Errorf("the stored record %q is damaged: its expiry is not a timestamp", key)
		}
		t, err := time.Parse(time.RFC3339Nano, *e.TimestampValue)
		if err != nil {
			return Record{}, fmt.Errorf("the stored record %q is damaged: its expiry: %w", key, err)
		}
		r.Expires = normalExpiry(t)
	}
	return r, nil
}

// The status names of Google's errors that the backend acts on.
const (
	fsNotFound           = "NOT_FOUND"
	fsAlreadyExists      = "ALREADY_EXISTS"
	fsFailedPrecondition = "FAILED_PRECONDITION"
	fsAborted            = "ABORTED"
	fsPermissionDenied   = "PERMISSION_DENIED"
)

// firestoreError is an answer from Firestore that is not 200. Its text has
// the method, the path, Google's HTTP status, status name and message, and
// never a request header.
type firestoreError struct {
	Method     string
	Path       string
	HTTPStatus int
	// Status is Google's status name, such as ALREADY_EXISTS. It is empty
	// when the body was not Google's error JSON.
	Status  string
	Message string
}

func (e *firestoreError) Error() string {
	status := e.Status
	if status == "" {
		status = "no status"
	}
	return fmt.Sprintf("Firestore answered %s %s with %d %s: %s", e.Method, e.Path, e.HTTPStatus, status, e.Message)
}

// kind gives the status name if it is one of those the backend acts on:
// NOT_FOUND, ALREADY_EXISTS, FAILED_PRECONDITION, ABORTED or
// PERMISSION_DENIED. Otherwise it is empty. The status name decides, not
// the HTTP status: ALREADY_EXISTS and ABORTED are both 409.
func (e *firestoreError) kind() string {
	switch e.Status {
	case fsNotFound, fsAlreadyExists, fsFailedPrecondition, fsAborted, fsPermissionDenied:
		return e.Status
	}
	return ""
}

// firestoreKind gives the kind of err if it is a firestoreError, and
// otherwise "".
func firestoreKind(err error) string {
	var fe *firestoreError
	if errors.As(err, &fe) {
		return fe.kind()
	}
	return ""
}

// fsClient sends requests to Firestore's REST API.
type fsClient struct {
	http *http.Client
	// base is the API's root URL, ending in "/v1/".
	base string
}

// maxErrorText is how much of a body that is not Google's error JSON goes
// into an error.
const maxErrorText = 200

// do sends one request, with in as its JSON body if it is not nil, and reads
// a 200 answer's JSON into out if it is not nil. path is relative to the
// base URL and already escaped. Any other answer is a *firestoreError.
func (c *fsClient) do(ctx context.Context, method, path string, in, out any) error {
	ctx, cancel := context.WithTimeout(ctx, firestoreCallTimeout)
	defer cancel()
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return fmt.Errorf("encoding the request %s %s: %w", method, path, err)
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return fmt.Errorf("building the request %s %s: %w", method, path, err)
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		// The error of http.Client.Do names the method and the URL, which
		// hold no secret, and never the headers.
		return fmt.Errorf("calling Firestore: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("reading Firestore's answer to %s %s: %w", method, path, err)
	}
	if resp.StatusCode != http.StatusOK {
		return decodeError(method, path, resp.StatusCode, data)
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("reading Firestore's answer to %s %s: %w", method, path, err)
	}
	return nil
}

// decodeError gives the error for an answer that is not 200. Google sends
// its error JSON on its own, or as the one element of an array.
func decodeError(method, path string, httpStatus int, data []byte) *firestoreError {
	e := &firestoreError{Method: method, Path: path, HTTPStatus: httpStatus}
	var one fsErrorBody
	var many []fsErrorBody
	switch {
	case json.Unmarshal(data, &one) == nil && one.Error.Status != "":
		e.Status, e.Message = one.Error.Status, one.Error.Message
	case json.Unmarshal(data, &many) == nil && len(many) > 0 && many[0].Error.Status != "":
		e.Status, e.Message = many[0].Error.Status, many[0].Error.Message
	default:
		text := strings.TrimSpace(string(data))
		if len(text) > maxErrorText {
			text = text[:maxErrorText] + "…"
		}
		if text == "" {
			text = http.StatusText(httpStatus)
		}
		e.Message = text
	}
	return e
}

// firestorePageSize is how many documents one query call reads.
const firestorePageSize = 500

// The repeats of a commit that Firestore answers with ABORTED.
const (
	firestoreRepeats   = 5
	firestoreFirstWait = 20 * time.Millisecond
)

// The emulator's own convention for a request with full access.
const emulatorAuthorization = "Bearer owner"

// firestoreRole is the role an account needs to read and write documents.
const firestoreRole = "roles/datastore.user"

// Firestore is a Store in a Cloud Firestore database in Native mode, reached
// over its REST API.
//
// A record's version is its document's update time, as Google gave it.
// Firestore keeps the update time of a write that changes nothing, so every
// write also sets the field "write" to a new random value.
type Firestore struct {
	c *fsClient
	// db is projects/<project>/databases/<database>.
	db string
	// coll is the name of the records collection, from collectionName.
	coll     string
	pageSize int
	// newWrite gives the value of the field "write" for one write.
	newWrite func() string
	// wait waits before a repeat of a commit that was ABORTED. d doubles on
	// each repeat.
	wait func(ctx context.Context, d time.Duration) error
	// log receives a line for each commit Firestore answers ABORTED.
	log *slog.Logger
}

var (
	_ Store   = (*Firestore)(nil)
	_ Expirer = (*Firestore)(nil)
)

// newFirestore gives the store over a client, for a project and database.
func newFirestore(c *fsClient, project, database string) *Firestore {
	return &Firestore{
		c:        c,
		db:       "projects/" + project + "/databases/" + database,
		coll:     collectionName(project, database),
		pageSize: firestorePageSize,
		newWrite: randomWrite,
		wait:     jitterWait,
		log:      slog.New(slog.DiscardHandler),
	}
}

// randomWrite gives 16 random hex digits.
func randomWrite() string {
	var b [8]byte
	_, _ = rand.Read(b[:]) // crypto/rand.Read never fails.
	return hex.EncodeToString(b[:])
}

// jitterWait waits for d and up to half as much again, at random, or until
// ctx ends.
func jitterWait(ctx context.Context, d time.Duration) error {
	d += mrand.N(d/2 + 1)
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// emulatorTransport adds the emulator's authorisation to every request.
type emulatorTransport struct{ next http.RoundTripper }

func (e emulatorTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", emulatorAuthorization)
	return e.next.RoundTrip(r)
}

// EmulatorVariable is Google's variable that points Firestore clients at an
// emulator, as host:port. When it is set, PullCue uses no credentials.
const EmulatorVariable = "FIRESTORE_EMULATOR_HOST"

// firestoreBase is the root of Firestore's REST API.
const firestoreBase = "https://firestore.googleapis.com/v1/"

// firestoreScope is the OAuth scope of Firestore's API.
const firestoreScope = "https://www.googleapis.com/auth/datastore"

// credentialsVariable is PullCue's variable that names a Google credentials
// file. It is named here only in messages: the path arrives in Options.
const credentialsVariable = "PULLCUE_FIRESTORE_CREDENTIALS_FILE"

// credentialTypes are the kinds of Google credentials file PullCue accepts:
// a service account key, a user's credentials from gcloud, workload
// identity federation, and service account impersonation.
var credentialTypes = []google.CredentialsType{
	google.ServiceAccount,
	google.AuthorizedUser,
	google.ExternalAccount,
	google.ImpersonatedServiceAccount,
}

// openFirestore opens the Firestore database a firestore:// URL names, and
// checks that it can write and delete a document there.
func openFirestore(ctx context.Context, storeURL string, opts Options) (*Firestore, error) {
	project, database, err := parseFirestoreURL(storeURL)
	if err != nil {
		return nil, err
	}
	c, err := firestoreClient(ctx, opts)
	if err != nil {
		return nil, err
	}
	f := newFirestore(c, project, database)
	f.log = opts.log()
	if err := f.check(ctx); err != nil {
		f.c.http.CloseIdleConnections()
		return nil, err
	}
	return f, nil
}

// firestoreClient gives the client for Firestore's API. With the emulator's
// variable set it uses the emulator and no credentials. Otherwise it uses the
// credentials file Options names, and with none, Google's standard
// discovery: GOOGLE_APPLICATION_CREDENTIALS, then the identity of the
// machine on Google Cloud. The token source refreshes its tokens itself.
func firestoreClient(ctx context.Context, opts Options) (*fsClient, error) {
	if host := os.Getenv(EmulatorVariable); host != "" {
		opts.log().Warn("the Firestore store is using an emulator, with no credentials", "variable", EmulatorVariable, "host", host)
		return &fsClient{
			http: &http.Client{Transport: emulatorTransport{next: http.DefaultTransport}},
			base: "http://" + host + "/v1/",
		}, nil
	}
	// The credentials outlive the startup call, so the token requests must
	// not end with its context. They have a limit of their own instead, since
	// every call to Firestore waits for the one that gets a new token.
	hc := httpclient.New(cmp.Or(opts.TokenTimeout, firestoreCallTimeout))
	ctx = context.WithValue(context.WithoutCancel(ctx), oauth2.HTTPClient, hc)
	var creds *google.Credentials
	if path := opts.GoogleCredentialsFile; path != "" {
		var err error
		creds, err = credentialsFromFile(ctx, path)
		if err != nil {
			return nil, err
		}
	} else {
		var err error
		creds, err = google.FindDefaultCredentials(ctx, firestoreScope)
		if err != nil {
			return nil, fmt.Errorf("finding Google credentials for Firestore: PullCue looked for %s, then GOOGLE_APPLICATION_CREDENTIALS and the well-known file of gcloud, then the identity of the machine on Google Cloud, and found none that works: %w", credentialsVariable, err)
		}
		// The google package takes the file of an OAuth client, and panics when it is
		// asked for a token with it.
		if _, err := google.ConfigFromJSON(creds.JSON); err == nil {
			return nil, errors.New("finding Google credentials for Firestore: PullCue found the file of an OAuth client, which is not a credentials file: check GOOGLE_APPLICATION_CREDENTIALS, and the well-known file of gcloud")
		}
	}
	return &fsClient{
		http: &http.Client{Transport: &oauth2.Transport{Source: creds.TokenSource, Base: hc.Transport}},
		base: firestoreBase,
	}, nil
}

// credentialsFromFile reads a Google credentials file. Its errors name the
// file and show none of its contents.
func credentialsFromFile(ctx context.Context, path string) (*google.Credentials, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading the Google credentials file named by %s: %w", credentialsVariable, err)
	}
	var head struct {
		Type string `json:"type"`
	}
	if !json.Valid(data) || json.Unmarshal(data, &head) != nil {
		return nil, fmt.Errorf("the Google credentials file %s, named by %s, is not JSON", path, credentialsVariable)
	}
	t := google.CredentialsType(head.Type)
	if !slices.Contains(credentialTypes, t) {
		return nil, fmt.Errorf("the Google credentials file %s, named by %s, is not of a type PullCue accepts: %v", path, credentialsVariable, credentialTypes)
	}
	creds, err := google.CredentialsFromJSONWithType(ctx, data, t, firestoreScope)
	if err != nil {
		return nil, fmt.Errorf("the Google credentials file %s, named by %s, cannot be used: %w", path, credentialsVariable, err)
	}
	return creds, nil
}

// checkDocument is the document the startup check writes and deletes. It is
// in its own collection, so it is never a record.
const checkDocument = "checks/startup"

// check writes one document and deletes it, so that a wrong project, a
// missing database, a database in Datastore mode or a missing role is
// reported when PullCue starts.
func (f *Firestore) check(ctx context.Context) error {
	name := f.db + "/documents/" + checkDocument
	doc := &fsDocument{Name: name, Fields: map[string]fsValue{
		"time": fsTimestamp(time.Now().UTC().Format(time.RFC3339Nano)),
	}}
	for _, w := range []fsWrite{{Update: doc}, {Delete: name}} {
		var resp fsCommitResponse
		err := f.c.do(ctx, http.MethodPost, f.db+"/documents:commit", fsCommitRequest{Writes: []fsWrite{w}}, &resp)
		if err != nil {
			return f.wrap(fmt.Sprintf("checking access to the Firestore database %s", f.db), err)
		}
	}
	return nil
}

// wrap names the operation that failed. Google answers PERMISSION_DENIED
// both for an account without the role and for a project that does not
// exist, so that error names both causes.
func (f *Firestore) wrap(op string, err error) error {
	if firestoreKind(err) == fsPermissionDenied {
		return fmt.Errorf("%s: %w (check that the project ID in the store URL is right, and that the account has the role %s on that project)", op, err, firestoreRole)
	}
	return fmt.Errorf("%s: %w", op, err)
}

// docName is the full name of a key's document.
func (f *Firestore) docName(key string) string {
	return f.coll + "/" + escapeKey(key)
}

// Get implements Store. It reads the document with batchGet, which takes
// the document's name in the request body. A GET of the document's path
// would need the ID escaped again for the URL, and the emulator and the
// real service decode such a path differently.
func (f *Firestore) Get(ctx context.Context, key string) (Record, error) {
	if err := checkKey(key); err != nil {
		return Record{}, err
	}
	name := f.docName(key)
	var res []fsBatchGetResult
	err := f.c.do(ctx, http.MethodPost, f.db+"/documents:batchGet", fsBatchGetRequest{Documents: []string{name}}, &res)
	if err != nil {
		return Record{}, f.wrap(fmt.Sprintf("reading %q", key), err)
	}
	for _, e := range res {
		switch {
		case e.Found != nil && e.Found.Name == name:
			return decodeDocument(f.coll, *e.Found)
		case e.Missing == name:
			return Record{}, ErrNotFound
		}
	}
	return Record{}, fmt.Errorf("reading %q: Firestore answered with neither the document nor its absence", key)
}

// Put implements Store.
func (f *Firestore) Put(ctx context.Context, r Record) (Version, error) {
	if err := checkKey(r.Key); err != nil {
		return "", err
	}
	w := fsWrite{}
	if r.Version != "" {
		w.CurrentDocument = &fsPrecondition{UpdateTime: string(r.Version)}
	}
	doc := encodeDocument(f.docName(r.Key), r, f.newWrite())
	w.Update = &doc
	if r.Version != "" {
		// A versioned Put is not repeated: its caller reads the record
		// again on ErrConflict, which is right for ABORTED too.
		v, err := f.commitOnce(ctx, w)
		switch firestoreKind(err) {
		case fsAborted:
			f.log.Debug("Firestore answered ABORTED to a write with a version; it counts as a conflict", "store_key", r.Key)
			return "", ErrConflict
		case fsFailedPrecondition, fsNotFound:
			return "", ErrConflict
		}
		if err != nil {
			return "", f.wrap(fmt.Sprintf("writing %q", r.Key), err)
		}
		return v, nil
	}
	v, err := f.commit(ctx, w)
	if err != nil {
		return "", f.wrap(fmt.Sprintf("writing %q", r.Key), err)
	}
	return v, nil
}

// Create implements Store.
func (f *Firestore) Create(ctx context.Context, r Record) (Version, error) {
	if err := checkKey(r.Key); err != nil {
		return "", err
	}
	no := false
	doc := encodeDocument(f.docName(r.Key), r, f.newWrite())
	v, err := f.commit(ctx, fsWrite{Update: &doc, CurrentDocument: &fsPrecondition{Exists: &no}})
	if firestoreKind(err) == fsAlreadyExists {
		return "", ErrExists
	}
	if err != nil {
		return "", f.wrap(fmt.Sprintf("creating %q", r.Key), err)
	}
	return v, nil
}

// Delete implements Store.
func (f *Firestore) Delete(ctx context.Context, key string) error {
	if err := checkKey(key); err != nil {
		return err
	}
	if _, err := f.commit(ctx, fsWrite{Delete: f.docName(key)}); err != nil {
		return f.wrap(fmt.Sprintf("deleting %q", key), err)
	}
	return nil
}

// commit sends a commit of one write, and sends it again, up to
// firestoreRepeats times, while Firestore answers ABORTED. ABORTED means
// that several writers reached the document at once and this write was not
// made. It returns the write's update time, which is empty for a delete.
func (f *Firestore) commit(ctx context.Context, w fsWrite) (Version, error) {
	d := firestoreFirstWait
	for i := 0; ; i++ {
		v, err := f.commitOnce(ctx, w)
		if firestoreKind(err) != fsAborted || i == firestoreRepeats {
			return v, err
		}
		f.log.Debug("Firestore answered ABORTED to a write; repeating it", "store_key", w.key(), "repeat", i+1)
		if err := f.wait(ctx, d); err != nil {
			return "", err
		}
		d *= 2
	}
}

// commitOnce sends a commit of one write.
func (f *Firestore) commitOnce(ctx context.Context, w fsWrite) (Version, error) {
	var resp fsCommitResponse
	if err := f.c.do(ctx, http.MethodPost, f.db+"/documents:commit", fsCommitRequest{Writes: []fsWrite{w}}, &resp); err != nil {
		return "", err
	}
	if len(resp.WriteResults) != 1 {
		return "", fmt.Errorf("Firestore answered a commit of one write with %d results", len(resp.WriteResults))
	}
	if w.Update != nil && resp.WriteResults[0].UpdateTime == "" {
		return "", errors.New("Firestore answered a commit with no update time")
	}
	return Version(resp.WriteResults[0].UpdateTime), nil
}

// List implements Store. It reads the documents whose IDs are in the
// prefix's range, a page at a time, and sorts them by key, since escaping
// changes the order.
func (f *Firestore) List(ctx context.Context, prefix string) ([]Record, error) {
	start, end := idRange(prefix)
	filters := []fsFilter{{FieldFilter: &fsFieldFilter{
		Field: fsFieldRef{FieldPath: "__name__"}, Op: "LESS_THAN", Value: fsReference(f.coll + "/" + end),
	}}}
	if start != "" {
		filters = append(filters, fsFilter{FieldFilter: &fsFieldFilter{
			Field: fsFieldRef{FieldPath: "__name__"}, Op: "GREATER_THAN_OR_EQUAL", Value: fsReference(f.coll + "/" + start),
		}})
	}
	q := fsQuery{
		From:    []fsCollection{{CollectionID: firestoreCollection}},
		Where:   &fsFilter{CompositeFilter: &fsCompositeFilter{Op: "AND", Filters: filters}},
		OrderBy: []fsOrder{{Field: fsFieldRef{FieldPath: "__name__"}}},
		Limit:   f.pageSize,
	}
	var out []Record
	for {
		docs, err := f.query(ctx, q)
		if err != nil {
			return nil, f.wrap(fmt.Sprintf("listing %q", prefix), err)
		}
		for _, doc := range docs {
			r, err := decodeDocument(f.coll, doc)
			if err != nil {
				return nil, err
			}
			out = append(out, r)
		}
		if len(docs) < f.pageSize {
			break
		}
		q.StartAt = &fsCursor{Values: []fsValue{fsReference(docs[len(docs)-1].Name)}}
	}
	slices.SortFunc(out, func(a, b Record) int { return strings.Compare(a.Key, b.Key) })
	return out, nil
}

// Expired implements Expirer, with one query on the expiry. Firestore
// orders such a query by the expiry first, so each page starts after the
// last document's expiry and name. The keys are in key order.
func (f *Firestore) Expired(ctx context.Context, before time.Time) ([]string, error) {
	q := fsQuery{
		Select: &fsProjection{Fields: []fsFieldRef{{FieldPath: fieldExpires}}},
		From:   []fsCollection{{CollectionID: firestoreCollection}},
		Where: &fsFilter{FieldFilter: &fsFieldFilter{
			Field: fsFieldRef{FieldPath: fieldExpires}, Op: "LESS_THAN",
			Value: fsTimestamp(before.UTC().Format(time.RFC3339Nano)),
		}},
		OrderBy: []fsOrder{{Field: fsFieldRef{FieldPath: fieldExpires}}, {Field: fsFieldRef{FieldPath: "__name__"}}},
		Limit:   f.pageSize,
	}
	var keys []string
	for {
		docs, err := f.query(ctx, q)
		if err != nil {
			return nil, f.wrap("finding expired records", err)
		}
		for _, doc := range docs {
			id, ok := strings.CutPrefix(doc.Name, f.coll+"/")
			if !ok {
				return nil, fmt.Errorf("the stored document %q is damaged: it is not in the collection %s", doc.Name, f.coll)
			}
			key, err := unescapeID(id)
			if err != nil {
				return nil, fmt.Errorf("the stored document %q is damaged: %w", doc.Name, err)
			}
			keys = append(keys, key)
		}
		if len(docs) < f.pageSize {
			break
		}
		last := docs[len(docs)-1]
		exp, ok := last.Fields[fieldExpires]
		if !ok || exp.TimestampValue == nil {
			return nil, fmt.Errorf("the stored document %q is damaged: its expiry is not a timestamp", last.Name)
		}
		q.StartAt = &fsCursor{Values: []fsValue{fsTimestamp(*exp.TimestampValue), fsReference(last.Name)}}
	}
	slices.Sort(keys)
	return keys, nil
}

// query runs one query and gives the documents of its answer, skipping the
// elements that hold none.
func (f *Firestore) query(ctx context.Context, q fsQuery) ([]fsDocument, error) {
	var res []fsQueryResult
	if err := f.c.do(ctx, http.MethodPost, f.db+"/documents:runQuery", fsQueryRequest{StructuredQuery: q}, &res); err != nil {
		return nil, err
	}
	var docs []fsDocument
	for _, e := range res {
		if e.Document != nil {
			docs = append(docs, *e.Document)
		}
	}
	return docs, nil
}

// Close implements Store. It closes the idle connections.
func (f *Firestore) Close() error {
	f.c.http.CloseIdleConnections()
	return nil
}
