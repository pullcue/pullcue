// Package app wires Pull Cue together and runs it.
package app

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/pullcue/pullcue/internal/config"
)

// Run loads the configuration from configDir and environ and runs Pull Cue
// until ctx is done or something fails.
func Run(ctx context.Context, log *slog.Logger, configDir string, environ []string) error {
	cfg, warnings, err := config.Load(configDir, environ)
	if err != nil {
		return fmt.Errorf("loading the configuration: %w", err)
	}
	for _, w := range warnings {
		log.Warn(w)
	}
	// The setup wizard is not built, so every credential must be set.
	if missing := cfg.Missing(); len(missing) > 0 {
		return fmt.Errorf("these variables must be set: %s", strings.Join(missing, ", "))
	}
	log.Info("configuration loaded", "base_url", cfg.BaseURL)
	return nil
}
