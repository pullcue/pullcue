// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package githubapp

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"
)

var (
	keyOnce sync.Once
	testKey *rsa.PrivateKey
)

// key returns an RSA key generated once for the package's tests.
func key(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	keyOnce.Do(func() {
		k, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			panic(err)
		}
		testKey = k
	})
	return testKey
}

// verifyJWT checks a token's signature with pub and returns its header and
// claims.
func verifyJWT(t *testing.T, token string, pub *rsa.PublicKey) (header map[string]string, claims map[string]any) {
	t.Helper()
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("token has %d parts", len(parts))
	}
	enc := base64.RawURLEncoding
	sig, err := enc.DecodeString(parts[2])
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(pub, crypto.SHA256, sum[:], sig); err != nil {
		t.Fatalf("signature does not verify: %v", err)
	}
	for i, v := range []any{&header, &claims} {
		data, err := enc.DecodeString(parts[i])
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(data, v); err != nil {
			t.Fatal(err)
		}
	}
	return header, claims
}

func TestAppToken(t *testing.T) {
	k := key(t)
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	token, err := appToken(12345, k, now)
	if err != nil {
		t.Fatal(err)
	}
	header, claims := verifyJWT(t, token, &k.PublicKey)
	if header["alg"] != "RS256" || header["typ"] != "JWT" {
		t.Errorf("header = %v", header)
	}
	want := map[string]float64{
		"iat": float64(now.Add(-time.Minute).Unix()),
		"exp": float64(now.Add(9 * time.Minute).Unix()),
		"iss": 12345,
	}
	if len(claims) != len(want) {
		t.Errorf("claims = %v", claims)
	}
	for name, v := range want {
		if claims[name] != v {
			t.Errorf("%s = %v, want %v", name, claims[name], v)
		}
	}

	other, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(token, ".")
	sig, _ := base64.RawURLEncoding.DecodeString(parts[2])
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if rsa.VerifyPKCS1v15(&other.PublicKey, crypto.SHA256, sum[:], sig) == nil {
		t.Error("the token verifies with another key")
	}
}

func TestAppTokenWithoutKey(t *testing.T) {
	if _, err := appToken(1, nil, time.Now()); err == nil {
		t.Error("no error without a key")
	}
}
