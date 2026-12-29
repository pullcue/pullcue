// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package linking

import (
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/signed"
)

// Values linking signed with testClientSecret while the signer was still part
// of this package. They name alice and expire Expiry after start. Do not
// regenerate them: they show that a link begun before an upgrade still works
// after it.
const (
	oldState = "eyJraW5kIjoic3RhdGUiLCJleHAiOjE3OTc1MDIyMDAsInZhbHVlIjp7InVzZXIiOnsidGVuYW50IjoiVDEiLCJpZCI6IlUxIn0sImlkIjoiU1RBVEUxIiwiZXhwIjoxNzk3NTAyMjAwfX0.zLFNyZLz5aLtGka6Kxz2PLHTy8ys6C7_hr-23czU8zI"

	oldConfirm = "eyJraW5kIjoiY29uZmlybSIsImV4cCI6MTc5NzUwMjIwMCwidmFsdWUiOnsidXNlciI6eyJ0ZW5hbnQiOiJUMSIsImlkIjoiVTEifSwiZ2l0aHViX2lkIjoxMDEsImdpdGh1Yl9sb2dpbiI6Im9jdG9jYXQiLCJzdGF0ZV9pZCI6IlNUQVRFMSIsImV4cCI6MTc5NzUwMjIwMH19.-r5cnGZ4mswJzIGsG7PvLRSnpTT0QTz2nfYP9B7DaQc"
)

func TestSignerKeepsOldValues(t *testing.T) {
	s, err := NewSigner(testClientSecret)
	if err != nil {
		t.Fatal(err)
	}
	expires := start.Add(Expiry)

	var st stateValue
	if err := s.Verify(KindState, oldState, start, &st); err != nil {
		t.Errorf("Verify the state = %v", err)
	}
	wantState := stateValue{User: alice, ID: "STATE1", Expires: expires.Unix()}
	if st != wantState {
		t.Errorf("state = %+v, want %+v", st, wantState)
	}

	var c confirmValue
	if err := s.Verify(KindConfirm, oldConfirm, start, &c); err != nil {
		t.Errorf("Verify the confirmation = %v", err)
	}
	wantConfirm := confirmValue{User: alice, GitHub: 101, Login: "octocat", StateID: "STATE1", Expires: expires.Unix()}
	if c != wantConfirm {
		t.Errorf("confirmation = %+v, want %+v", c, wantConfirm)
	}

	// The same values are signed the same way, so a copy that has not been
	// upgraded yet accepts what an upgraded one signs.
	checkSigned(t, s, KindState, wantState, expires, oldState)
	checkSigned(t, s, KindConfirm, wantConfirm, expires, oldConfirm)
}

func checkSigned(t *testing.T, s *signed.Signer, kind signed.Kind, value any, expires time.Time, want string) {
	t.Helper()
	got, err := s.Sign(kind, value, expires)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Errorf("%s: Sign = %q, want %q", kind, got, want)
	}
}
