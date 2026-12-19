// Package linking links a GitHub account to a chat user, and removes links.
package linking

import (
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// signerLabel separates the signer's key from any other key that might one
// day be derived from the same secret.
const signerLabel = "pullcue linking signer v1"

// Kind says what a signed value is for. A value signed as one kind is refused
// as any other, so a state cannot be posted as a confirmation.
type Kind string

// The kinds of signed value.
const (
	// KindState is the state carried through GitHub's authorisation page.
	KindState Kind = "state"
	// KindConfirm is the value the confirmation page's form posts.
	KindConfirm Kind = "confirm"
)

// The errors Verify returns. Test for them with errors.Is.
var (
	// ErrInvalid means the token is malformed, its signature is wrong, or
	// it is of another kind.
	ErrInvalid = errors.New("the signed value is not valid")
	// ErrExpired means the token was valid but its time has passed.
	ErrExpired = errors.New("the signed value has expired")
)

// Signer signs values with an expiry and verifies them. Its key is derived
// from the GitHub App's client secret, so a new secret ends every link in
// progress.
type Signer struct {
	key []byte
}

// NewSigner returns a signer whose key is derived from secret. An empty secret
// is refused, since anyone could sign with it.
func NewSigner(secret string) (*Signer, error) {
	if secret == "" {
		return nil, errors.New("the signer needs a secret")
	}
	key, err := hkdf.Key(sha256.New, []byte(secret), nil, signerLabel, sha256.Size)
	if err != nil {
		return nil, err
	}
	return &Signer{key: key}, nil
}

// payload is what a token carries.
type payload struct {
	Kind    Kind            `json:"kind"`
	Expires int64           `json:"exp"`
	Value   json.RawMessage `json:"value"`
}

var b64 = base64.RawURLEncoding

// Sign returns a token that carries value, of the given kind, until expires.
// The expiry is kept to the second. The token is the encoded payload and the
// encoded signature, joined by a dot, and is safe in a URL.
func (s *Signer) Sign(kind Kind, value any, expires time.Time) (string, error) {
	v, err := json.Marshal(value)
	if err != nil {
		return "", fmt.Errorf("encoding the value to sign: %w", err)
	}
	p, err := json.Marshal(payload{Kind: kind, Expires: expires.Unix(), Value: v})
	if err != nil {
		return "", err
	}
	enc := b64.EncodeToString(p)
	return enc + "." + b64.EncodeToString(s.mac(enc)), nil
}

// Verify checks a token's signature, kind and expiry, and decodes its value
// into value. It returns ErrInvalid or ErrExpired. A token is expired from
// its expiry second on.
func (s *Signer) Verify(kind Kind, token string, now time.Time, value any) error {
	enc, sig, ok := strings.Cut(token, ".")
	if !ok {
		return ErrInvalid
	}
	got, err := b64.DecodeString(sig)
	if err != nil || !hmac.Equal(got, s.mac(enc)) {
		return ErrInvalid
	}
	raw, err := b64.DecodeString(enc)
	if err != nil {
		return ErrInvalid
	}
	var p payload
	if err := json.Unmarshal(raw, &p); err != nil || p.Kind != kind {
		return ErrInvalid
	}
	if now.Unix() >= p.Expires {
		return ErrExpired
	}
	if err := json.Unmarshal(p.Value, value); err != nil {
		return ErrInvalid
	}
	return nil
}

func (s *Signer) mac(msg string) []byte {
	h := hmac.New(sha256.New, s.key)
	h.Write([]byte(msg))
	return h.Sum(nil)
}
