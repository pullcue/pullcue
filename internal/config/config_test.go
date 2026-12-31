// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"log/slog"
	"math/big"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

var (
	testKeyOnce sync.Once
	testKey     *rsa.PrivateKey
)

// rsaKey returns a key generated once for the whole test run.
func rsaKey(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	testKeyOnce.Do(func() {
		k, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			panic(err)
		}
		testKey = k
	})
	return testKey
}

func pkcs1PEM(t *testing.T) string {
	t.Helper()
	der := x509.MarshalPKCS1PrivateKey(rsaKey(t))
	return string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: der}))
}

func pkcs8PEM(t *testing.T) string {
	t.Helper()
	der, err := x509.MarshalPKCS8PrivateKey(rsaKey(t))
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
}

// writeFile writes a file in dir with mode 0600.
func writeFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// fullSecrets is a secrets.env with every credential set. The values are
// made up for the test.
func fullSecrets(t *testing.T) string {
	t.Helper()
	return strings.Join([]string{
		"PULLCUE_GITHUB_CLIENT_SECRET=client-secret-value",
		"PULLCUE_GITHUB_PRIVATE_KEY=" + base64.StdEncoding.EncodeToString([]byte(pkcs1PEM(t))),
		"PULLCUE_GITHUB_WEBHOOK_SECRET=webhook-secret-value",
		"PULLCUE_SLACK_BOT_TOKEN=xoxb-bot-token-value",
		"PULLCUE_SLACK_APP_TOKEN=xapp-app-token-value",
		"",
	}, "\n")
}

const fullSettings = `# settings
PULLCUE_BASE_URL=https://pullcue.example.com/
PULLCUE_GITHUB_OWNER=example
PULLCUE_GITHUB_APP_ID=12345
PULLCUE_GITHUB_CLIENT_ID=Iv1.abc
`

func TestParseEnvFile(t *testing.T) {
	tests := []struct {
		name    string
		in      string
		want    map[string]string
		wantErr string
	}{
		{name: "empty", in: "", want: map[string]string{}},
		{
			name: "comments and blank lines",
			in:   "# a comment\n\n   \n  # indented comment\nA=1\n",
			want: map[string]string{"A": "1"},
		},
		{
			name: "equals inside a value",
			in:   "A=b=c==\n",
			want: map[string]string{"A": "b=c=="},
		},
		{
			name: "value kept as written",
			in:   "A= spaced \"quoted\" $HOME \n",
			want: map[string]string{"A": " spaced \"quoted\" $HOME "},
		},
		{
			name: "empty value",
			in:   "A=\n",
			want: map[string]string{"A": ""},
		},
		{
			name: "windows line endings",
			in:   "A=1\r\nB=2\r\n\r\n# c\r\n",
			want: map[string]string{"A": "1", "B": "2"},
		},
		{
			name: "no newline at the end",
			in:   "A=1",
			want: map[string]string{"A": "1"},
		},
		{
			name: "later line wins",
			in:   "A=1\nA=2\n",
			want: map[string]string{"A": "2"},
		},
		{
			name:    "missing equals",
			in:      "A=1\n\nsupersecretvalue\n",
			wantErr: "settings.env, line 3: expected KEY=value",
		},
		{
			name:    "export is not supported",
			in:      "export A=1\n",
			wantErr: "settings.env, line 1: the variable name is not valid",
		},
		{
			name:    "empty name",
			in:      "=1\n",
			wantErr: "settings.env, line 1: the variable name is not valid",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseEnvFile("settings.env", []byte(tt.in))
			if tt.wantErr != "" {
				if err == nil || err.Error() != tt.wantErr {
					t.Fatalf("error = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestLoadFull(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, SettingsFile, fullSettings)
	writeFile(t, dir, SecretsFile, fullSecrets(t))

	cfg, warnings, err := Load(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(warnings) != 0 {
		t.Errorf("warnings = %q", warnings)
	}
	if len(cfg.Missing()) != 0 {
		t.Errorf("missing = %q", cfg.Missing())
	}
	checks := []struct{ name, got, want string }{
		{"base URL", cfg.BaseURL, "https://pullcue.example.com"},
		{"webhook URL", cfg.WebhookURL(), "https://pullcue.example.com/github/webhook"},
		{"connect URL", cfg.ConnectURL(), "https://pullcue.example.com/github/connect"},
		{"listen address", cfg.ListenAddr, ":8080"},
		{"status page's listen address", cfg.StatusListenAddr, "127.0.0.1:8081"},
		{"store URL", cfg.StoreURL, ""},
		{"owner", cfg.GitHub.Owner, "example"},
		{"client ID", cfg.GitHub.ClientID, "Iv1.abc"},
		{"API URL", cfg.GitHub.APIURL, "https://api.github.com"},
		{"GraphQL URL", cfg.GitHub.GraphQLURL, "https://api.github.com/graphql"},
		{"web URL", cfg.GitHub.WebURL, "https://github.com"},
		{"client secret", cfg.GitHub.ClientSecret.Reveal(), "client-secret-value"},
		{"webhook secret", cfg.GitHub.WebhookSecret.Reveal(), "webhook-secret-value"},
		{"bot token", cfg.Slack.BotToken.Reveal(), "xoxb-bot-token-value"},
		{"app token", cfg.Slack.AppToken.Reveal(), "xapp-app-token-value"},
	}
	for _, c := range checks {
		if c.got != c.want {
			t.Errorf("%s = %q, want %q", c.name, c.got, c.want)
		}
	}
	if cfg.GitHub.AppID != 12345 {
		t.Errorf("app ID = %d", cfg.GitHub.AppID)
	}
	if !cfg.GitHub.PrivateKey.Reveal().Equal(rsaKey(t)) {
		t.Error("private key does not match")
	}
	if cfg.TLS.IsSet() || cfg.SetupToken.IsSet() {
		t.Error("TLS or setup token set unexpectedly")
	}
	wantReactions := Reactions{Approved: []string{"white_check_mark"}, ReReview: []string{"arrows_counterclockwise"}, Merged: []string{"tada"}, Closed: []string{"x"}}
	if !reflect.DeepEqual(cfg.Reactions, wantReactions) {
		t.Errorf("reactions = %+v", cfg.Reactions)
	}
}

func TestPrecedence(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, SettingsFile, "PULLCUE_BASE_URL=https://settings.example\nPULLCUE_GITHUB_OWNER=settings\nPULLCUE_GITHUB_CLIENT_ID=settings\nPULLCUE_LISTEN_ADDR=:1\n")
	writeFile(t, dir, SecretsFile, "PULLCUE_BASE_URL=https://secrets.example\nPULLCUE_GITHUB_OWNER=secrets\nPULLCUE_LISTEN_ADDR=\n")
	environ := []string{
		"PULLCUE_BASE_URL=https://env.example",
		"PULLCUE_SOMETHING_UNKNOWN=ignored",
		"PATH=/usr/bin",
	}

	cfg, _, err := Load(dir, environ)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.BaseURL != "https://env.example" {
		t.Errorf("base URL = %q, want the environment's", cfg.BaseURL)
	}
	if cfg.GitHub.Owner != "secrets" {
		t.Errorf("owner = %q, want secrets.env's", cfg.GitHub.Owner)
	}
	if cfg.GitHub.ClientID != "settings" {
		t.Errorf("client ID = %q, want settings.env's", cfg.GitHub.ClientID)
	}
	// An empty value counts as unset, so settings.env's value shows through.
	if cfg.ListenAddr != ":1" {
		t.Errorf("listen address = %q, want settings.env's", cfg.ListenAddr)
	}
}

func TestFileVariant(t *testing.T) {
	t.Run("relative path and one trailing newline removed", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, dir, "webhook.txt", "from-file\n\n")
		writeFile(t, dir, "bot.txt", "bot-from-file\r\n")
		writeFile(t, dir, SecretsFile, "PULLCUE_GITHUB_WEBHOOK_SECRET_FILE=webhook.txt\n")
		cfg, _, err := Load(dir, []string{"PULLCUE_SLACK_BOT_TOKEN_FILE=bot.txt"})
		if err != nil {
			t.Fatal(err)
		}
		if got := cfg.GitHub.WebhookSecret.Reveal(); got != "from-file\n" {
			t.Errorf("webhook secret = %q", got)
		}
		if got := cfg.Slack.BotToken.Reveal(); got != "bot-from-file" {
			t.Errorf("bot token = %q", got)
		}
	})

	t.Run("absolute path and a PEM key file", func(t *testing.T) {
		dir := t.TempDir()
		keyPath := writeFile(t, t.TempDir(), "key.pem", pkcs8PEM(t))
		cfg, _, err := Load(dir, []string{"PULLCUE_GITHUB_PRIVATE_KEY_FILE=" + keyPath})
		if err != nil {
			t.Fatal(err)
		}
		if !cfg.GitHub.PrivateKey.Reveal().Equal(rsaKey(t)) {
			t.Error("private key does not match")
		}
	})

	t.Run("both set", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, dir, "webhook.txt", "from-file")
		writeFile(t, dir, SecretsFile, "PULLCUE_GITHUB_WEBHOOK_SECRET=inline-value\n")
		_, _, err := Load(dir, []string{"PULLCUE_GITHUB_WEBHOOK_SECRET_FILE=webhook.txt"})
		if err == nil {
			t.Fatal("no error")
		}
		want := "PULLCUE_GITHUB_WEBHOOK_SECRET and PULLCUE_GITHUB_WEBHOOK_SECRET_FILE are both set"
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %v", err)
		}
		if strings.Contains(err.Error(), "inline-value") || strings.Contains(err.Error(), "from-file") {
			t.Errorf("error shows a value: %v", err)
		}
	})

	t.Run("missing file", func(t *testing.T) {
		_, _, err := Load(t.TempDir(), []string{"PULLCUE_SLACK_APP_TOKEN_FILE=nope.txt"})
		if err == nil || !strings.Contains(err.Error(), "PULLCUE_SLACK_APP_TOKEN_FILE") {
			t.Errorf("error = %v", err)
		}
	})
}

func TestParsePrivateKey(t *testing.T) {
	escape := func(s string) string { return strings.ReplaceAll(strings.TrimSpace(s), "\n", `\n`) }
	b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

	for _, format := range []struct {
		name string
		pem  string
	}{
		{"PKCS#1", pkcs1PEM(t)},
		{"PKCS#8", pkcs8PEM(t)},
	} {
		for _, enc := range []struct {
			name   string
			encode func(string) string
		}{
			{"raw PEM", func(s string) string { return s }},
			{"escaped newlines", escape},
			{"base64", b64},
		} {
			t.Run(format.name+", "+enc.name, func(t *testing.T) {
				key, err := ParsePrivateKey(enc.encode(format.pem))
				if err != nil {
					t.Fatal(err)
				}
				if !key.Equal(rsaKey(t)) {
					t.Error("key does not match")
				}
			})
		}
	}

	ecKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ecDER, err := x509.MarshalPKCS8PrivateKey(ecKey)
	if err != nil {
		t.Fatal(err)
	}
	ecPEM := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: ecDER}))
	const marker = "SECRETMARKERVALUE"

	bad := map[string]string{
		"empty":                "",
		"garbage":              "not a key at all " + marker,
		"base64 of garbage":    b64("hello " + marker),
		"PEM with a bad body":  "-----BEGIN RSA PRIVATE KEY-----\n" + b64(marker) + "\n-----END RSA PRIVATE KEY-----\n",
		"PKCS#8 with bad body": "-----BEGIN PRIVATE KEY-----\n" + b64(marker) + "\n-----END PRIVATE KEY-----\n",
		"unknown block type":   "-----BEGIN CERTIFICATE-----\n" + b64(marker) + "\n-----END CERTIFICATE-----\n",
		"truncated PEM":        "-----BEGIN RSA PRIVATE KEY-----\n" + marker,
		"an EC key":            ecPEM,
	}
	for name, in := range bad {
		t.Run(name, func(t *testing.T) {
			_, err := ParsePrivateKey(in)
			if err == nil {
				t.Fatal("no error")
			}
			if strings.Contains(err.Error(), marker) || strings.Contains(err.Error(), b64(marker)) {
				t.Errorf("error shows the input: %v", err)
			}
		})
	}
}

func TestLoadPrivateKeyErrorHidesValue(t *testing.T) {
	_, _, err := Load(t.TempDir(), []string{"PULLCUE_GITHUB_PRIVATE_KEY=SECRETMARKERVALUE"})
	if err == nil {
		t.Fatal("no error")
	}
	if !strings.Contains(err.Error(), "PULLCUE_GITHUB_PRIVATE_KEY") || strings.Contains(err.Error(), "SECRETMARKERVALUE") {
		t.Errorf("error = %v", err)
	}
}

func TestKeepInvalidCredentials(t *testing.T) {
	// A damaged private key: the base64 of a PEM with its body cut short.
	damaged := base64.StdEncoding.EncodeToString([]byte(pkcs1PEM(t)[:200] + "\n-----END RSA PRIVATE KEY-----\n"))
	secrets := strings.Replace(fullSecrets(t), "PULLCUE_GITHUB_PRIVATE_KEY=", "PULLCUE_GITHUB_PRIVATE_KEY="+damaged+"\n#", 1)
	dir := t.TempDir()
	writeFile(t, dir, SettingsFile, fullSettings)
	writeFile(t, dir, SecretsFile, secrets)

	t.Run("without the flag", func(t *testing.T) {
		_, _, err := Load(dir, nil)
		if err == nil || !strings.Contains(err.Error(), "PULLCUE_GITHUB_PRIVATE_KEY") || strings.Contains(err.Error(), damaged[:40]) {
			t.Errorf("error = %v", err)
		}
	})

	t.Run("with the flag", func(t *testing.T) {
		cfg, _, err := LoadWith(dir, nil, Options{KeepInvalidCredentials: true})
		if err != nil {
			t.Fatal(err)
		}
		if len(cfg.Invalid) != 1 || cfg.Invalid[VarGitHubPrivateKey] == nil {
			t.Fatalf("invalid = %v", cfg.Invalid)
		}
		reason := cfg.Invalid[VarGitHubPrivateKey].Error()
		if !strings.Contains(reason, "PULLCUE_GITHUB_PRIVATE_KEY") || strings.Contains(reason, damaged[:40]) {
			t.Errorf("reason = %q", reason)
		}
		if cfg.GitHub.PrivateKey.IsSet() {
			t.Error("the damaged key is set")
		}
		// The key is set, so it is not missing, and the rest loaded.
		if m := cfg.Missing(); len(m) != 0 {
			t.Errorf("missing = %q", m)
		}
		if cfg.GitHub.AppID != 12345 || cfg.Slack.BotToken.Reveal() != "xoxb-bot-token-value" || cfg.BaseURL != "https://pullcue.example.com" {
			t.Errorf("the rest did not load: %+v", cfg)
		}
	})

	t.Run("every credential", func(t *testing.T) {
		env := []string{
			"PULLCUE_GITHUB_APP_ID=twelve",
			"PULLCUE_GITHUB_PRIVATE_KEY=SECRETMARKERVALUE",
			"PULLCUE_SLACK_BOT_TOKEN=xoxb-inline", "PULLCUE_SLACK_BOT_TOKEN_FILE=bot.txt",
			"PULLCUE_SLACK_APP_TOKEN_FILE=no-such-file.txt",
		}
		cfg, _, err := LoadWith(t.TempDir(), env, Options{KeepInvalidCredentials: true})
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{VarGitHubAppID, VarGitHubPrivateKey, VarSlackBotToken, VarSlackAppToken} {
			if cfg.Invalid[name] == nil {
				t.Errorf("%s is not invalid", name)
			}
		}
		for name, reason := range cfg.Invalid {
			if !strings.Contains(reason.Error(), name) || strings.Contains(reason.Error(), "SECRETMARKERVALUE") || strings.Contains(reason.Error(), "xoxb-inline") {
				t.Errorf("%s: %v", name, reason)
			}
		}
		if cfg.GitHub.AppID != 0 {
			t.Errorf("app ID %d", cfg.GitHub.AppID)
		}
		want := []string{VarGitHubClientID, VarGitHubClientSecret, VarGitHubWebhookSec}
		if got := cfg.MissingCredentials(); !reflect.DeepEqual(got, want) {
			t.Errorf("missing = %q", got)
		}
	})

	t.Run("other values still fail", func(t *testing.T) {
		_, _, err := LoadWith(t.TempDir(), []string{"PULLCUE_BASE_URL=ftp://x", "PULLCUE_GITHUB_PRIVATE_KEY=bad"},
			Options{KeepInvalidCredentials: true})
		if err == nil || !strings.Contains(err.Error(), "PULLCUE_BASE_URL") || strings.Contains(err.Error(), "PRIVATE_KEY") {
			t.Errorf("error = %v", err)
		}
	})

	t.Run("nothing invalid", func(t *testing.T) {
		d := t.TempDir()
		writeFile(t, d, SettingsFile, fullSettings)
		writeFile(t, d, SecretsFile, fullSecrets(t))
		cfg, _, err := LoadWith(d, nil, Options{KeepInvalidCredentials: true})
		if err != nil || cfg.Invalid != nil || len(cfg.Missing()) != 0 {
			t.Errorf("invalid %v, err %v", cfg.Invalid, err)
		}
	})
}

func TestMissing(t *testing.T) {
	t.Run("nothing set", func(t *testing.T) {
		cfg, _, err := Load(t.TempDir(), nil)
		if err != nil {
			t.Fatal(err)
		}
		want := []string{
			"PULLCUE_BASE_URL",
			"PULLCUE_GITHUB_APP_ID",
			"PULLCUE_GITHUB_CLIENT_ID",
			"PULLCUE_GITHUB_CLIENT_SECRET",
			"PULLCUE_GITHUB_PRIVATE_KEY",
			"PULLCUE_GITHUB_WEBHOOK_SECRET",
			"PULLCUE_SLACK_BOT_TOKEN",
			"PULLCUE_SLACK_APP_TOKEN",
		}
		if got := cfg.Missing(); !reflect.DeepEqual(got, want) {
			t.Errorf("missing = %q", got)
		}
	})

	t.Run("some set", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, dir, SettingsFile, fullSettings)
		writeFile(t, dir, SecretsFile, "PULLCUE_SLACK_BOT_TOKEN=xoxb-secret-value\nPULLCUE_GITHUB_WEBHOOK_SECRET=webhook-secret-value\n")
		cfg, _, err := Load(dir, nil)
		if err != nil {
			t.Fatal(err)
		}
		want := []string{
			"PULLCUE_GITHUB_CLIENT_SECRET",
			"PULLCUE_GITHUB_PRIVATE_KEY",
			"PULLCUE_SLACK_APP_TOKEN",
		}
		got := cfg.Missing()
		if !reflect.DeepEqual(got, want) {
			t.Errorf("missing = %q", got)
		}
		joined := strings.Join(got, " ")
		if strings.Contains(joined, "secret-value") {
			t.Errorf("missing list shows a value: %q", joined)
		}
	})
}

func TestSecretNeverPrinted(t *testing.T) {
	const value = "SECRETMARKERVALUE"
	s := NewSecret(value)
	if s.Reveal() != value || !s.IsSet() {
		t.Fatal("Reveal does not return the value")
	}

	dir := t.TempDir()
	writeFile(t, dir, SettingsFile, fullSettings)
	writeFile(t, dir, SecretsFile, fullSecrets(t))
	cfg, _, err := Load(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	keyD := cfg.GitHub.PrivateKey.Reveal().D.String()

	var outputs []string
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%d"} {
		outputs = append(outputs,
			fmt.Sprintf(verb, s),
			fmt.Sprintf(verb, &s),
			fmt.Sprintf(verb, cfg),
			fmt.Sprintf(verb, &cfg),
		)
	}
	outputs = append(outputs, fmt.Sprint(s), fmt.Sprintln(cfg))

	var text, js bytes.Buffer
	slog.New(slog.NewTextHandler(&text, nil)).Info("m", "secret", s, "config", cfg, "key", cfg.GitHub.PrivateKey)
	slog.New(slog.NewJSONHandler(&js, nil)).Info("m", "secret", s, "config", cfg, "key", cfg.GitHub.PrivateKey)
	outputs = append(outputs, text.String(), js.String())

	marshalled, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	outputs = append(outputs, string(marshalled))

	for _, out := range outputs {
		for _, leak := range []string{value, "client-secret-value", "webhook-secret-value", "xoxb-bot-token-value", "xapp-app-token-value", keyD} {
			if strings.Contains(out, leak) {
				t.Errorf("output shows a secret: %s", out)
			}
		}
	}
	if !strings.Contains(fmt.Sprintf("%v", s), placeholder) || !strings.Contains(text.String(), "secret="+placeholder) {
		t.Errorf("placeholder missing: %v / %s", s, text.String())
	}
}

func TestSecretsFileModeWarning(t *testing.T) {
	dir := t.TempDir()
	path := writeFile(t, dir, SecretsFile, "PULLCUE_SLACK_BOT_TOKEN=xoxb-x\n")

	_, warnings, err := Load(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(warnings) != 0 {
		t.Errorf("warnings with mode 0600: %q", warnings)
	}

	for _, mode := range []os.FileMode{0o640, 0o604, 0o644} {
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		_, warnings, err := Load(dir, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(warnings) != 1 || !strings.Contains(warnings[0], "can be read by users other than its owner") {
			t.Errorf("mode %o: warnings = %q", mode, warnings)
		}
	}
}

func TestBaseURL(t *testing.T) {
	tests := []struct {
		in, want string
		ok       bool
	}{
		{"https://pullcue.example.com", "https://pullcue.example.com", true},
		{"https://pullcue.example.com/", "https://pullcue.example.com", true},
		{"http://localhost:8080//", "http://localhost:8080", true},
		{"https://example.com/pullcue/", "https://example.com/pullcue", true},
		{"pullcue.example.com", "", false},
		{"ftp://pullcue.example.com", "", false},
		{"https://", "", false},
		{"https://example.com/?a=b", "", false},
		{"https://user:pw@example.com", "", false},
		{"://bad", "", false},
	}
	for _, tt := range tests {
		cfg, _, err := Load(t.TempDir(), []string{"PULLCUE_BASE_URL=" + tt.in})
		if tt.ok {
			if err != nil || cfg.BaseURL != tt.want {
				t.Errorf("%q: got %q, %v; want %q", tt.in, cfg.BaseURL, err, tt.want)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), "PULLCUE_BASE_URL") {
			t.Errorf("%q: error = %v", tt.in, err)
		} else if strings.Contains(err.Error(), "pw@") {
			t.Errorf("%q: error shows the URL: %v", tt.in, err)
		}
	}
}

func TestGitHubHost(t *testing.T) {
	cfg, _, err := Load(t.TempDir(), []string{"PULLCUE_GITHUB_HOST=github.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.GitHub.APIURL != "https://github.example.com/api/v3" ||
		cfg.GitHub.GraphQLURL != "https://github.example.com/api/graphql" ||
		cfg.GitHub.WebURL != "https://github.example.com" {
		t.Errorf("URLs = %q %q %q", cfg.GitHub.APIURL, cfg.GitHub.GraphQLURL, cfg.GitHub.WebURL)
	}

	if _, _, err := Load(t.TempDir(), []string{"PULLCUE_GITHUB_HOST=https://github.example.com"}); err == nil {
		t.Error("a host with a scheme was accepted")
	}
}

func TestStatusListenAddr(t *testing.T) {
	for in, want := range map[string]string{
		"":               "127.0.0.1:8081",
		":8081":          ":8081",
		"127.0.0.1:0":    "127.0.0.1:0",
		"localhost:9000": "localhost:9000",
		"[::1]:8081":     "[::1]:8081",
	} {
		cfg, _, err := Load(t.TempDir(), []string{"PULLCUE_STATUS_LISTEN_ADDR=" + in})
		if err != nil || cfg.StatusListenAddr != want {
			t.Errorf("%q: got %q, %v; want %q", in, cfg.StatusListenAddr, err, want)
		}
	}

	// The whole error is compared, so it holds nothing of the value.
	const want = "PULLCUE_STATUS_LISTEN_ADDR must be an address and port, such as 127.0.0.1:8081, or a port alone, such as :8081"
	for _, v := range []string{"8081", "127.0.0.1", "127.0.0.1:", ":", "::1:8081", "http://127.0.0.1:8081"} {
		if _, _, err := Load(t.TempDir(), []string{"PULLCUE_STATUS_LISTEN_ADDR=" + v}); err == nil || err.Error() != want {
			t.Errorf("%q: error = %v, want %s", v, err, want)
		}
	}
}

func TestMetricsListenAddr(t *testing.T) {
	for in, want := range map[string]string{"": "", ":9090": ":9090", "127.0.0.1:9090": "127.0.0.1:9090"} {
		cfg, _, err := Load(t.TempDir(), []string{"PULLCUE_METRICS_LISTEN_ADDR=" + in})
		if err != nil || cfg.MetricsListenAddr != want {
			t.Errorf("%q: got %q, %v; want %q", in, cfg.MetricsListenAddr, err, want)
		}
	}
	const want = "PULLCUE_METRICS_LISTEN_ADDR must be a port, such as :9090, or an address and port, such as 127.0.0.1:9090"
	for _, v := range []string{"9090", "127.0.0.1", ":"} {
		if _, _, err := Load(t.TempDir(), []string{"PULLCUE_METRICS_LISTEN_ADDR=" + v}); err == nil || err.Error() != want {
			t.Errorf("%q: error = %v, want %s", v, err, want)
		}
	}
}

func TestStatusBehindProxy(t *testing.T) {
	for in, want := range map[string]bool{"": false, "false": false, "true": true} {
		cfg, _, err := Load(t.TempDir(), []string{"PULLCUE_STATUS_BEHIND_PROXY=" + in})
		if err != nil || cfg.StatusBehindProxy != want {
			t.Errorf("%q: got %v, %v; want %v", in, cfg.StatusBehindProxy, err, want)
		}
	}
	if cfg, _, err := Load(t.TempDir(), nil); err != nil || cfg.StatusBehindProxy {
		t.Errorf("not set: got %v, %v", cfg.StatusBehindProxy, err)
	}

	// The whole error is compared, so it holds nothing of the value.
	const want = "PULLCUE_STATUS_BEHIND_PROXY must be true or false"
	for _, v := range []string{"1", "yes", "True", "TRUE", `"true"`, " true"} {
		if _, _, err := Load(t.TempDir(), []string{"PULLCUE_STATUS_BEHIND_PROXY=" + v}); err == nil || err.Error() != want {
			t.Errorf("%q: error = %v, want %s", v, err, want)
		}
	}
}

func TestStatusTeam(t *testing.T) {
	for in, want := range map[string]StatusTeam{
		"":              {},
		"acme/platform": {Org: "acme", Slug: "platform"},
		"*":             {Everyone: true},
	} {
		cfg, _, err := Load(t.TempDir(), []string{"PULLCUE_STATUS_GITHUB_TEAM=" + in, "PULLCUE_STATUS_BEHIND_PROXY=false"})
		if err != nil || cfg.StatusTeam != want || cfg.StatusTeam.IsSet() != (in != "") {
			t.Errorf("%q: got %+v, %v; want %+v", in, cfg.StatusTeam, err, want)
		}
	}
	if cfg, _, err := Load(t.TempDir(), nil); err != nil || cfg.StatusTeam.IsSet() {
		t.Errorf("not set: got %+v, %v", cfg.StatusTeam, err)
	}

	// The whole error is compared, so it holds nothing of the value.
	const want = "PULLCUE_STATUS_GITHUB_TEAM must be a team, such as acme/platform, or * for everyone in the organisation"
	for _, v := range []string{"acme", "platform/", "/platform", "/", "acme/platform/x", "acme//platform", "ac me/platform", "acme/plat form",
		" acme/platform", "acme/platform ", "acme/\tplatform", "**", " *"} {
		if _, _, err := Load(t.TempDir(), []string{"PULLCUE_STATUS_GITHUB_TEAM=" + v}); err == nil || err.Error() != want {
			t.Errorf("%q: error = %v, want %s", v, err, want)
		}
	}

	// The page is protected in one way or the other, never both.
	const both = "PULLCUE_STATUS_BEHIND_PROXY and PULLCUE_STATUS_GITHUB_TEAM are both set: set one of them"
	for _, v := range []string{"acme/platform", "*"} {
		_, _, err := Load(t.TempDir(), []string{"PULLCUE_STATUS_GITHUB_TEAM=" + v, "PULLCUE_STATUS_BEHIND_PROXY=true"})
		if err == nil || err.Error() != both {
			t.Errorf("%q and behind a proxy: error = %v, want %s", v, err, both)
		}
	}
}

func TestSetupToken(t *testing.T) {
	const short = "nineteen-characters"
	_, _, err := Load(t.TempDir(), []string{"PULLCUE_SETUP_TOKEN=" + short})
	if err == nil || !strings.Contains(err.Error(), "PULLCUE_SETUP_TOKEN") {
		t.Errorf("a token of 19 characters: error = %v", err)
	} else if strings.Contains(err.Error(), short) {
		t.Errorf("the error shows the token: %v", err)
	}
	// Without the setup token there is no setup mode, so a short one fails
	// even with KeepInvalidCredentials.
	if _, _, err := LoadWith(t.TempDir(), []string{"PULLCUE_SETUP_TOKEN=" + short}, Options{KeepInvalidCredentials: true}); err == nil {
		t.Error("a short token was kept")
	}
	cfg, _, err := Load(t.TempDir(), []string{"PULLCUE_SETUP_TOKEN=twenty-characters-ok"})
	if err != nil || cfg.SetupToken.Reveal() != "twenty-characters-ok" {
		t.Errorf("a token of 20 characters: %v", err)
	}
}

func TestFirestoreCredentialsFile(t *testing.T) {
	dir := t.TempDir()
	cfg, _, err := Load(dir, []string{"PULLCUE_STORE_URL=firestore://p", "PULLCUE_FIRESTORE_CREDENTIALS_FILE=key.json"})
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(dir, "key.json"); cfg.Firestore.CredentialsFile != want {
		t.Errorf("CredentialsFile = %q, want %q", cfg.Firestore.CredentialsFile, want)
	}
	cfg, _, err = Load(dir, []string{"PULLCUE_STORE_URL=firestore://p", "PULLCUE_FIRESTORE_CREDENTIALS_FILE=/etc/pullcue/key.json"})
	if err != nil || cfg.Firestore.CredentialsFile != "/etc/pullcue/key.json" {
		t.Errorf("an absolute path: %q, %v", cfg.Firestore.CredentialsFile, err)
	}
	for _, store := range []string{"", "PULLCUE_STORE_URL=file:pullcue.db"} {
		env := []string{"PULLCUE_FIRESTORE_CREDENTIALS_FILE=key.json"}
		if store != "" {
			env = append(env, store)
		}
		_, _, err := Load(dir, env)
		if err == nil || !strings.Contains(err.Error(), "PULLCUE_FIRESTORE_CREDENTIALS_FILE") || !strings.Contains(err.Error(), "PULLCUE_STORE_URL") {
			t.Errorf("with %q: error = %v, want one that names both variables", store, err)
		}
		cfg, _, err = LoadWith(dir, env, Options{StoreURLsElsewhere: true})
		if want := filepath.Join(dir, "key.json"); err != nil || cfg.Firestore.CredentialsFile != want {
			t.Errorf("with %q and StoreURLsElsewhere: %q, %v, want %q", store, cfg.Firestore.CredentialsFile, err, want)
		}
	}
}

func TestPostgresAuth(t *testing.T) {
	const (
		url      = "PULLCUE_STORE_URL=postgres://pullcue@db.example.com/pullcue"
		password = "PULLCUE_POSTGRES_PASSWORD=hunter2"
		auth     = "PULLCUE_POSTGRES_AUTH="
		file     = "PULLCUE_POSTGRES_GOOGLE_CREDENTIALS_FILE="
	)
	dir := t.TempDir()
	for _, tt := range []struct {
		env []string
		// want is a part of the error, or empty.
		want string
		// elsewhere is the same for a command that names its stores itself.
		elsewhere string
		iam       bool
		file      string
	}{
		{env: []string{url}},
		{env: []string{url, auth + "password", password}},
		{env: []string{url, auth + "google-iam"}, iam: true},
		{env: []string{url, auth + "google-iam", file + "key.json"}, iam: true, file: filepath.Join(dir, "key.json")},
		{env: []string{url, auth + "google-iam", file + "/etc/key.json"}, iam: true, file: "/etc/key.json"},
		{
			env:       []string{url, auth + "google-iam", password},
			want:      "PULLCUE_POSTGRES_PASSWORD is set, but with PULLCUE_POSTGRES_AUTH=google-iam",
			elsewhere: "PULLCUE_POSTGRES_PASSWORD is set, but with PULLCUE_POSTGRES_AUTH=google-iam",
		},
		{
			env:       []string{url, file + "key.json"},
			want:      "PULLCUE_POSTGRES_GOOGLE_CREDENTIALS_FILE is set, but PullCue does not sign in to Postgres with a Google token",
			elsewhere: "PULLCUE_POSTGRES_GOOGLE_CREDENTIALS_FILE is set, but PullCue does not sign in to Postgres with a Google token",
		},
		{env: []string{url, auth + "password", file + "key.json"}, want: "set PULLCUE_POSTGRES_AUTH to google-iam", elsewhere: "set PULLCUE_POSTGRES_AUTH to google-iam"},
		{env: []string{url, auth + "Google-IAM"}, want: "PULLCUE_POSTGRES_AUTH must be password or google-iam", elsewhere: "PULLCUE_POSTGRES_AUTH must be password or google-iam"},
		{env: []string{auth + "google-iam"}, want: "PULLCUE_POSTGRES_AUTH is set, but PULLCUE_STORE_URL does not name a Postgres database", iam: true},
		{env: []string{"PULLCUE_STORE_URL=firestore://p", auth + "password"}, want: "PULLCUE_POSTGRES_AUTH is set, but PULLCUE_STORE_URL does not name a Postgres database"},
		{
			env:  []string{"PULLCUE_STORE_URL=file:pullcue.db", auth + "google-iam", file + "key.json"},
			want: "PULLCUE_POSTGRES_GOOGLE_CREDENTIALS_FILE is set, but PULLCUE_STORE_URL does not name a Postgres database",
			iam:  true, file: filepath.Join(dir, "key.json"),
		},
	} {
		for _, o := range []struct {
			opts Options
			want string
		}{{Options{}, tt.want}, {Options{KeepInvalidCredentials: true}, tt.want}, {Options{StoreURLsElsewhere: true}, tt.elsewhere}} {
			cfg, _, err := LoadWith(dir, tt.env, o.opts)
			if o.want != "" {
				if err == nil || !strings.Contains(err.Error(), o.want) || strings.Contains(err.Error(), "hunter2") {
					t.Errorf("%q with %+v: error %v, want %q in it", tt.env, o.opts, err, o.want)
				}
				continue
			}
			if err != nil || cfg.Postgres.GoogleIAM != tt.iam || cfg.Postgres.GoogleCredentialsFile != tt.file {
				t.Errorf("%q with %+v: %+v, %v", tt.env, o.opts, cfg.Postgres, err)
			}
		}
	}
}

func TestPostgresPassword(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "password"), []byte("hunter2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, password := range []string{"PULLCUE_POSTGRES_PASSWORD=hunter2", "PULLCUE_POSTGRES_PASSWORD_FILE=password"} {
		for _, url := range []string{"postgres://pullcue@db.example.com/pullcue", "postgresql://pullcue@db.example.com/pullcue"} {
			cfg, _, err := Load(dir, []string{"PULLCUE_STORE_URL=" + url, password})
			if err != nil || cfg.Postgres.Password.Reveal() != "hunter2" {
				t.Errorf("%s with %s: %q, %v", password, url, cfg.Postgres.Password.Reveal(), err)
			}
			if text := fmt.Sprintf("%v %+v", cfg, cfg); strings.Contains(text, "hunter2") {
				t.Errorf("the printed configuration shows the password: %s", text)
			}
		}
		for _, url := range []string{"", "file:pullcue.db", "firestore://p"} {
			env := []string{password, "PULLCUE_STORE_URL=" + url}
			_, _, err := Load(dir, env)
			if err == nil || !strings.Contains(err.Error(), "PULLCUE_POSTGRES_PASSWORD is set") || !strings.Contains(err.Error(), "PULLCUE_STORE_URL") || strings.Contains(err.Error(), "hunter2") {
				t.Errorf("%s with %q: error = %v, want one that names both variables", password, url, err)
			}
			cfg, _, err := LoadWith(dir, env, Options{StoreURLsElsewhere: true})
			if err != nil || cfg.Postgres.Password.Reveal() != "hunter2" {
				t.Errorf("%s with %q and StoreURLsElsewhere: %v", password, url, err)
			}
		}
	}
}

func TestAppID(t *testing.T) {
	for _, v := range []string{"abc", "0", "-3", "1.5"} {
		if _, _, err := Load(t.TempDir(), []string{"PULLCUE_GITHUB_APP_ID=" + v}); err == nil {
			t.Errorf("%q accepted", v)
		}
	}
}

func TestReactions(t *testing.T) {
	cfg, _, err := Load(t.TempDir(), []string{
		"PULLCUE_REACTIONS_APPROVED=eyes, +1 ,,white_check_mark",
		"PULLCUE_REACTIONS_RE_REVIEW=recycle",
		"PULLCUE_REACTIONS_MERGED=,",
	})
	if err != nil {
		t.Fatal(err)
	}
	want := Reactions{Approved: []string{"eyes", "+1", "white_check_mark"}, ReReview: []string{"recycle"}, Merged: []string{"tada"}, Closed: []string{"x"}}
	if !reflect.DeepEqual(cfg.Reactions, want) {
		t.Errorf("reactions = %+v", cfg.Reactions)
	}

	for _, v := range []string{":tada:", "tada party"} {
		if _, _, err := Load(t.TempDir(), []string{"PULLCUE_REACTIONS_CLOSED=" + v}); err == nil {
			t.Errorf("%q accepted", v)
		}
	}
}

func TestAlertsTo(t *testing.T) {
	// Unset, set to nothing, and each kind of ID.
	for in, want := range map[string]AlertsTo{
		"":                              {},
		"PULLCUE_ALERTS_TO=":            {},
		"PULLCUE_ALERTS_TO=C0123ABCDEF": {ChannelID: "C0123ABCDEF"},
		"PULLCUE_ALERTS_TO=G0123ABCDEF": {ChannelID: "G0123ABCDEF"},
		"PULLCUE_ALERTS_TO=U0123ABCDEF": {UserID: "U0123ABCDEF"},
		"PULLCUE_ALERTS_TO=W0123ABCDEF": {UserID: "W0123ABCDEF"},
	} {
		cfg, _, err := Load(t.TempDir(), []string{in})
		if err != nil || cfg.AlertsTo != want {
			t.Errorf("%q: got %+v, %v; want %+v", in, cfg.AlertsTo, err, want)
		}
	}

	// The whole error is compared, so it holds nothing of the value. It is
	// not a credential, so it fails with KeepInvalidCredentials too.
	const want = "PULLCUE_ALERTS_TO must be a Slack channel ID, such as C0123456789, or a user ID, such as U0123456789"
	for _, v := range []string{
		"pullcue-alerts", "#pullcue-alerts", "#C0123ABCDEF", "@dev", "D0123ABCDEF", "S0123ABCDEF", "T0123ABCDEF",
		"c0123abcdef", "C0123abcdef", "C", "U", "C0123-ABCDEF", " C0123ABCDEF", "C0123ABCDEF,U0123ABCDEF", "<#C0123ABCDEF>",
	} {
		_, _, err := LoadWith(t.TempDir(), []string{"PULLCUE_ALERTS_TO=" + v}, Options{KeepInvalidCredentials: true})
		if err == nil || err.Error() != want {
			t.Errorf("%q: error = %v, want %s", v, err, want)
		}
	}
}

func TestLogFormat(t *testing.T) {
	const want = "PULLCUE_LOG_FORMAT must be text or json"
	for _, tt := range []struct {
		name, settings, secrets string
		env                     []string
		format                  LogFormat
		err                     string
	}{
		{"unset", "", "", nil, LogText, ""},
		{"empty", "PULLCUE_LOG_FORMAT=\n", "", []string{"PULLCUE_LOG_FORMAT="}, LogText, ""},
		{"text", "", "", []string{"PULLCUE_LOG_FORMAT=text"}, LogText, ""},
		{"json in the environment", "", "", []string{"PULLCUE_LOG_FORMAT=json"}, LogJSON, ""},
		{"json in settings.env", "PULLCUE_LOG_FORMAT=json\n", "", nil, LogJSON, ""},
		{"json in secrets.env", "PULLCUE_LOG_FORMAT=text\n", "PULLCUE_LOG_FORMAT=json\n", nil, LogJSON, ""},
		{"the environment wins", "PULLCUE_LOG_FORMAT=json\n", "", []string{"PULLCUE_LOG_FORMAT=text"}, LogText, ""},
		{"another value", "", "", []string{"PULLCUE_LOG_FORMAT=JSON"}, LogText, want},
		{"another value in a file", "PULLCUE_LOG_FORMAT=logfmt\n", "", nil, LogText, want},
		{"another mistake", "PULLCUE_LOG_FORMAT=json\n", "", []string{"PULLCUE_BASE_URL=nowhere"}, LogJSON,
			"PULLCUE_BASE_URL must be an http or https URL with a host and no query"},
		{"a file that does not parse", "nonsense\n", "", []string{"PULLCUE_LOG_FORMAT=json"}, LogJSON, "settings.env, line 1: expected KEY=value"},
		{"the other file does not parse", "PULLCUE_LOG_FORMAT=json\n", "nonsense\n", nil, LogJSON, "secrets.env, line 1: expected KEY=value"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFile(t, dir, SettingsFile, tt.settings)
			writeFile(t, dir, SecretsFile, tt.secrets)
			if got, _ := ReadLog(dir, tt.env); got != tt.format {
				t.Errorf("ReadLog gives %q, want %q", got, tt.format)
			}
			cfg, _, err := Load(dir, tt.env)
			switch {
			case tt.err == "" && (err != nil || cfg.LogFormat != tt.format):
				t.Errorf("Load gives %q, %v, want %q", cfg.LogFormat, err, tt.format)
			case tt.err != "" && (err == nil || !strings.HasSuffix(err.Error(), tt.err)):
				t.Errorf("Load's error is %v, want one ending in %s", err, tt.err)
			}
		})
	}
}

func TestLogLevel(t *testing.T) {
	const want = "PULLCUE_LOG_LEVEL must be debug, info, warn or error"
	for _, tt := range []struct {
		name, settings string
		env            []string
		level          slog.Level
		err            string
	}{
		{"unset", "", nil, slog.LevelInfo, ""},
		{"empty", "", []string{"PULLCUE_LOG_LEVEL="}, slog.LevelInfo, ""},
		{"debug", "", []string{"PULLCUE_LOG_LEVEL=debug"}, slog.LevelDebug, ""},
		{"info", "", []string{"PULLCUE_LOG_LEVEL=info"}, slog.LevelInfo, ""},
		{"warn", "", []string{"PULLCUE_LOG_LEVEL=warn"}, slog.LevelWarn, ""},
		{"error in settings.env", "PULLCUE_LOG_LEVEL=error\n", nil, slog.LevelError, ""},
		{"the environment wins", "PULLCUE_LOG_LEVEL=error\n", []string{"PULLCUE_LOG_LEVEL=debug"}, slog.LevelDebug, ""},
		{"another value", "", []string{"PULLCUE_LOG_LEVEL=DEBUG"}, slog.LevelInfo, want},
		{"a number", "PULLCUE_LOG_LEVEL=-4\n", nil, slog.LevelInfo, want},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFile(t, dir, SettingsFile, tt.settings)
			if _, got := ReadLog(dir, tt.env); got != tt.level {
				t.Errorf("ReadLog gives %v, want %v", got, tt.level)
			}
			cfg, _, err := Load(dir, tt.env)
			switch {
			case tt.err == "" && (err != nil || cfg.LogLevel != tt.level):
				t.Errorf("Load gives %v, %v, want %v", cfg.LogLevel, err, tt.level)
			case tt.err != "" && (err == nil || err.Error() != tt.err):
				t.Errorf("Load's error is %v, want %s", err, tt.err)
			}
		})
	}
}

func TestTLS(t *testing.T) {
	dir := t.TempDir()
	certPEM, keyPEM := selfSigned(t)
	writeFile(t, dir, "cert.pem", certPEM)
	writeFile(t, dir, "key.pem", keyPEM)

	t.Run("both set, relative paths", func(t *testing.T) {
		writeFile(t, dir, SettingsFile, "PULLCUE_TLS_CERT_FILE=cert.pem\nPULLCUE_TLS_KEY_FILE=key.pem\n")
		cfg, _, err := Load(dir, nil)
		if err != nil {
			t.Fatal(err)
		}
		if !cfg.TLS.IsSet() || len(cfg.TLS.Reveal().Certificate) != 1 {
			t.Error("certificate not loaded")
		}
	})

	t.Run("only one set", func(t *testing.T) {
		for _, env := range []string{"PULLCUE_TLS_CERT_FILE=cert.pem", "PULLCUE_TLS_KEY_FILE=key.pem"} {
			_, _, err := Load(t.TempDir(), []string{env})
			if err == nil || !strings.Contains(err.Error(), "must be set together") {
				t.Errorf("%s: error = %v", env, err)
			}
		}
	})

	t.Run("mismatched pair", func(t *testing.T) {
		other, _ := selfSigned(t)
		writeFile(t, dir, "other.pem", other)
		writeFile(t, dir, SettingsFile, "PULLCUE_TLS_CERT_FILE=other.pem\nPULLCUE_TLS_KEY_FILE=key.pem\n")
		if _, _, err := Load(dir, nil); err == nil {
			t.Error("a mismatched pair was accepted")
		}
	})
}

// selfSigned returns a certificate and its key, generated for the test.
func selfSigned(t *testing.T) (certPEM, keyPEM string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "localhost"},
		DNSNames:     []string{"localhost"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
		string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}))
}

func TestBadFileNamesLine(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, SecretsFile, "PULLCUE_SLACK_BOT_TOKEN=xoxb-x\nxoxb-SECRETMARKERVALUE\n")
	_, _, err := Load(dir, nil)
	if err == nil {
		t.Fatal("no error")
	}
	if !strings.Contains(err.Error(), "secrets.env, line 2") || strings.Contains(err.Error(), "SECRETMARKERVALUE") {
		t.Errorf("error = %v", err)
	}
}
