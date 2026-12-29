// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	stdlog "log"
	"log/slog"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/config"
)

// logObjects are the lines of a JSON log. Each must be one object.
func logObjects(t *testing.T, out string) []map[string]any {
	t.Helper()
	var objects []map[string]any
	for line := range strings.Lines(out) {
		var o map[string]any
		if err := json.Unmarshal([]byte(line), &o); err != nil {
			t.Fatalf("a line is not a JSON object: %v\n%s", err, line)
		}
		objects = append(objects, o)
	}
	return objects
}

// keepLogDefaults puts back, after the test, what newLogger changes for the
// whole process.
func keepLogDefaults(t *testing.T) {
	log, out, flags := slog.Default(), stdlog.Writer(), stdlog.Flags()
	level := slog.SetLogLoggerLevel(slog.LevelInfo)
	slog.SetLogLoggerLevel(level)
	t.Cleanup(func() {
		slog.SetDefault(log)
		slog.SetLogLoggerLevel(level)
		stdlog.SetOutput(out)
		stdlog.SetFlags(flags)
	})
}

func TestJSONLog(t *testing.T) {
	keepLogDefaults(t)
	var stdout, stderr bytes.Buffer
	log := newLogger(config.LogJSON, slog.LevelInfo, &stdout, &stderr)
	var none *url.URL
	log.Info("webhook", "duration", 1500*time.Millisecond, "err", errors.New("two\nlines"),
		"url", &url.URL{Scheme: "https", Host: "example.com"}, "nil_url", none, "ids", []int64{1, 2},
		"token", config.NewSecret("hunter2"), "tokens", []config.Secret[string]{config.NewSecret("hunter2")},
		slog.Group("", "action", "opened"), slog.Group("part", "level", "high", "msg", "kept"))
	log.Warn("careful")
	log.Error("broken")
	stdlog.Print("from Go's own packages")

	if stderr.Len() != 0 {
		t.Errorf("stderr has %q", stderr.String())
	}
	if strings.Contains(stdout.String(), "hunter2") {
		t.Errorf("the log holds a secret:\n%s", stdout.String())
	}
	got := logObjects(t, stdout.String())
	if len(got) != 4 {
		t.Fatalf("%d lines, want 4:\n%s", len(got), stdout.String())
	}
	for i, want := range [][2]string{{"INFO", "webhook"}, {"WARNING", "careful"}, {"ERROR", "broken"}, {"WARNING", "from Go's own packages"}} {
		if got[i]["severity"] != want[0] || got[i]["message"] != want[1] {
			t.Errorf("line %d has severity %v and message %v, want %q", i+1, got[i]["severity"], got[i]["message"], want)
		}
		if s, _ := got[i]["time"].(string); s == "" {
			t.Errorf("line %d has no time", i+1)
		}
		for _, key := range []string{"level", "msg"} {
			if _, ok := got[i][key]; ok {
				t.Errorf("line %d has %q", i+1, key)
			}
		}
	}
	delete(got[0], "time")
	fields, err := json.Marshal(got[0])
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"action":"opened","duration":"1.5s","err":"two\nlines","ids":[1,2],"message":"webhook","nil_url":"\u003cnil\u003e",` +
		`"part":{"level":"high","msg":"kept"},"severity":"INFO","token":"[secret]","tokens":["[secret]"],"url":"https://example.com"}`
	if string(fields) != want {
		t.Errorf("the first line has\n%s\nwant\n%s", fields, want)
	}
}

func TestTextLog(t *testing.T) {
	before := slog.Default()
	var stdout, stderr bytes.Buffer
	newLogger(config.LogText, slog.LevelInfo, &stdout, &stderr).Warn("careful", "duration", time.Second)
	if stdout.Len() != 0 {
		t.Errorf("stdout has %q", stdout.String())
	}
	if _, rest, _ := strings.Cut(stderr.String(), " "); rest != "level=WARN msg=careful duration=1s\n" {
		t.Errorf("stderr has %q", stderr.String())
	}
	if slog.Default() != before {
		t.Error("the text log changes slog's default logger")
	}
}

func TestLogLevel(t *testing.T) {
	keepLogDefaults(t)
	for _, format := range []config.LogFormat{config.LogText, config.LogJSON} {
		for level, want := range map[slog.Level]string{
			slog.LevelDebug: "one two three four", slog.LevelInfo: "two three four", slog.LevelWarn: "three four", slog.LevelError: "four",
		} {
			var out bytes.Buffer
			log := newLogger(format, level, &out, &out)
			log.Debug("one")
			log.Info("two")
			log.Warn("three")
			log.Error("four")
			var got []string
			for line := range strings.Lines(out.String()) {
				for _, word := range []string{"one", "two", "three", "four"} {
					if strings.Contains(line, word) {
						got = append(got, word)
					}
				}
			}
			if strings.Join(got, " ") != want {
				t.Errorf("%s at %s has %q, want %s:\n%s", format, level, got, want, out.String())
			}
			if format == config.LogJSON && level == slog.LevelDebug && logObjects(t, out.String())[0]["severity"] != "DEBUG" {
				t.Errorf("the severity of a debug line is not DEBUG:\n%s", out.String())
			}
		}
	}
}

// The program itself fails to start, so that its first line comes from
// before the configuration is loaded.
func TestFailedStartLog(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "pullcue")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("building: %v\n%s", err, out)
	}
	run := func(settings string, env ...string) (stdout, stderr string) {
		t.Helper()
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, config.SettingsFile), []byte(settings), 0o600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(bin)
		cmd.Dir, cmd.Env = dir, append([]string{"PATH=" + os.Getenv("PATH")}, env...)
		var out, errOut bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &errOut
		var exit *exec.ExitError
		if err := cmd.Run(); !errors.As(err, &exit) || exit.ExitCode() != 1 {
			t.Fatalf("PullCue ended with %v, want exit code 1", err)
		}
		return out.String(), errOut.String()
	}

	for _, tt := range []struct{ name, settings, env, want string }{
		{"set in the environment", "nonsense\n", "PULLCUE_LOG_FORMAT=json", "settings.env, line 1"},
		{"set in settings.env", "PULLCUE_LOG_FORMAT=json\nPULLCUE_BASE_URL=nowhere\n", "", config.VarBaseURL},
	} {
		stdout, stderr := run(tt.settings, tt.env)
		if stderr != "" {
			t.Errorf("%s: stderr has %q", tt.name, stderr)
		}
		got := logObjects(t, stdout)
		if len(got) != 1 {
			t.Fatalf("%s: %d lines, want 1:\n%s", tt.name, len(got), stdout)
		}
		if err, _ := got[0]["err"].(string); got[0]["severity"] != "ERROR" || got[0]["message"] != "PullCue has stopped because of an error" || !strings.Contains(err, tt.want) {
			t.Errorf("%s: %s", tt.name, stdout)
		}
	}

	// What stopped PullCue is logged at every level.
	if _, stderr := run("nonsense\n", "PULLCUE_LOG_LEVEL=error"); !strings.Contains(stderr, "level=ERROR") {
		t.Errorf("at the level error: stderr %q", stderr)
	}
	if _, stderr := run("", "PULLCUE_LOG_LEVEL=loud"); !strings.Contains(stderr, config.VarLogLevel+" must be debug, info, warn or error") {
		t.Errorf("a level that is none: stderr %q", stderr)
	}

	stdout, stderr := run("", "PULLCUE_LOG_FORMAT=xml")
	if stdout != "" || !strings.Contains(stderr, "level=ERROR") || !strings.Contains(stderr, config.VarLogFormat+" must be text or json") {
		t.Errorf("another value: stdout %q, stderr %q", stdout, stderr)
	}
}
