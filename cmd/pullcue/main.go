// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

// Command pullcue watches pull requests on GitHub and tells people in Slack
// when something needs their attention. "pullcue copy-store" copies every
// record from one store to another.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/pullcue/pullcue/internal/app"
	"github.com/pullcue/pullcue/internal/config"
)

// version is PullCue's version. A release build sets it.
var version = "dev"

func main() {
	if len(os.Args) > 1 && os.Args[1] == "copy-store" {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		code := copyStore(ctx, os.Args[2:], os.Environ(), os.Stdout, os.Stderr)
		stop()
		os.Exit(code)
	}
	configDir := flag.String("config-dir", ".", "directory holding settings.env and secrets.env")
	printVersion := flag.Bool("version", false, "print the version and exit")
	flag.Parse()
	if *printVersion {
		fmt.Println(version)
		return
	}

	format, level := config.ReadLog(*configDir, os.Environ())
	log := newLogger(format, level, os.Stdout, os.Stderr)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := app.Run(ctx, log, version, *configDir, os.Environ())
	stop()
	if err != nil {
		log.Error("PullCue has stopped because of an error", "err", err)
		os.Exit(1)
	}
}
