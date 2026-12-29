// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package setup

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/pullcue/pullcue/internal/config"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/slackapp"
)

func TestGitHubBlock(t *testing.T) {
	app := githubapp.CreatedApp{ID: 42, Slug: "pullcue-acme", ClientID: "Iv1.abc", ClientSecret: "cs",
		WebhookSecret: "ws", PEM: "-----BEGIN RSA PRIVATE KEY-----\nAB\n-----END RSA PRIVATE KEY-----\n"}
	want := "PULLCUE_GITHUB_APP_ID=42\n" +
		"PULLCUE_GITHUB_CLIENT_ID=Iv1.abc\n" +
		"PULLCUE_GITHUB_CLIENT_SECRET=cs\n" +
		"PULLCUE_GITHUB_PRIVATE_KEY=" + base64.StdEncoding.EncodeToString([]byte(app.PEM)) + "\n" +
		"PULLCUE_GITHUB_WEBHOOK_SECRET=ws\n"
	if got := githubBlock(app); got != want {
		t.Errorf("block =\n%s\nwant\n%s", got, want)
	}
	if got := strings.Join(blockNames(githubBlock(app)), " "); got != strings.Join(githubNames, " ") {
		t.Errorf("names %s, want those of the half, in order", got)
	}
}

func TestSlackBlock(t *testing.T) {
	want := "PULLCUE_SLACK_BOT_TOKEN=xoxb-1\nPULLCUE_SLACK_APP_TOKEN=xapp-2\n"
	if got := slackBlock("xoxb-1", "xapp-2"); got != want {
		t.Errorf("block =\n%s\nwant\n%s", got, want)
	}
	if got := strings.Join(blockNames(slackBlock("a", "b")), " "); got != strings.Join(slackNames, " ") {
		t.Errorf("names %s, want those of the half, in order", got)
	}
}

// blockNames returns the variable names of a block's lines, in order.
func blockNames(block string) []string {
	var names []string
	for line := range strings.Lines(block) {
		name, _, _ := strings.Cut(line, "=")
		names = append(names, name)
	}
	return names
}

// loadBlock writes block as secrets.env in a new directory and loads it.
func loadBlock(t *testing.T, block string) config.Config {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, config.SecretsFile), []byte(block), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, warnings, err := config.Load(dir, nil)
	if err != nil {
		t.Fatalf("the block does not load: %v", err)
	}
	if len(warnings) != 0 {
		t.Errorf("warnings %q", warnings)
	}
	return cfg
}

// The block the page renders loads back to the values GitHub gave,
// private key included.
func TestGitHubBlockRoundTrip(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	// GitHub gives the key as a PKCS#1 PEM.
	keyPEM := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
	app := githubapp.CreatedApp{
		ID: 1234567, Slug: "pullcue-acme", ClientID: "Iv23liAbCdEf0123",
		ClientSecret: "0123456789abcdef0123456789abcdef01234567", WebhookSecret: "fedcba9876543210", PEM: keyPEM,
	}
	block := githubBlock(app)
	if n := strings.Count(block, "\n"); n != 5 {
		t.Errorf("%d lines", n)
	}

	cfg := loadBlock(t, block)
	gh := cfg.GitHub
	if gh.AppID != app.ID || gh.ClientID != app.ClientID ||
		gh.ClientSecret.Reveal() != app.ClientSecret || gh.WebhookSecret.Reveal() != app.WebhookSecret {
		t.Error("a value did not survive the round trip")
	}
	if !gh.PrivateKey.IsSet() || !gh.PrivateKey.Reveal().Equal(key) {
		t.Error("the private key did not survive the round trip")
	}
	if len(cfg.Invalid) != 0 {
		t.Errorf("invalid %v", cfg.Invalid)
	}
	for _, name := range githubNames {
		if slices.Contains(cfg.MissingCredentials(), name) {
			t.Errorf("%s is missing after loading the block", name)
		}
	}
}

func TestSlackBlockRoundTrip(t *testing.T) {
	bot, app := "xoxb-123-456-abcdef", "xapp-1-A0123-456-abcdef"
	cfg := loadBlock(t, slackBlock(bot, app))
	if cfg.Slack.BotToken.Reveal() != bot || cfg.Slack.AppToken.Reveal() != app {
		t.Error("a token did not survive the round trip")
	}
}

func TestAppAddresses(t *testing.T) {
	spec := githubapp.CurrentSpec()
	a := appAddresses(testBase, spec)
	want := githubapp.Addresses{
		Homepage: "https://pullcue.dev/",
		Webhook:  testBase + "/github/webhook",
		Callback: testBase + "/github/connect",
		Redirect: testBase + "/setup/github/created",
		Setup:    testBase + "/github/installed",
	}
	if a != want {
		t.Errorf("addresses %+v, want %+v", a, want)
	}
	var m struct {
		Name        string `json:"name"`
		RedirectURL string `json:"redirect_url"`
		Description string `json:"description"`
	}
	if err := json.Unmarshal(spec.Manifest(githubapp.AppName("pullcue"), a), &m); err != nil {
		t.Fatal(err)
	}
	if m.Name != "PullCue pullcue" || m.RedirectURL != testBase+CreatedPath {
		t.Errorf("manifest %+v", m)
	}
	// The GitHub App describes itself as the Slack App does.
	if m.Description != slackapp.CurrentSpec().Description {
		t.Errorf("the GitHub App's description %q, the Slack App's %q", m.Description, slackapp.CurrentSpec().Description)
	}
}

// scriptBlock writes a GitHub block as setup.js's generator does: the boxes'
// values without the spaces around them, the key file base64-encoded whole,
// in the order of the block, each line ending with a line feed.
func scriptBlock(appID, clientID, clientSecret string, keyFile []byte, webhookSecret string) string {
	values := []string{strings.TrimSpace(appID), strings.TrimSpace(clientID), strings.TrimSpace(clientSecret),
		base64.StdEncoding.EncodeToString(keyFile), strings.TrimSpace(webhookSecret)}
	var b strings.Builder
	for n, name := range githubNames {
		b.WriteString(name + "=" + values[n] + "\n")
	}
	return b.String()
}

// The block made in the browser, from a key file as GitHub downloads it,
// is the block the server writes, and loads back to the values typed.
func TestScriptBlockLoads(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	keyFile := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	app := githubapp.CreatedApp{ID: 1234567, ClientID: "Iv23liAbCdEf0123",
		ClientSecret: "0123456789abcdef0123456789abcdef01234567", WebhookSecret: "fedcba9876543210", PEM: string(keyFile)}
	block := scriptBlock(" 1234567 ", app.ClientID+" ", " "+app.ClientSecret, keyFile, "\t"+app.WebhookSecret+" ")
	if block != githubBlock(app) {
		t.Errorf("the browser's block =\n%s\nthe server's\n%s", block, githubBlock(app))
	}
	cfg := loadBlock(t, block)
	gh := cfg.GitHub
	if gh.AppID != app.ID || gh.ClientID != app.ClientID ||
		gh.ClientSecret.Reveal() != app.ClientSecret || gh.WebhookSecret.Reveal() != app.WebhookSecret {
		t.Error("a value did not survive the round trip")
	}
	if !gh.PrivateKey.IsSet() || !gh.PrivateKey.Reveal().Equal(key) {
		t.Error("the private key did not survive the round trip")
	}
	if len(cfg.Invalid) != 0 {
		t.Errorf("invalid %v", cfg.Invalid)
	}
	for _, name := range githubNames {
		if slices.Contains(cfg.MissingCredentials(), name) {
			t.Errorf("%s is missing after loading the block", name)
		}
	}
}

// The generator in setup.js names the variables in the order the server
// writes them, and the screen that registers the app by hand has a box for
// each, whose ID is its name.
func TestScriptBlockNames(t *testing.T) {
	js := string(mustRead(pageFS, "pages/setup.js"))
	names := blockNames(githubBlock(githubapp.CreatedApp{}))
	rest := js
	for _, name := range names {
		i := strings.Index(rest, `"`+name+`"`)
		if i < 0 {
			t.Fatalf("setup.js does not name %s after %s, in the order the server writes the block %q", name, strings.TrimSuffix(js, rest)[max(0, len(js)-len(rest)-40):], names)
		}
		rest = rest[i+len(name)+2:]
	}
	if n := strings.Count(js, `"PULLCUE_`); n != len(names) {
		t.Errorf("setup.js names %d variables, want the block's %d", n, len(names))
	}
	page := string(mustRead(pageFS, "pages/github-manual.html"))
	for _, name := range names {
		if !strings.Contains(page, `<input id="`+name+`"`) {
			t.Errorf("github-manual.html has no box for %s", name)
		}
	}
}
