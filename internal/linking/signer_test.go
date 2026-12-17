package linking

import (
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"
)

type testValue struct {
	User string `json:"user"`
	ID   string `json:"id"`
}

var (
	now     = time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	expires = now.Add(10 * time.Minute)
)

func newSigner(t *testing.T, secret string) *Signer {
	t.Helper()
	s, err := NewSigner(secret)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func sign(t *testing.T, s *Signer, kind Kind) string {
	t.Helper()
	tok, err := s.Sign(kind, testValue{User: "U1", ID: "abc"}, expires)
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

func TestSignerRoundTrip(t *testing.T) {
	s := newSigner(t, "client-secret")
	for _, kind := range []Kind{KindState, KindConfirm} {
		tok := sign(t, s, kind)
		var got testValue
		if err := s.Verify(kind, tok, now, &got); err != nil {
			t.Fatalf("%s: Verify = %v", kind, err)
		}
		if want := (testValue{User: "U1", ID: "abc"}); got != want {
			t.Errorf("%s: value = %+v, want %+v", kind, got, want)
		}
		// One second before the expiry is still in time.
		if err := s.Verify(kind, tok, expires.Add(-time.Second), &got); err != nil {
			t.Errorf("%s: Verify a second before expiry = %v", kind, err)
		}
	}
}

func TestSignerTokenIsURLSafe(t *testing.T) {
	tok := sign(t, newSigner(t, "client-secret"), KindState)
	if strings.ContainsAny(tok, "+/=&?# ") {
		t.Errorf("token %q needs escaping in a URL", tok)
	}
}

func TestSignerRefuses(t *testing.T) {
	s := newSigner(t, "client-secret")
	tok := sign(t, s, KindState)
	enc, sig, _ := strings.Cut(tok, ".")

	// The payload changed: decode, alter the value, re-encode, keep the
	// signature.
	raw, err := base64.RawURLEncoding.DecodeString(enc)
	if err != nil {
		t.Fatal(err)
	}
	changed := base64.RawURLEncoding.EncodeToString([]byte(strings.Replace(string(raw), `"U1"`, `"U2"`, 1)))
	if changed == enc {
		t.Fatal("the payload did not change")
	}
	// The signature changed: flip one bit.
	sigBytes, err := base64.RawURLEncoding.DecodeString(sig)
	if err != nil {
		t.Fatal(err)
	}
	sigBytes[0] ^= 1
	flipped := base64.RawURLEncoding.EncodeToString(sigBytes)

	tests := []struct {
		name  string
		kind  Kind
		token string
		now   time.Time
		want  error
	}{
		{"changed payload", KindState, changed + "." + sig, now, ErrInvalid},
		{"changed signature", KindState, enc + "." + flipped, now, ErrInvalid},
		{"another secret", KindState, sign(t, newSigner(t, "other-secret"), KindState), now, ErrInvalid},
		{"state as confirmation", KindConfirm, tok, now, ErrInvalid},
		{"confirmation as state", KindState, sign(t, s, KindConfirm), now, ErrInvalid},
		{"expired at its time", KindState, tok, expires, ErrExpired},
		{"expired later", KindState, tok, expires.Add(time.Hour), ErrExpired},
		{"empty", KindState, "", now, ErrInvalid},
		{"no dot", KindState, enc, now, ErrInvalid},
		{"two dots", KindState, tok + ".x", now, ErrInvalid},
		{"no signature", KindState, enc + ".", now, ErrInvalid},
		{"garbage", KindState, "not!base64.at all", now, ErrInvalid},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got testValue
			err := s.Verify(tt.kind, tt.token, tt.now, &got)
			if !errors.Is(err, tt.want) {
				t.Errorf("Verify = %v, want %v", err, tt.want)
			}
			if got != (testValue{}) {
				t.Errorf("a refused token gave the value %+v", got)
			}
		})
	}
}

func TestSignerExpiredSignatureStillChecked(t *testing.T) {
	// A forged token reports invalid, not expired, whatever its time.
	s := newSigner(t, "client-secret")
	forged := sign(t, newSigner(t, "other-secret"), KindState)
	if err := s.Verify(KindState, forged, expires.Add(time.Hour), &testValue{}); !errors.Is(err, ErrInvalid) {
		t.Errorf("Verify = %v, want ErrInvalid", err)
	}
}

func TestNewSignerRefusesEmptySecret(t *testing.T) {
	if _, err := NewSigner(""); err == nil {
		t.Error("NewSigner accepted an empty secret")
	}
}
