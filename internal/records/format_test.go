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
		{"this format", `{"format":1}`, ""},
		{"a field from a later version", `{"format":1,"other":true}`, ""},
		{"later", `{"format":2}`, "to format 2, and this version can only use format 1. This version will not use it, because it could damage the data. Run a later version"},
		{"later, with its version", `{"format":2,"version":"0.3.0"}`, "Run PullCue 0.3.0 or later with"},
		{"being converted", `{"format":1,"converting_to":3}`, "to format 3,"},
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
