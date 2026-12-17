// Command pullcue watches pull requests on GitHub and tells people in Slack
// when something needs their attention.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/pullcue/pullcue/internal/app"
)

// version is PullCue's version. A release build sets it.
var version = "dev"

func main() {
	configDir := flag.String("config-dir", ".", "directory holding settings.env and secrets.env")
	printVersion := flag.Bool("version", false, "print the version and exit")
	flag.Parse()
	if *printVersion {
		fmt.Println(version)
		return
	}

	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := app.Run(ctx, log, version, *configDir, os.Environ())
	stop()
	if err != nil {
		log.Error("pullcue stopped", "err", err)
		os.Exit(1)
	}
}
