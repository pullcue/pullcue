package store

import (
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"os"
	"testing"
)

// emulatorHost returns the Firestore emulator's address, or skips the test
// when none is set.
func emulatorHost(t *testing.T) string {
	t.Helper()
	host := os.Getenv("FIRESTORE_EMULATOR_HOST")
	if host == "" {
		t.Skip("FIRESTORE_EMULATOR_HOST is not set")
	}
	return host
}

// TestFirestoreEmulatorAnswers checks that the emulator answers a read of a
// missing document with 404.
func TestFirestoreEmulatorAnswers(t *testing.T) {
	host := emulatorHost(t)
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	url := "http://" + host + "/v1/projects/test-" + hex.EncodeToString(b) +
		"/databases/(default)/documents/records/x"
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer owner")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("status %d, want 404", resp.StatusCode)
	}
}
