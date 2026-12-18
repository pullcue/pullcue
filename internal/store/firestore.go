package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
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
func parseFirestoreURL(url string) (project, database string, err error) {
	rest, ok := strings.CutPrefix(url, schemeFirestore)
	if !ok {
		return "", "", fmt.Errorf("the store URL %q is not a Firestore URL", url)
	}
	bad := func() (string, string, error) {
		return "", "", fmt.Errorf("the store URL %q is not of the form firestore://<project> or firestore://<project>/<database>", url)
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
