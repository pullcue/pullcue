// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// keyShapes holds a key of every kind in the records table of
// implementation.md, and some made up to reach every escaping case.
var keyShapes = []string{
	"links/123",
	"links_by_chat/T1/U%40x/42",
	"link_states/abc-DEF_123",
	"people/12840566",
	"people_repos/12840566/1499947447",
	"repo_people/1499947447/12840566",
	"rules/7",
	"rule_counter",
	"uninstalled/193863221",
	"prs/193863221/1499947447/12",
	"heads/193863221/1499947447/0123456789abcdef0123456789abcdef01234567/12",
	"merges/193863221/1499947447/fedcba9876543210fedcba9876543210fedcba98",
	"posts/193863221/1499947447/12/C0CT7EGUSCV",
	"sent/193863221/1499947447/12/dm/approved/2",
	"sent/193863221/1499947447/12/ch/C0CT7EGUSCV/closed/1797567355",
	"catchup",
	"retries/8a1f6c3e-9d2b-11ef-8c4f-0242ac120002",
	"late/12840566",
	"people_check",
	"a b+c~d\x00\xff%",
	"Ünïcödé/κλειδί",
}

func TestEscapeKey(t *testing.T) {
	if got, want := escapeKey("links_by_chat/T1/U%40x/42"), "links_by_chat%2FT1%2FU%2540x%2F42"; got != want {
		t.Errorf("escapeKey gave %q, want %q", got, want)
	}
	for _, key := range keyShapes {
		id := escapeKey(key)
		for i := 0; i < len(id); i++ {
			if c := id[i]; !idSafe(c) && c != '%' {
				t.Errorf("escapeKey(%q) = %q holds the byte %q", key, id, c)
			}
		}
		back, err := unescapeID(id)
		if err != nil || back != key {
			t.Errorf("unescapeID(escapeKey(%q)) = %q, %v", key, back, err)
		}
	}
}

func TestUnescapeIDRefuses(t *testing.T) {
	for _, id := range []string{"a/b", "%2", "%2f", "%G0", "a%", "a~"} {
		if k, err := unescapeID(id); err == nil {
			t.Errorf("unescapeID(%q) = %q, want an error", id, k)
		}
	}
}

// randomKey gives a short random byte string, mostly from a small alphabet
// so that prefixes are common.
func randomKey(r *rand.Rand) string {
	const alphabet = "ab/%-._~Z0"
	b := make([]byte, r.IntN(8))
	for i := range b {
		if r.IntN(5) == 0 {
			b[i] = byte(r.IntN(256))
		} else {
			b[i] = alphabet[r.IntN(len(alphabet))]
		}
	}
	return string(b)
}

func TestEscapeKeyProperties(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	for range 20000 {
		key, prefix := randomKey(r), randomKey(r)
		id := escapeKey(key)
		if back, err := unescapeID(id); err != nil || back != key {
			t.Fatalf("unescapeID(escapeKey(%q)) = %q, %v", key, back, err)
		}
		if strings.HasPrefix(key, prefix) != strings.HasPrefix(id, escapeKey(prefix)) {
			t.Fatalf("key %q, prefix %q: HasPrefix %v, but on IDs %q and %q it is %v",
				key, prefix, strings.HasPrefix(key, prefix), id, escapeKey(prefix), !strings.HasPrefix(key, prefix))
		}
		start, end := idRange(prefix)
		if in := start <= id && id < end; in != strings.HasPrefix(key, prefix) {
			t.Fatalf("key %q, prefix %q: in [%q, %q) is %v", key, prefix, start, end, in)
		}
	}
}

func TestIDRange(t *testing.T) {
	keys := []string{"a", "a/1", "a/1/x", "a/10", "a/10/x", "a/100", "a/2", "a-b", "a.b", "b/1", ""}
	for _, prefix := range []string{"", "a/", "a/1", "a/10", "a/1/", "b", "c"} {
		start, end := idRange(prefix)
		for _, key := range keys {
			id := escapeKey(key)
			if in := start <= id && id < end; in != strings.HasPrefix(key, prefix) {
				t.Errorf("prefix %q, key %q: in range %v, want %v", prefix, key, in, !in)
			}
		}
	}
}

func TestCheckKey(t *testing.T) {
	for _, key := range keyShapes {
		if err := checkKey(key); err != nil {
			t.Errorf("checkKey(%q): %v", key, err)
		}
	}
	for _, key := range []string{"..x", "_x_", "__", "___", "a/__x__", strings.Repeat("a", firestoreMaxID)} {
		if err := checkKey(key); err != nil {
			t.Errorf("checkKey(%q): %v", key, err)
		}
	}
	for _, key := range []string{"", ".", "..", "__x__", "____", strings.Repeat("a", firestoreMaxID+1), strings.Repeat("/", firestoreMaxID/3+1)} {
		if err := checkKey(key); err == nil {
			t.Errorf("checkKey(%.50q) accepted it", key)
		}
	}
}

func TestParseFirestoreURL(t *testing.T) {
	for _, c := range []struct{ url, project, database string }{
		{"firestore://my-project", "my-project", "(default)"},
		{"firestore://my-project/pullcue", "my-project", "pullcue"},
		{"firestore://example.com:my-project/(default)", "example.com:my-project", "(default)"},
	} {
		p, d, err := parseFirestoreURL(c.url)
		if err != nil || p != c.project || d != c.database {
			t.Errorf("parseFirestoreURL(%q) = %q, %q, %v; want %q, %q", c.url, p, d, err, c.project, c.database)
		}
	}
	for _, url := range []string{
		"firestore://", "firestore:///db", "firestore://p/", "firestore://p/db/x",
		"firestore://p/db/", "firestore://p?x=1", "firestore://p q", "firestore:p", "file:x",
	} {
		if p, d, err := parseFirestoreURL(url); err == nil {
			t.Errorf("parseFirestoreURL(%q) = %q, %q, want an error", url, p, d)
		} else if strings.HasPrefix(url, schemeFirestore) && !strings.Contains(err.Error(), "firestore://<project>/<database>") {
			t.Errorf("parseFirestoreURL(%q): %v, want the two forms shown", url, err)
		}
	}
}

const testCollection = "projects/testdata/databases/(default)/documents/records"

func TestDocumentRoundTrip(t *testing.T) {
	exp := time.Date(2027, 1, 1, 0, 0, 0, 123456789, time.FixedZone("x", 3600))
	for _, r := range []Record{
		{Key: "prs/1/2/3", Value: json.RawMessage(`{"a":1}`)},
		{Key: "links_by_chat/T1/U%40x/42", Value: json.RawMessage(`"abc"`), Expires: exp},
	} {
		doc := encodeDocument(testCollection+"/"+escapeKey(r.Key), r, "0123456789abcdef")
		if got := *doc.Fields[fieldWrite].StringValue; got != "0123456789abcdef" {
			t.Errorf("write field %q", got)
		}
		// Firestore adds the update time.
		doc.UpdateTime = "2026-12-18T04:18:03.360080Z"
		got, err := decodeDocument(testCollection, doc)
		if err != nil {
			t.Fatal(err)
		}
		if got.Key != r.Key || string(got.Value) != string(r.Value) || got.Version != Version(doc.UpdateTime) ||
			!got.Expires.Equal(normalExpiry(r.Expires)) {
			t.Errorf("round trip of %+v gave %+v", r, got)
		}
	}
}

func TestDecodeDocumentDamaged(t *testing.T) {
	s := "x"
	ts := "2027-01-01T00:00:00Z"
	for name, doc := range map[string]fsDocument{
		"other collection": {Name: "projects/testdata/databases/(default)/documents/checks/a", Fields: map[string]fsValue{fieldValue: {StringValue: &s}}, UpdateTime: ts},
		"subcollection":    {Name: testCollection + "/a/sub/b", Fields: map[string]fsValue{fieldValue: {StringValue: &s}}, UpdateTime: ts},
		"empty name":       {Fields: map[string]fsValue{fieldValue: {StringValue: &s}}, UpdateTime: ts},
		"not escaped":      {Name: testCollection + "/a~b", Fields: map[string]fsValue{fieldValue: {StringValue: &s}}, UpdateTime: ts},
		"no value":         {Name: testCollection + "/a", Fields: map[string]fsValue{fieldWrite: {StringValue: &s}}, UpdateTime: ts},
		"value not string": {Name: testCollection + "/a", Fields: map[string]fsValue{fieldValue: {TimestampValue: &ts}}, UpdateTime: ts},
		"no update time":   {Name: testCollection + "/a", Fields: map[string]fsValue{fieldValue: {StringValue: &s}}},
		"bad expiry":       {Name: testCollection + "/a", Fields: map[string]fsValue{fieldValue: {StringValue: &s}, fieldExpires: {StringValue: &s}}, UpdateTime: ts},
	} {
		if r, err := decodeDocument(testCollection, doc); err == nil || !strings.Contains(err.Error(), "damaged") {
			t.Errorf("%s: decodeDocument gave %+v, %v; want damaged", name, r, err)
		}
	}
}

// readTestdata reads a response body saved from the emulator.
func readTestdata(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "firestore", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestDecodeSavedBodies(t *testing.T) {
	var doc fsDocument
	if err := json.Unmarshal(readTestdata(t, "get_document.json"), &doc); err != nil {
		t.Fatal(err)
	}
	r, err := decodeDocument(testCollection, doc)
	if err != nil {
		t.Fatal(err)
	}
	wantExp := time.Date(2027, 1, 1, 0, 0, 0, 123456000, time.UTC)
	if r.Key != "pulls/o/r/1" || string(r.Value) != `{"a":1}` || r.Version != "2026-12-18T04:18:03.360080Z" || !r.Expires.Equal(wantExp) {
		t.Errorf("get_document.json gave %+v", r)
	}

	var res []fsQueryResult
	if err := json.Unmarshal(readTestdata(t, "query_two.json"), &res); err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, e := range res {
		if e.Document == nil {
			continue
		}
		r, err := decodeDocument(testCollection, *e.Document)
		if err != nil {
			t.Fatal(err)
		}
		keys = append(keys, r.Key+"="+string(r.Value))
	}
	if got := strings.Join(keys, " "); got != `pulls/o/r/1={"a":1} pulls/o/r/2="abc"` {
		t.Errorf("query_two.json gave %s", got)
	}

	res = nil
	if err := json.Unmarshal(readTestdata(t, "query_empty.json"), &res); err != nil {
		t.Fatal(err)
	}
	if len(res) != 1 || res[0].Document != nil || !res[0].Done {
		t.Errorf("query_empty.json gave %+v, want one element with no document", res)
	}

	var commit fsCommitResponse
	if err := json.Unmarshal(readTestdata(t, "commit.json"), &commit); err != nil {
		t.Fatal(err)
	}
	if len(commit.WriteResults) != 1 || commit.WriteResults[0].UpdateTime != "2026-12-18T04:18:03.360080Z" {
		t.Errorf("commit.json gave %+v", commit)
	}
	commit = fsCommitResponse{}
	if err := json.Unmarshal(readTestdata(t, "commit_delete.json"), &commit); err != nil {
		t.Fatal(err)
	}
	if len(commit.WriteResults) != 1 || commit.WriteResults[0].UpdateTime != "" {
		t.Errorf("commit_delete.json gave %+v", commit)
	}
}

// cannedServer answers every request with the status and body given, and
// records the last request.
type cannedServer struct {
	status int
	body   []byte
	last   *http.Request
	in     []byte
}

func (c *cannedServer) start(t *testing.T) *fsClient {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.last = r
		c.in, _ = io.ReadAll(r.Body)
		w.WriteHeader(c.status)
		_, _ = w.Write(c.body)
	}))
	t.Cleanup(srv.Close)
	return &fsClient{http: srv.Client(), base: srv.URL + "/v1/"}
}

func TestClientErrors(t *testing.T) {
	for _, c := range []struct {
		file     string
		http     int
		kind     string
		inText   string
		wantStat string
	}{
		{"get_not_found.json", 404, fsNotFound, "NOT_FOUND", "NOT_FOUND"},
		{"commit_already_exists.json", 409, fsAlreadyExists, "entity already exists", "ALREADY_EXISTS"},
		{"commit_failed_precondition.json", 400, fsFailedPrecondition, "does not match", "FAILED_PRECONDITION"},
		{"commit_aborted.json", 409, fsAborted, "Transaction lock timeout", "ABORTED"},
		{"commit_too_large.json", 400, "", "longer than", "INVALID_ARGUMENT"},
		{"commit_datastore_mode.json", 400, "", "Firestore Mode", "INVALID_ARGUMENT"},
	} {
		srv := &cannedServer{status: c.http, body: readTestdata(t, c.file)}
		cl := srv.start(t)
		err := cl.do(context.Background(), http.MethodPost, "projects/p/databases/(default)/documents:commit", fsCommitRequest{}, nil)
		var fe *firestoreError
		if !errors.As(err, &fe) {
			t.Fatalf("%s: %v is not a firestoreError", c.file, err)
		}
		if fe.HTTPStatus != c.http || fe.Status != c.wantStat || fe.kind() != c.kind || firestoreKind(err) != c.kind {
			t.Errorf("%s: %+v, kind %q; want %d %s kind %q", c.file, fe, fe.kind(), c.http, c.wantStat, c.kind)
		}
		if !strings.Contains(err.Error(), c.inText) || !strings.Contains(err.Error(), "POST") {
			t.Errorf("%s: %q", c.file, err)
		}
		if got := srv.last.Header.Get("Content-Type"); got != "application/json" {
			t.Errorf("%s: Content-Type %q", c.file, got)
		}
	}

	// An error in an array, as Google sends for a query.
	srv := &cannedServer{status: 403, body: []byte(`[{"error":{"code":403,"message":"Missing or insufficient permissions.","status":"PERMISSION_DENIED"}}]`)}
	err := srv.start(t).do(context.Background(), http.MethodPost, "x:runQuery", fsQueryRequest{}, nil)
	if firestoreKind(err) != fsPermissionDenied {
		t.Errorf("array error: %v", err)
	}
}

func TestClientNotJSON(t *testing.T) {
	srv := &cannedServer{status: 500, body: []byte("<html>" + strings.Repeat("x", 1000) + "</html>")}
	cl := srv.start(t)
	err := cl.do(context.Background(), http.MethodGet, "a/b", nil, nil)
	var fe *firestoreError
	if !errors.As(err, &fe) || fe.HTTPStatus != 500 || fe.Status != "" || fe.kind() != "" {
		t.Fatalf("got %v", err)
	}
	if len(err.Error()) > 400 {
		t.Errorf("the error is %d bytes long", len(err.Error()))
	}
	if srv.last.Header.Get("Content-Type") != "" {
		t.Error("a GET with no body sent a Content-Type")
	}

	// A 200 whose body is not the JSON expected.
	srv = &cannedServer{status: 200, body: []byte("Ok")}
	var doc fsDocument
	if err := srv.start(t).do(context.Background(), http.MethodGet, "a/b", nil, &doc); err == nil {
		t.Error("a 200 that is not JSON was accepted")
	}
}

func TestClientContext(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) })
	cl := &fsClient{http: srv.Client(), base: srv.URL + "/v1/"}
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(20 * time.Millisecond); cancel() }()
	err := cl.do(ctx, http.MethodGet, "a/b", nil, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, want context.Canceled", err)
	}
}

func TestClientErrorHasNoHeaders(t *testing.T) {
	const secret = "ya29.secret-token-value"
	srv := &cannedServer{status: 403, body: []byte(`{"error":{"code":403,"message":"denied","status":"PERMISSION_DENIED"}}`)}
	cl := srv.start(t)
	cl.http.Transport = headerAdder{next: cl.http.Transport, value: "Bearer " + secret}
	err := cl.do(context.Background(), http.MethodPost, "a:commit", fsCommitRequest{Writes: []fsWrite{{Delete: "x"}}}, nil)
	if err == nil || strings.Contains(err.Error(), secret) {
		t.Fatalf("got %v", err)
	}
	if srv.last.Header.Get("Authorization") != "Bearer "+secret {
		t.Fatal("the header was not sent, so the test proves nothing")
	}
	// A transport failure names neither.
	cl = &fsClient{http: &http.Client{Transport: headerAdder{next: http.DefaultTransport, value: "Bearer " + secret}}, base: "http://127.0.0.1:1/v1/"}
	if err := cl.do(context.Background(), http.MethodGet, "a", nil, nil); err == nil || strings.Contains(err.Error(), secret) {
		t.Fatalf("got %v", err)
	}
}

// headerAdder adds an Authorization header, as an OAuth transport does.
type headerAdder struct {
	next  http.RoundTripper
	value string
}

func (h headerAdder) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", h.value)
	return h.next.RoundTrip(r)
}

func TestCollectionName(t *testing.T) {
	if got := collectionName("testdata", "(default)"); got != testCollection {
		t.Errorf("collectionName gave %q", got)
	}
}

// TestRequestJSON checks that the request types encode as the bodies the
// emulator accepted.
func TestRequestJSON(t *testing.T) {
	no := false
	commit := fsCommitRequest{Writes: []fsWrite{{
		Update:          &fsDocument{Name: testCollection + "/a", Fields: map[string]fsValue{fieldValue: fsString("1")}},
		CurrentDocument: &fsPrecondition{Exists: &no},
	}, {Delete: testCollection + "/b"}}}
	want := `{"writes":[{"update":{"name":"` + testCollection + `/a","fields":{"value":{"stringValue":"1"}}},"currentDocument":{"exists":false}},{"delete":"` + testCollection + `/b"}]}`
	if b, _ := json.Marshal(commit); string(b) != want {
		t.Errorf("commit:\n got %s\nwant %s", b, want)
	}

	q := fsQueryRequest{StructuredQuery: fsQuery{
		From:    []fsCollection{{CollectionID: firestoreCollection}},
		Where:   &fsFilter{FieldFilter: &fsFieldFilter{Field: fsFieldRef{FieldPath: fieldExpires}, Op: "LESS_THAN", Value: fsTimestamp("2026-12-18T00:00:00Z")}},
		OrderBy: []fsOrder{{Field: fsFieldRef{FieldPath: fieldExpires}}, {Field: fsFieldRef{FieldPath: "__name__"}}},
		StartAt: &fsCursor{Values: []fsValue{fsTimestamp("2026-01-01T00:00:00Z"), fsReference(testCollection + "/x0")}},
		Limit:   2,
	}}
	want = `{"structuredQuery":{"from":[{"collectionId":"records"}],"where":{"fieldFilter":{"field":{"fieldPath":"expires"},"op":"LESS_THAN","value":{"timestampValue":"2026-12-18T00:00:00Z"}}},"orderBy":[{"field":{"fieldPath":"expires"}},{"field":{"fieldPath":"__name__"}}],"startAt":{"values":[{"timestampValue":"2026-01-01T00:00:00Z"},{"referenceValue":"` + testCollection + `/x0"}],"before":false},"limit":2}}`
	if b, _ := json.Marshal(q); string(b) != want {
		t.Errorf("query:\n got %s\nwant %s", b, want)
	}
}
