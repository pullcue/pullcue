// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

// Command tool is a development aid for PullCue. It is never shipped. It
// does what otherwise needs a person in a browser, through the same objects
// the product uses. Run it from the directory that holds settings.env and
// secrets.env.
//
//	go run ./dev/tool deliveries           lists the newest page of GitHub's delivery log
//	go run ./dev/tool delivery <id>        prints one delivery's headers and payload
//	go run ./dev/tool redeliver <id>       asks GitHub to send a delivery again
//	go run ./dev/tool deliver [-n N] <id> <url>...
//	                                       signs a delivery and posts it to each URL, N times, all at once
//	go run ./dev/tool slack-manifest       prints the Slack App manifest
//	go run ./dev/tool dump [prefix]        prints the store's records under a prefix
//	go run ./dev/tool link <login> <user>  links a GitHub login to a chat user ID, as a supplied link
//	go run ./dev/tool unlink <login>       removes a GitHub login's link
//	go run ./dev/tool home <user>          publishes a chat user's App Home tab
//	go run ./dev/tool subs <login> [...]   prints what a GitHub login has chosen, or changes one repository
//	go run ./dev/tool convert-subs [...]   copies the subscriptions an older PullCue stored, or removes them
//	go run ./dev/tool remove-prs           removes the records about pull requests that a build from before the first release left
//	go run ./dev/tool rule ...             lists, adds, changes or deletes channel rules
//	go run ./dev/tool setup-run <half>     runs PullCue from local/setup-run with none, one or both halves
//
// The delivery commands, deliver and slack-manifest do not open the store, so they can
// run beside PullCue. The others open the store, so PullCue must be stopped.
// setup-run is PullCue itself in setup mode, with both halves too, since
// local/setup-run holds a setup token. So it needs port 8080, which the
// development PullCue uses, and opens neither port 8081 nor a store.
package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/pullcue/pullcue/internal/app"
	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/config"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/linking"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/rules"
	"github.com/pullcue/pullcue/internal/settings"
	"github.com/pullcue/pullcue/internal/slackapp"
	"github.com/pullcue/pullcue/internal/store"
)

const usage = `usage:
  tool deliveries        list the newest page of GitHub's delivery log
  tool delivery <id>     print one delivery's headers and payload
  tool redeliver <id>    ask GitHub to send a delivery again
  tool deliver [-n <count>] <id> <url>...
                         read a delivery from GitHub's log, sign it with this
                         directory's webhook secret and post it to every URL,
                         count times each (default 1), all at once; print
                         each answer's status
  tool slack-manifest    print the Slack App manifest
  tool dump [prefix]     print the store's records under a prefix
  tool link <login> <chat user ID>
                         link a GitHub login to a chat user, as a supplied link
  tool unlink <login>    remove a GitHub login's link
  tool home <chat user ID>
                         publish a chat user's App Home tab
  tool subs <login>      print a GitHub login's settings and repositories
  tool subs <login> <owner/repo> [subscribe | decline | clear | <setting>=<value> ...]
                         change a GitHub login's record for a repository, in
                         order, through the settings service and its checks,
                         then print their settings: subscribe (as the defaults
                         have it, unless subscribed already), decline, clear
                         (delete the record directly), or a setting of a
                         subscribed repository: reviews_complete,
                         changes_requested, checks_failed or workflow_failed
                         =on, off or default, required_checks_only=on or off,
                         require_labels or exclude_labels=<a,b>,
                         or ignore_check or ignore_workflow=<name>, which adds
                         one name to the list each time, or empties it with
                         no name
  tool convert-subs [remove]
                         copy the subscriptions an older PullCue stored for
                         each chat user to each GitHub account they have
                         linked, keeping what the account has already and
                         leaving out offers with no answer, and leave the old
                         records; or, with remove, delete the old records,
                         copied or not
  tool remove-prs        make a data store that a build from before the first
                         release used fit for this one: remove its records
                         about pull requests, and keep its links, people's
                         settings and rules. Any other store is left alone
  tool rule list [<channel ID>]
                         print every rule, or those that post to a channel
  tool rule add <chat user ID> <channel ID> [<field>=<value> ...]
                         add a rule that posts to a channel, as a chat user
  tool rule change <chat user ID> <number> [<field>=<value> ...]
                         change the given fields of a rule, as a chat user
  tool rule delete <chat user ID> <number>
                         delete a rule, as a chat user
                         The fields are repositories, team, require_labels,
                         exclude_labels, notify_on_approval, notify_on_re_review,
                         notify_on_merge and notify_on_close. A refusal is
                         printed field by field
  tool setup-run none | github | slack | both
                         run PullCue with the configuration in local/setup-run,
                         adding only the named half's credentials from this
                         directory's settings.env and secrets.env, until
                         interrupted. No value is printed or written`

func main() {
	if len(os.Args) > 1 && os.Args[1] == "setup-run" {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		err := setupRun(ctx, os.Args[2:])
		stop()
		if err != nil {
			fmt.Fprintln(os.Stderr, "tool:", err)
			os.Exit(1)
		}
		return
	}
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
	case "deliver":
		return deliver(ctx, args, out)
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
		st, err := openStore(ctx)
		if err != nil {
			return err
		}
		return errors.Join(dump(ctx, st, prefix, out), st.Close())
	case "link":
		if len(args) != 2 {
			return errors.New(usage)
		}
		return withApp(ctx, func(a *app.App) error { return link(ctx, a, args[0], args[1], out) })
	case "unlink":
		if len(args) != 1 {
			return errors.New(usage)
		}
		return withApp(ctx, func(a *app.App) error { return unlink(ctx, a, args[0], out) })
	case "home":
		if len(args) != 1 {
			return errors.New(usage)
		}
		return withApp(ctx, func(a *app.App) error { return home(ctx, a, args[0], out) })
	case "subs":
		if len(args) < 1 {
			return errors.New(usage)
		}
		return withApp(ctx, func(a *app.App) error { return subs(ctx, a, args[0], args[1:], out) })
	case "convert-subs":
		if len(args) > 1 || len(args) == 1 && args[0] != "remove" {
			return errors.New(usage)
		}
		return withApp(ctx, func(a *app.App) error {
			if len(args) == 1 {
				return removeSubs(ctx, a.Store, out)
			}
			return convertSubs(ctx, a.Store, a.Records, a.Settings, app.SlackDelivery, out)
		})
	case "remove-prs":
		if len(args) != 0 {
			return errors.New(usage)
		}
		st, err := openStore(ctx)
		if err != nil {
			return err
		}
		return errors.Join(removePRs(ctx, st, out), st.Close())
	case "rule":
		if len(args) < 1 {
			return errors.New(usage)
		}
		return withApp(ctx, func(a *app.App) error { return rule(ctx, a, args[0], args[1:], out) })
	default:
		return errors.New(usage)
	}
}

// openStore loads the configuration from the working directory and opens the
// store it names. It fails at once if PullCue has the file open.
func openStore(ctx context.Context) (store.Store, error) {
	cfg, _, err := config.Load(".", os.Environ())
	if err != nil {
		return nil, fmt.Errorf("loading the configuration: %w", err)
	}
	return store.Open(ctx, cfg.StoreURL, store.Options{
		GoogleCredentialsFile:         cfg.Firestore.CredentialsFile,
		PostgresPassword:              cfg.Postgres.Password.Reveal(),
		PostgresGoogleIAM:             cfg.Postgres.GoogleIAM,
		PostgresGoogleCredentialsFile: cfg.Postgres.GoogleCredentialsFile,
		Log:                           slog.New(slog.NewTextHandler(os.Stderr, nil)),
	})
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

// withApp loads the configuration from the working directory, builds PullCue's
// objects as the product does, and calls f with them. It fails at once
// if PullCue has the store open.
func withApp(ctx context.Context, f func(a *app.App) error) error {
	cfg, _, err := config.Load(".", os.Environ())
	if err != nil {
		return fmt.Errorf("loading the configuration: %w", err)
	}
	if missing := cfg.Missing(); len(missing) > 0 {
		return fmt.Errorf("these variables must be set: %s", strings.Join(missing, ", "))
	}
	a, err := app.Build(ctx, cfg, slog.New(slog.NewTextHandler(os.Stderr, nil)))
	if err != nil {
		return err
	}
	return errors.Join(f(a), a.Close())
}

// githubUser looks up a GitHub login's account, asking as the app's first
// installation.
func githubUser(ctx context.Context, gh *githubapp.App, login string) (githubapp.Account, error) {
	insts, err := gh.Installations(ctx)
	if err != nil {
		return githubapp.Account{}, err
	}
	if len(insts) == 0 {
		return githubapp.Account{}, errors.New("the GitHub App has no installation to ask as")
	}
	acct, ok, err := gh.Client(insts[0].ID).User(ctx, login)
	if err != nil {
		return githubapp.Account{}, err
	}
	if !ok {
		return githubapp.Account{}, fmt.Errorf("GitHub has no user %q", login)
	}
	return acct, nil
}

// link imports a link from a GitHub login to a chat user, in the tenant of
// the Slack install.
func link(ctx context.Context, a *app.App, login, chatUser string, out io.Writer) error {
	inst, err := a.Slack.CheckInstall(ctx)
	if err != nil {
		return err
	}
	acct, err := githubUser(ctx, a.GitHub, login)
	if err != nil {
		return err
	}
	pair := linking.Pair{
		GitHubUserID: records.GitHubUserID(acct.ID),
		GitHubLogin:  acct.Login,
		Chat:         chat.User{Tenant: inst.Tenant(), ID: chatUser},
	}
	skipped, err := a.Linker.Import(ctx, []linking.Pair{pair})
	if err != nil {
		return err
	}
	if len(skipped) > 0 {
		_, err = fmt.Fprintf(out, "kept the link %s (%d) made by its owner, and imported nothing\n", acct.Login, acct.ID)
		return err
	}
	_, err = fmt.Fprintf(out, "linked %s (%d) to %s/%s\n", acct.Login, acct.ID, pair.Chat.Tenant, pair.Chat.ID)
	return err
}

// unlink removes a GitHub login's link, whoever it belongs to.
func unlink(ctx context.Context, a *app.App, login string, out io.Writer) error {
	acct, err := githubUser(ctx, a.GitHub, login)
	if err != nil {
		return err
	}
	found, err := a.Linker.Remove(ctx, records.GitHubUserID(acct.ID))
	if err != nil {
		return err
	}
	if !found {
		_, err = fmt.Fprintf(out, "%s (%d) has no link\n", acct.Login, acct.ID)
		return err
	}
	_, err = fmt.Fprintf(out, "removed the link of %s (%d)\n", acct.Login, acct.ID)
	return err
}

// chatUser names a chat user ID in the tenant of the Slack install.
func chatUser(ctx context.Context, a *app.App, id string) (chat.User, error) {
	inst, err := a.Slack.CheckInstall(ctx)
	if err != nil {
		return chat.User{}, err
	}
	return chat.User{Tenant: inst.Tenant(), ID: id}, nil
}

// home publishes a chat user's App Home tab, as opening it does. It does not
// print the view, which may hold a signed link.
func home(ctx context.Context, a *app.App, id string, out io.Writer) error {
	u, err := chatUser(ctx, a, id)
	if err != nil {
		return err
	}
	if err := a.UI.PublishHome(ctx, u); err != nil {
		return err
	}
	links, err := a.Records.LinksFor(ctx, u)
	if err != nil {
		return err
	}
	shows := "the button to connect GitHub"
	if len(links) > 0 {
		logins := make([]string, len(links))
		for i, l := range links {
			logins[i] = l.GitHubLogin
		}
		shows = "the links to " + strings.Join(logins, ", ") + " and the subscriptions"
	}
	_, err = fmt.Fprintf(out, "published the App Home tab of %s/%s, showing %s\n", u.Tenant, u.ID, shows)
	return err
}

// lists are the lists of a repository's filters, as the subs command takes
// them: labels separated by commas, or nothing to empty the list; and one name
// to ignore each time, since names can hold commas, or nothing to empty it.
var lists = []struct {
	name  string
	one   bool
	of    func(*records.RepoFilters) *[]string
	named func(*settings.Change) **[]string
}{
	{"require_labels", false, func(f *records.RepoFilters) *[]string { return &f.RequireLabels },
		func(c *settings.Change) **[]string { return &c.RequireLabels }},
	{"exclude_labels", false, func(f *records.RepoFilters) *[]string { return &f.ExcludeLabels },
		func(c *settings.Change) **[]string { return &c.ExcludeLabels }},
	{"ignore_check", true, func(f *records.RepoFilters) *[]string { return &f.IgnoreChecks },
		func(c *settings.Change) **[]string { return &c.IgnoreChecks }},
	{"ignore_workflow", true, func(f *records.RepoFilters) *[]string { return &f.IgnoreWorkflows },
		func(c *settings.Change) **[]string { return &c.IgnoreWorkflows }},
}

// subs prints what a GitHub login has chosen, or changes one repository
// first.
func subs(ctx context.Context, a *app.App, login string, args []string, out io.Writer) error {
	user, err := githubUser(ctx, a.GitHub, login)
	if err != nil {
		return err
	}
	acct := settings.Account{ID: records.GitHubUserID(user.ID), Login: user.Login}
	if len(args) > 0 {
		if err := changeSub(ctx, a, acct, args[0], args[1:], out); err != nil {
			return err
		}
	}
	s, err := a.Settings.Read(ctx, acct)
	if err != nil {
		return err
	}
	for _, d := range s.Deliveries {
		if _, err := fmt.Fprintf(out, "%s (%d) %s connected=%t defaults:%s\n", acct.Login, acct.ID, d.Name, d.On, printBoxes(d.Defaults)); err != nil {
			return err
		}
	}
	for _, r := range s.Repositories {
		if err := printSub(out, r); err != nil {
			return err
		}
	}
	return nil
}

// changeSub applies the subs command's changes, in order, to an account's
// record for a repository named owner/name, through the settings service, as
// the App Home tab and the offer's buttons do: subscribe is the offer's
// Subscribe button, decline is Ignore repository, and a run of
// <setting>=<value> changes a subscribed repository as its form does. clear
// deletes the record directly.
func changeSub(ctx context.Context, a *app.App, acct settings.Account, fullName string, changes []string, out io.Writer) error {
	owner, name, ok := strings.Cut(fullName, "/")
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
		return fmt.Errorf("%q is not owner/name\n%s", fullName, usage)
	}
	inst, ok, err := a.GitHub.RepositoryInstallation(ctx, owner, name)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("the GitHub App is not installed on %s", fullName)
	}
	repo, ok, err := a.GitHub.Client(inst.ID).Repository(ctx, owner, name)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("GitHub has no repository %s", fullName)
	}
	repoID := records.RepositoryID(repo.ID)

	// Settings are gathered and saved together, before the next change that
	// is not a setting, and at the end.
	var pending *settings.Change
	var filters records.RepoFilters
	refused := func(err error) error {
		if refusal, ok := errors.AsType[*settings.Refusal](err); ok {
			return fmt.Errorf("refused: %s", refusal.Message)
		}
		return err
	}
	save := func() error {
		if pending == nil {
			return nil
		}
		_, err := a.Settings.ChangeRepository(ctx, acct, repoID, *pending)
		pending = nil
		return refused(err)
	}
	for _, c := range changes {
		if c == "subscribe" || c == "decline" || c == "clear" {
			if err := save(); err != nil {
				return err
			}
		}
		switch c {
		case "subscribe":
			if _, err := a.Settings.TurnOn(ctx, acct, repoID); err != nil {
				return refused(err)
			}
		case "decline":
			if _, err := a.Settings.Ignore(ctx, acct, repoID); err != nil {
				return err
			}
		case "clear":
			if err := a.Records.DeletePersonRepo(ctx, acct.ID, repoID); err != nil {
				return err
			}
			if _, err := fmt.Fprintf(out, "cleared the record of %s (%d) for %s (%d)\n", acct.Login, acct.ID, repo.FullName, repo.ID); err != nil {
				return err
			}
		default:
			if pending == nil {
				r, found, err := a.Records.PersonRepo(ctx, acct.ID, repoID)
				if err != nil {
					return err
				}
				if !found || r.State != records.RepoOn {
					return fmt.Errorf("%s is not subscribed to %s, so %q has nothing to change; subscribe first", acct.Login, repo.FullName, c)
				}
				pending, filters = &settings.Change{}, r.Filters
			}
			if err := setSub(pending, &filters, c); err != nil {
				return err
			}
		}
	}
	return save()
}

// setSub applies one <setting>=<value> to a change. filters are the
// repository's as the change leaves them.
func setSub(c *settings.Change, filters *records.RepoFilters, change string) error {
	name, value, _ := strings.Cut(change, "=")
	if k := records.Kind(name); slices.Contains(settings.Kinds(), k) {
		const d = app.SlackDelivery
		switch value {
		case "on", "off":
			if c.Set == nil {
				c.Set = map[records.DeliveryName]records.Boxes{d: {}}
			}
			c.Set[d][k] = value == "on"
			c.Follow = map[records.DeliveryName][]records.Kind{d: slices.DeleteFunc(c.Follow[d], func(x records.Kind) bool { return x == k })}
			return nil
		case "default":
			c.Follow = map[records.DeliveryName][]records.Kind{d: append(c.Follow[d], k)}
			return nil
		}
	}
	if name == "required_checks_only" && (value == "on" || value == "off") {
		on := value == "on"
		c.RequiredChecksOnly = &on
		return nil
	}
	for _, l := range lists {
		if l.name != name {
			continue
		}
		list := settings.ParseLabels(value)
		if l.one {
			if list = settings.ParseNames(value); len(list) > 0 {
				list = append(slices.Clone(*l.of(filters)), list...)
			}
		}
		*l.of(filters) = list
		*l.named(c) = &list
		return nil
	}
	return fmt.Errorf("%q is not subscribe, decline, clear or <setting>=<value>\n%s", change, usage)
}

// printBoxes gives boxes as the subs command takes them. One that is set for
// a repository has a * after it.
func printBoxes(boxes []settings.Box) string {
	var b strings.Builder
	for _, x := range boxes {
		v := "off"
		if x.On {
			v = "on"
		}
		if x.Set {
			v += "*"
		}
		fmt.Fprintf(&b, " %s=%s", x.Kind, v)
	}
	return b.String()
}

// printSub prints a person's repository on one line.
func printSub(out io.Writer, r settings.Repository) error {
	parts := []string{fmt.Sprintf("%s (%d) state=%s available=%t", r.RepositoryName, r.Repository, r.State, r.Available)}
	for _, d := range slices.Sorted(maps.Keys(r.Results)) {
		parts = append(parts, string(d)+":"+printBoxes(r.Results[d]))
	}
	parts = append(parts, fmt.Sprintf("silenced=%q required_checks_only=%t", r.Silenced, r.Filters.RequiredChecksOnly))
	for _, l := range lists {
		parts = append(parts, fmt.Sprintf("%s=%q", l.name, *l.of(&r.Filters)))
	}
	offer := r.Offer
	if offer == "" {
		offer = "none"
	}
	parts = append(parts, "offer="+string(offer), "changed_at="+r.ChangedAt.UTC().Format(time.RFC3339))
	_, err := fmt.Fprintln(out, strings.Join(parts, " "))
	return err
}

// rule runs one of the rule commands through the rule service, as the
// product's forms do.
func rule(ctx context.Context, a *app.App, cmd string, args []string, out io.Writer) error {
	switch {
	case cmd == "list" && len(args) <= 1:
		var list []records.Rule
		var err error
		if len(args) == 1 {
			list, err = a.Rules.List(ctx, chat.Channel{ID: args[0]})
		} else {
			list, err = a.Records.Rules(ctx)
		}
		if err != nil {
			return err
		}
		for _, r := range list {
			if err := printRule(out, r); err != nil {
				return err
			}
		}
		return nil
	case cmd == "add" && len(args) >= 2:
		u, err := chatUser(ctx, a, args[0])
		if err != nil {
			return err
		}
		e := rules.Edit{Channel: chat.Channel{ID: args[1]}}
		if err := setFields(&e, args[2:]); err != nil {
			return err
		}
		r, err := a.Rules.Add(ctx, u, e)
		return printSaved(out, "added", r, err)
	case cmd == "change" && len(args) >= 2:
		u, err := chatUser(ctx, a, args[0])
		if err != nil {
			return err
		}
		n, err := ruleNumber(args[1])
		if err != nil {
			return err
		}
		old, found, err := a.Records.Rule(ctx, n)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("there is no rule %d", n)
		}
		e := rules.EditOf(old)
		if err := setFields(&e, args[2:]); err != nil {
			return err
		}
		r, err := a.Rules.Change(ctx, u, e)
		return printSaved(out, "changed", r, err)
	case cmd == "delete" && len(args) == 2:
		u, err := chatUser(ctx, a, args[0])
		if err != nil {
			return err
		}
		n, err := ruleNumber(args[1])
		if err != nil {
			return err
		}
		old, _, err := a.Records.Rule(ctx, n)
		if err != nil {
			return err
		}
		if err := a.Rules.Delete(ctx, u, n, old.Version); err != nil {
			return printRefusal(out, err)
		}
		_, err = fmt.Fprintf(out, "deleted rule %d\n", n)
		return err
	default:
		return errors.New(usage)
	}
}

func ruleNumber(s string) (int, error) {
	n, err := strconv.Atoi(s)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("%q is not a rule number", s)
	}
	return n, nil
}

// ruleFields are the fields of an edit, by the names the rule commands take.
var ruleFields = map[rules.Field]func(*rules.Edit, string){
	rules.FieldOrg:           func(e *rules.Edit, v string) { e.Org = v },
	rules.FieldRepositories:  func(e *rules.Edit, v string) { e.Repositories = v },
	rules.FieldTeam:          func(e *rules.Edit, v string) { e.Team = v },
	rules.FieldRequireLabels: func(e *rules.Edit, v string) { e.RequireLabels = v },
	rules.FieldExcludeLabels: func(e *rules.Edit, v string) { e.ExcludeLabels = v },
	rules.FieldOnApproval:    func(e *rules.Edit, v string) { e.OnApproval = records.Mode(v) },
	rules.FieldOnReReview:    func(e *rules.Edit, v string) { e.OnReReview = records.Mode(v) },
	rules.FieldOnMerge:       func(e *rules.Edit, v string) { e.OnMerge = records.Mode(v) },
	rules.FieldOnClose:       func(e *rules.Edit, v string) { e.OnClose = records.Mode(v) },
}

// setFields applies <field>=<value> arguments to an edit.
func setFields(e *rules.Edit, args []string) error {
	for _, arg := range args {
		name, value, ok := strings.Cut(arg, "=")
		set, known := ruleFields[rules.Field(name)]
		if !ok || !known {
			return fmt.Errorf("%q is not <field>=<value>\n%s", arg, usage)
		}
		set(e, value)
	}
	return nil
}

// printSaved prints a saved rule, or the refusal.
func printSaved(out io.Writer, did string, r records.Rule, err error) error {
	if err != nil {
		return printRefusal(out, err)
	}
	if _, err := fmt.Fprintf(out, "%s rule %d\n", did, r.Number); err != nil {
		return err
	}
	return printRule(out, r)
}

// printRefusal prints a refusal field by field and returns an error that says
// it was refused. Any other error is returned as it is.
func printRefusal(out io.Writer, err error) error {
	var ref *rules.Refusal
	if !errors.As(err, &ref) {
		return err
	}
	if _, err := fmt.Fprintf(out, "refused (%s):\n", ref.Reason); err != nil {
		return err
	}
	for _, f := range rules.Fields {
		msg, ok := ref.Fields[f]
		if !ok {
			continue
		}
		name := string(f)
		if f == rules.FieldNone {
			name = "(rule)"
		}
		if _, err := fmt.Fprintf(out, "  %s: %s\n", name, msg); err != nil {
			return err
		}
	}
	return errors.New("the rule was refused")
}

// printRule prints a rule on one line, by the names it was saved with.
func printRule(out io.Writer, r records.Rule) error {
	e := rules.EditOf(r)
	team := ""
	if r.Team != nil {
		team = fmt.Sprintf("%s (%d)", r.Team.Name, r.Team.ID)
	}
	ids := make([]string, len(r.Repositories))
	for i, repo := range r.Repositories {
		ids[i] = repo.ID.String()
	}
	_, err := fmt.Fprintf(out,
		"%d channel=%s repositories=%q (%s) team=%q require_labels=%q exclude_labels=%q notify_on_approval=%s notify_on_re_review=%s notify_on_merge=%s notify_on_close=%s saved_by=%s/%s saved_at=%s\n",
		r.Number, r.Channel.ID, e.Repositories, strings.Join(ids, ", "), team, e.RequireLabels, e.ExcludeLabels,
		r.OnApproval, r.OnReReview, r.OnMerge, r.OnClose, r.SavedBy.Tenant, r.SavedBy.ID, r.SavedAt.UTC().Format(time.RFC3339))
	return err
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

// deliver reads one delivery from GitHub's log and posts it, signed with the
// development webhook secret, to every URL count times, with every request
// started at once. It prints one line per answer. The secret and the
// signature are not printed.
func deliver(ctx context.Context, args []string, out io.Writer) error {
	count := 1
	if len(args) >= 2 && args[0] == "-n" {
		n, err := strconv.Atoi(args[1])
		if err != nil || n < 1 {
			return fmt.Errorf("-n needs a positive count, not %q", args[1])
		}
		count, args = n, args[2:]
	}
	if len(args) < 2 {
		return errors.New(usage)
	}
	id, err := strconv.ParseInt(args[0], 10, 64)
	if err != nil {
		return fmt.Errorf("%q is not a delivery ID", args[0])
	}
	urls := args[1:]
	cfg, _, err := config.Load(".", os.Environ())
	if err != nil {
		return fmt.Errorf("loading the configuration: %w", err)
	}
	if !cfg.GitHub.WebhookSecret.IsSet() {
		return fmt.Errorf("%s must be set", config.VarGitHubWebhookSec)
	}
	gh, err := githubApp()
	if err != nil {
		return err
	}
	d, err := gh.DeliveryAttempt(ctx, id)
	if err != nil {
		return err
	}
	mac := hmac.New(sha256.New, []byte(cfg.GitHub.WebhookSecret.Reveal()))
	mac.Write(d.Payload)
	signature := "sha256=" + hex.EncodeToString(mac.Sum(nil))

	type answer struct {
		url    string
		status string
	}
	answers := make(chan answer)
	client := &http.Client{Timeout: 30 * time.Second}
	for range count {
		for _, url := range urls {
			go func() {
				status, err := post(ctx, client, url, d.Headers, signature, d.Payload)
				if err != nil {
					status = "error: " + err.Error()
				}
				answers <- answer{url, status}
			}()
		}
	}
	failed := 0
	for range count * len(urls) {
		a := <-answers
		if !strings.HasPrefix(a.status, "2") {
			failed++
		}
		if _, err := fmt.Fprintf(out, "%s %s\n", a.url, a.status); err != nil {
			return err
		}
	}
	if failed > 0 {
		return fmt.Errorf("%d of %d posts were not answered 2xx", failed, count*len(urls))
	}
	return nil
}

// post sends one webhook with the delivery's headers, a new signature and
// the JSON content type, and returns the answer's status.
func post(ctx context.Context, client *http.Client, url string, headers map[string]string, signature string, body []byte) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	for k, v := range headers {
		if strings.HasPrefix(strings.ToLower(k), "x-hub-signature") {
			continue
		}
		req.Header.Set(k, v)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hub-Signature-256", signature)
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	return resp.Status, nil
}

// setupRunDir is the configuration directory of setup-run: its base URL,
// owner and setup token.
const setupRunDir = "local/setup-run"

// setupRun runs PullCue, as the product's main does, with the configuration
// in setupRunDir and the credentials of the named halves, read from the
// development settings.env and secrets.env in the working directory. The
// credentials go only into PullCue's environment, which holds no other
// PullCue variable, so that nothing else reaches it.
func setupRun(ctx context.Context, args []string) error {
	if len(args) != 1 {
		return errors.New(usage)
	}
	github := []string{config.VarGitHubAppID, config.VarGitHubClientID, config.VarGitHubClientSecret,
		config.VarGitHubPrivateKey, config.VarGitHubWebhookSec}
	slack := []string{config.VarSlackBotToken, config.VarSlackAppToken}
	var names []string
	switch args[0] {
	case "none":
	case "github":
		names = github
	case "slack":
		names = slack
	case "both":
		names = slices.Concat(github, slack)
	default:
		return errors.New(usage)
	}
	if _, err := os.Stat(setupRunDir); err != nil {
		return fmt.Errorf("%s must hold the setup run's settings.env and secrets.env: %w", setupRunDir, err)
	}
	dev := make(map[string]string)
	for _, file := range []string{config.SettingsFile, config.SecretsFile} {
		vars, err := config.ReadEnvFile(".", file)
		if err != nil {
			return err
		}
		maps.Copy(dev, vars)
	}
	var environ []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "PULLCUE_") {
			environ = append(environ, kv)
		}
	}
	for _, name := range names {
		if dev[name] == "" {
			return fmt.Errorf("%s is not set in the development configuration", name)
		}
		environ = append(environ, name+"="+dev[name])
	}
	return app.Run(ctx, slog.New(slog.NewTextHandler(os.Stderr, nil)), "dev", setupRunDir, environ)
}
