// Command tool is a development aid for Pull Cue. It is never shipped. It
// does what otherwise needs a person in a browser, through the same objects
// the product uses. Run it from the directory that holds settings.env and
// secrets.env.
//
//	go run ./dev/tool deliveries           lists the newest page of GitHub's delivery log
//	go run ./dev/tool delivery <id>        prints one delivery's headers and payload
//	go run ./dev/tool redeliver <id>       asks GitHub to send a delivery again
//	go run ./dev/tool slack-manifest       prints the Slack App manifest
//	go run ./dev/tool dump [prefix]        prints the store's records under a prefix
//
// The delivery commands and slack-manifest do not open the store, so they can
// run beside Pull Cue. dump opens the store, so Pull Cue must be stopped.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/pullcue/pullcue/internal/app"
	"github.com/pullcue/pullcue/internal/config"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/slackapp"
	"github.com/pullcue/pullcue/internal/store"
)

const usage = `usage:
  tool deliveries        list the newest page of GitHub's delivery log
  tool delivery <id>     print one delivery's headers and payload
  tool redeliver <id>    ask GitHub to send a delivery again
  tool slack-manifest    print the Slack App manifest
  tool dump [prefix]     print the store's records under a prefix`

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	err := run(ctx, os.Args[1:], os.Stdout)
	cancel()
	if err != nil {
		fmt.Fprintln(os.Stderr, "tool:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New(usage)
	}
	cmd, args := args[0], args[1:]
	switch cmd {
	case "deliveries":
		if len(args) != 0 {
			return errors.New(usage)
		}
		gh, err := githubApp()
		if err != nil {
			return err
		}
		return deliveries(ctx, gh, out)
	case "delivery", "redeliver":
		if len(args) != 1 {
			return errors.New(usage)
		}
		id, err := strconv.ParseInt(args[0], 10, 64)
		if err != nil {
			return fmt.Errorf("%q is not a delivery ID", args[0])
		}
		gh, err := githubApp()
		if err != nil {
			return err
		}
		if cmd == "delivery" {
			return delivery(ctx, gh, id, out)
		}
		if err := gh.Redeliver(ctx, id); err != nil {
			return err
		}
		_, err = fmt.Fprintf(out, "asked GitHub to redeliver %d\n", id)
		return err
	case "slack-manifest":
		if len(args) != 0 {
			return errors.New(usage)
		}
		m, err := slackapp.CurrentSpec().Manifest(false)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(out, "%s\n", m)
		return err
	case "dump":
		if len(args) > 1 {
			return errors.New(usage)
		}
		prefix := ""
		if len(args) == 1 {
			prefix = args[0]
		}
		st, err := openStore()
		if err != nil {
			return err
		}
		return errors.Join(dump(ctx, st, prefix, out), st.Close())
	default:
		return errors.New(usage)
	}
}

// openStore loads the configuration from the working directory and opens the
// store it names. It fails at once if Pull Cue has the file open.
func openStore() (store.Store, error) {
	cfg, _, err := config.Load(".", os.Environ())
	if err != nil {
		return nil, fmt.Errorf("loading the configuration: %w", err)
	}
	return store.Open(cfg.StoreURL)
}

// dump prints one line per record under prefix, in key order: the key, the
// version, the expiry if it has one, and the JSON document.
func dump(ctx context.Context, st store.Store, prefix string, out io.Writer) error {
	recs, err := st.List(ctx, prefix)
	if err != nil {
		return err
	}
	for _, r := range recs {
		var value bytes.Buffer
		if err := json.Compact(&value, r.Value); err != nil {
			value.Reset()
			value.Write(r.Value)
		}
		expires := ""
		if !r.Expires.IsZero() {
			expires = " expires=" + r.Expires.UTC().Format(time.RFC3339)
		}
		if _, err := fmt.Fprintf(out, "%s v%s%s %s\n", r.Key, r.Version, expires, value.Bytes()); err != nil {
			return err
		}
	}
	return nil
}

// githubApp loads the configuration from the working directory and returns
// the client that calls GitHub as the app.
func githubApp() (*githubapp.App, error) {
	cfg, _, err := config.Load(".", os.Environ())
	if err != nil {
		return nil, fmt.Errorf("loading the configuration: %w", err)
	}
	if cfg.GitHub.AppID == 0 || !cfg.GitHub.PrivateKey.IsSet() {
		return nil, fmt.Errorf("%s and %s must be set", config.VarGitHubAppID, config.VarGitHubPrivateKey)
	}
	return app.NewGitHubApp(cfg), nil
}

// deliveries prints one line per attempt in the newest page of the log. The
// status is quoted, because GitHub's can end in a space.
func deliveries(ctx context.Context, gh *githubapp.App, out io.Writer) error {
	attempts, _, err := gh.Deliveries(ctx, "")
	if err != nil {
		return err
	}
	for _, a := range attempts {
		event := a.Event
		if a.Action != "" {
			event += "." + a.Action
		}
		redelivery := ""
		if a.Redelivery {
			redelivery = " redelivery"
		}
		if _, err := fmt.Fprintf(out, "%d %s %s %-40s %d %q%s\n",
			a.ID, a.DeliveredAt.UTC().Format(time.RFC3339), a.GUID, event, a.StatusCode, a.Status, redelivery); err != nil {
			return err
		}
	}
	return nil
}

// delivery prints one attempt's request as JSON: its headers, without the
// signatures, and its payload.
func delivery(ctx context.Context, gh *githubapp.App, id int64, out io.Writer) error {
	d, err := gh.DeliveryAttempt(ctx, id)
	if err != nil {
		return err
	}
	headers := make(map[string]string, len(d.Headers))
	for k, v := range d.Headers {
		if strings.HasPrefix(strings.ToLower(k), "x-hub-signature") {
			continue
		}
		headers[k] = v
	}
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	return enc.Encode(struct {
		Headers map[string]string `json:"headers"`
		Payload json.RawMessage   `json:"payload"`
	}{headers, d.Payload})
}
