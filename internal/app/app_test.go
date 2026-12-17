package app

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"
)

func TestRunWithoutCredentials(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	err := Run(context.Background(), log, t.TempDir(), []string{"PULLCUE_SLACK_BOT_TOKEN=xoxb-SECRETMARKERVALUE"})
	if err == nil {
		t.Fatal("no error")
	}
	msg := err.Error()
	for _, name := range []string{"PULLCUE_BASE_URL", "PULLCUE_GITHUB_APP_ID", "PULLCUE_SLACK_APP_TOKEN"} {
		if !strings.Contains(msg, name) {
			t.Errorf("error does not name %s: %v", name, err)
		}
	}
	if strings.Contains(msg, "PULLCUE_SLACK_BOT_TOKEN") || strings.Contains(msg, "SECRETMARKERVALUE") {
		t.Errorf("error names a variable that is set, or a value: %v", err)
	}
}
