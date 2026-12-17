// Command pullcue watches pull requests on GitHub and tells people in Slack
// when something needs their attention.
package main

import (
	"context"
	"flag"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/pullcue/pullcue/internal/app"
)

func main() {
	configDir := flag.String("config-dir", ".", "directory holding settings.env and secrets.env")
	flag.Parse()

	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := app.Run(ctx, log, *configDir, os.Environ())
	stop()
	if err != nil {
		log.Error("pullcue stopped", "err", err)
		os.Exit(1)
	}
}
