// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"strings"
)

// ParsePrivateKey reads the GitHub App's private key. It accepts a raw PEM, a
// PEM whose newlines were written as a literal \n, and a base64-encoded PEM,
// each in PKCS#1 or PKCS#8. Its errors never contain any part of the key.
func ParsePrivateKey(s string) (*rsa.PrivateKey, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, errors.New("the private key is empty")
	}
	if !strings.HasPrefix(s, "-----BEGIN") {
		decoded, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(s), ""))
		if err != nil {
			return nil, errors.New("the private key is neither a PEM nor a base64-encoded PEM")
		}
		s = strings.TrimSpace(string(decoded))
		if !strings.HasPrefix(s, "-----BEGIN") {
			return nil, errors.New("the private key's base64 does not decode to a PEM")
		}
	}
	s = strings.ReplaceAll(s, `\n`, "\n")

	block, _ := pem.Decode([]byte(s))
	if block == nil {
		return nil, errors.New("the private key is not a valid PEM")
	}
	switch block.Type {
	case "RSA PRIVATE KEY":
		key, err := x509.ParsePKCS1PrivateKey(block.Bytes)
		if err != nil {
			return nil, errors.New("the private key is not a valid PKCS#1 RSA key")
		}
		return key, nil
	case "PRIVATE KEY":
		parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		if err != nil {
			return nil, errors.New("the private key is not a valid PKCS#8 key")
		}
		key, ok := parsed.(*rsa.PrivateKey)
		if !ok {
			return nil, errors.New("the private key is not an RSA key")
		}
		return key, nil
	default:
		return nil, errors.New("the private key's PEM block is neither RSA PRIVATE KEY nor PRIVATE KEY")
	}
}
