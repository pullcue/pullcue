// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"fmt"
	"io"
	"log/slog"

	"github.com/pullcue/pullcue/internal/config"
)

// newLogger returns PullCue's logger, which leaves out what is less severe than
// level. As text it writes to stderr. As JSON it
// writes one object per line to stdout, and what Go's own packages log goes
// there too, as warnings, so that nothing but a crash of the runtime is on
// stderr.
func newLogger(format config.LogFormat, level slog.Level, stdout, stderr io.Writer) *slog.Logger {
	if format != config.LogJSON {
		return slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: level}))
	}
	log := slog.New(slog.NewJSONHandler(stdout, &slog.HandlerOptions{Level: level, ReplaceAttr: jsonAttr}))
	slog.SetLogLoggerLevel(slog.LevelWarn)
	slog.SetDefault(log)
	return log
}

// jsonAttr gives the level and the message the names that Google Cloud
// Logging reads, and WARN its name there. A duration, and any other value
// that has a text form of its own, is written as that text, as the text log
// has it, and not as a number or as its fields.
func jsonAttr(groups []string, a slog.Attr) slog.Attr {
	if len(groups) == 0 {
		switch a.Key {
		case slog.LevelKey:
			level := a.Value.String()
			if level == slog.LevelWarn.String() {
				level = "WARNING"
			}
			return slog.String("severity", level)
		case slog.MessageKey:
			a.Key = "message"
			return a
		}
	}
	switch a.Value.Kind() {
	case slog.KindDuration:
		a.Value = slog.StringValue(a.Value.Duration().String())
	case slog.KindAny:
		switch v := a.Value.Any().(type) {
		case error, fmt.Stringer:
			// Sprint takes a nil pointer, as calling the method may not.
			a.Value = slog.StringValue(fmt.Sprint(v))
		}
	}
	return a
}
