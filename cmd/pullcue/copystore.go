// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"

	"github.com/pullcue/pullcue/internal/config"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/store"
)

const copyStoreUsage = `usage: pullcue copy-store --from <store URL> --to <store URL> [--config-dir <dir>]

Copies every record from one store to another. Run it while PullCue is in
setup mode on Firestore or Postgres, or while PullCue is stopped. In setup
mode on either of them PullCue sends nothing and does not use the file, so it
can keep running during a copy in either direction.

Nothing in the destination is overwritten. A record that is already there
with the same value and expiry is left as it is, and one with another value
or expiry stops the copy. To check a copy, run the same command again: it
then copies 0 records.

The default file store is written out in full, as file:pullcue.db. Put a
Postgres address in single quotes, because the shell reads ? and & in its own
way. The password goes in PULLCUE_POSTGRES_PASSWORD and not in the address.

How to change to another store, step by step:
https://pullcue.dev/docs/installation/datastore/#changing-to-another-store`

// copyStore runs "pullcue copy-store" with its arguments and returns the
// exit code: 0 when the copy is done, 1 when it failed, and 2 for a usage
// error. The configuration is read only for Firestore's Google credentials file
// and for how to sign in to Postgres, which are used whatever PULLCUE_STORE_URL
// names: the copy may run before the URL is changed, or to move back from another
// store.
func copyStore(ctx context.Context, args, environ []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("copy-store", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	from := fs.String("from", "", "the store to copy from")
	to := fs.String("to", "", "the store to copy to")
	configDir := fs.String("config-dir", ".", "directory holding settings.env and secrets.env")
	usage := func(msg string) int {
		_, _ = fmt.Fprintf(stderr, "pullcue copy-store: %s\n%s\n", msg, copyStoreUsage)
		return 2
	}
	if err := fs.Parse(args); errors.Is(err, flag.ErrHelp) {
		return usage(err.Error())
	} else if err != nil {
		// The error is not shown, because it repeats the option as it was typed, and
		// that can have an address with a password in it.
		return usage("an option is mistyped, or has no value")
	}
	switch {
	case fs.NArg() > 0:
		// The argument is not shown, because it can be an address with a password.
		return usage("there is an argument that belongs to no option")
	case *from == "" || *to == "":
		return usage("--from and --to are both required, each a store URL such as file:pullcue.db, firestore://<project> or postgres://<user>@<host>/<database>")
	case *from == *to:
		return usage("--from and --to name the same store")
	}

	log := slog.New(slog.NewTextHandler(stderr, nil))
	fail := func(err error) int {
		log.Error("copy-store failed", "err", err)
		return 1
	}
	cfg, _, err := config.LoadWith(*configDir, environ, config.Options{KeepInvalidCredentials: true, StoreURLsElsewhere: true})
	if err != nil {
		return fail(fmt.Errorf("loading the configuration: %w", err))
	}
	opts := store.Options{
		GoogleCredentialsFile:         cfg.Firestore.CredentialsFile,
		PostgresPassword:              cfg.Postgres.Password.Reveal(),
		PostgresGoogleIAM:             cfg.Postgres.GoogleIAM,
		PostgresGoogleCredentialsFile: cfg.Postgres.GoogleCredentialsFile,
		Log:                           log,
	}
	src, err := store.Open(ctx, *from, opts)
	if err != nil {
		return fail(fmt.Errorf("opening %s: %w", storeName(*from, "--from"), err))
	}
	defer func() { _ = src.Close() }()
	dst, err := store.Open(ctx, *to, opts)
	if err != nil {
		return fail(fmt.Errorf("opening %s: %w", storeName(*to, "--to"), err))
	}
	for _, s := range []struct {
		name string
		store.Store
	}{{storeName(*from, "--from"), src}, {storeName(*to, "--to"), dst}} {
		if err := records.New(s).CheckFormat(ctx); err != nil {
			return fail(errors.Join(fmt.Errorf("%s: %w", s.name, err), dst.Close()))
		}
	}
	copied, present, err := store.Copy(ctx, src, dst)
	err = errors.Join(err, dst.Close())
	_, _ = fmt.Fprintf(stdout, "copied %d records; %d were already there\n", copied, present)
	if err != nil {
		return fail(err)
	}
	return 0
}

// storeName names the store of an option in a message. It never repeats the URL
// as it was typed, because a mistyped one can have a password in it.
func storeName(url, option string) string {
	if name, _ := store.Describe(url); name != "" {
		return name
	}
	return "the store that " + option + " names"
}
