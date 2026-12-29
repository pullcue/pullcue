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
	"errors"
	"time"
)

const (
	// jwtBackdate is how far in the past the app token says it was issued,
	// to allow for a clock that runs ahead of GitHub's.
	jwtBackdate = 60 * time.Second
	// jwtLifetime is how long the app token lasts from now. GitHub allows at
	// most 10 minutes.
	jwtLifetime = 9 * time.Minute
)

// appToken returns a JSON Web Token that authenticates as the app: RS256,
// signed with the app's private key, with the app ID as its issuer.
func appToken(appID int64, key *rsa.PrivateKey, now time.Time) (string, error) {
	if key == nil {
		return "", errors.New("the GitHub App's private key is not set")
	}
	header, err := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT"})
	if err != nil {
		return "", err
	}
	claims, err := json.Marshal(struct {
		IssuedAt  int64 `json:"iat"`
		ExpiresAt int64 `json:"exp"`
		Issuer    int64 `json:"iss"`
	}{
		IssuedAt:  now.Add(-jwtBackdate).Unix(),
		ExpiresAt: now.Add(jwtLifetime).Unix(),
		Issuer:    appID,
	})
	if err != nil {
		return "", err
	}
	enc := base64.RawURLEncoding
	signed := enc.EncodeToString(header) + "." + enc.EncodeToString(claims)
	sum := sha256.Sum256([]byte(signed))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		return "", err
	}
	return signed + "." + enc.EncodeToString(sig), nil
}
