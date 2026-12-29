// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package records

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/pullcue/pullcue/internal/store"
)

func TestCheckFormat(t *testing.T) {
	for _, tt := range []struct {
		name, doc string
		// want is what the error says, or empty for none.
		want string
	}{
		{"no record", "", ""},
		{"this format", `{"format":2}`, ""},
		{"a field from a later version", `{"format":2,"other":true}`, ""},
		{"later", `{"format":3}`, "to format 3, and this version can only use format 2. This version will not use it, because it could damage the data. Run a later version"},
		{"later, with its version", `{"format":3,"version":"0.3.0"}`, "Run PullCue 0.3.0 or later with"},
		{"being converted", `{"format":2,"converting_to":3}`, "to format 3,"},
		{"no number", `{}`, "to a format this version does not know."},
		{"not a number", `{"format":"two"}`, "to a format this version does not know."},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := store.NewMemory()
			if tt.doc != "" {
				if _, err := s.Put(context.Background(), store.Record{Key: "format", Value: []byte(tt.doc)}); err != nil {
					t.Fatal(err)
				}
			}
			err := New(s).CheckFormat(context.Background())
			if tt.want == "" {
				if err != nil {
					t.Fatalf("CheckFormat = %v, want nil", err)
				}
				return
			}
			if _, ok := errors.AsType[*NewerError](err); !ok || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("CheckFormat = %v, want a NewerError with %q", err, tt.want)
			}
		})
	}
}

// failingStore fails every Get.
type failingStore struct{ store.Store }

func (failingStore) Get(context.Context, string) (store.Record, error) {
	return store.Record{}, errors.New("no answer")
}

func TestCheckFormatUnread(t *testing.T) {
	err := New(failingStore{}).CheckFormat(context.Background())
	if _, newer := errors.AsType[*NewerError](err); err == nil || newer {
		t.Errorf("CheckFormat = %v, want an error that is not a NewerError", err)
	}
}

func TestOpenFormat(t *testing.T) {
	const doc, pr = `{"format":2}`, "prs/7/100/5"
	for _, tt := range []struct {
		name string
		// format is the record in the store, or empty for none, and other is the key
		// of another.
		format, other string
		// want is the error, if there is one, and newer is whether it is a NewerError.
		want  error
		newer bool
		// after is the format record afterwards.
		after string
	}{
		{"new", "", "", nil, false, doc},
		{"with settings alone", "", "links/42", nil, false, doc},
		{"this format", doc, pr, nil, false, doc},
		{"from an earlier build", "", pr, ErrEarlier, false, ""},
		{"an earlier format", `{"format":1}`, "", ErrEarlier, false, `{"format":1}`},
		{"later", `{"format":3}`, "", nil, true, `{"format":3}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := store.NewMemory()
			for key, value := range map[string]string{"format": tt.format, tt.other: `{}`} {
				if key == "" || value == "" {
					continue
				}
				if _, err := s.Create(testCtx, store.Record{Key: key, Value: []byte(value)}); err != nil {
					t.Fatal(err)
				}
			}
			err := New(s).OpenFormat(testCtx)
			if _, newer := errors.AsType[*NewerError](err); newer != tt.newer || !newer && !errors.Is(err, tt.want) {
				t.Errorf("OpenFormat = %v", err)
			}
			r, err := s.Get(testCtx, "format")
			if tt.after == "" {
				if !errors.Is(err, store.ErrNotFound) {
					t.Errorf("the format record is %s, %v; want none", r.Value, err)
				}
			} else if err != nil || string(r.Value) != tt.after {
				t.Errorf("the format record is %s, %v; want %s", r.Value, err, tt.after)
			}
		})
	}
}

// Another copy can write the record between this one's look and its own write.
func TestOpenFormatAtOnce(t *testing.T) {
	for doc, ok := range map[string]bool{`{"format":2}`: true, `{"format":3}`: false} {
		s := &writesBetween{Memory: store.NewMemory(), write: store.Record{Key: "format", Value: []byte(doc)}}
		if err := New(writtenOnList{s}).OpenFormat(testCtx); (err == nil) != ok {
			t.Errorf("with %s written meanwhile, OpenFormat = %v", doc, err)
		}
	}
}

// writtenOnList writes its store's record at the first List of any keys.
type writtenOnList struct{ *writesBetween }

func (s writtenOnList) List(ctx context.Context, prefix string) ([]store.Record, error) {
	recs, err := s.Memory.List(ctx, prefix)
	if r := s.write; r.Key != "" {
		s.write = store.Record{}
		if _, err := s.Create(ctx, r); err != nil {
			return nil, err
		}
	}
	return recs, err
}
