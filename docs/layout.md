# Pull Cue code layout: packages and objects

Status: proposed, 2026-12-16. Nothing here is built yet.

This document describes how the Go code is organised: the packages, what each one is for, and the main objects in each. It gives the shape of the code and stops short of fields and signatures. What the code has to do is in [implementation.md](implementation.md). What Pull Cue looks like from the outside is in [design.md](design.md), and what it does for users is in [features.md](features.md).

Package, type and method names here are not final.

## Summary

- One binary, built from `cmd/pullcue`. Everything else is under `internal/`.
- Two packages talk to the outside world, one for GitHub and one for Slack. They know nothing about the store or the features.
- The features reach Slack through a neutral package, `chat`, and never through the Slack package. Another chat platform can then be added without changing them. See [The chat platform](#the-chat-platform).
- One package owns every stored record and every key.
- Each feature is a package with one main object. The object carries its dependencies and has a method for each thing that can happen.
- Decisions are pure functions. Reading the store and calling GitHub or Slack happens around them.

## Directories

```
cmd/pullcue/     main: reads flags, calls app.Run
internal/
  app/           wiring: setup or normal mode, HTTP server, event routing, timers
  config/        loads the configuration into one structure
  store/         the key-value interface and its backends
  records/       typed records, ID types and every key
  chat/          the chat platform as the features see it: neutral types and interfaces
  githubapp/     GitHub: app authentication, API calls, OAuth, webhooks, manifest
  slackapp/      Slack: Web API calls, Socket Mode, install model, manifest. Implements chat
  notify/        pull request changes, personal and channel notifications
  rules/         channel rule operations and matching
  linking/       account linking and unlinking
  catchup/       the pass over GitHub's delivery log
  bot/           the /pullcue command
  slackhome/     the App Home tab, which only Slack has
  setup/         the setup wizard
  status/        the status page and the health check
deploy/          Dockerfile, Helm chart, systemd unit. Not Go code
```

`githubapp` and `slackapp` are named that way so that they do not clash with the package names of client libraries.

## Which package uses which

| Package | Uses |
|---|---|
| `config`, `store`, `chat`, `githubapp`, `status` | No other Pull Cue package |
| `slackapp` | `chat` |
| `records` | `store`, `chat` |
| `catchup` | `records` |
| `rules`, `linking` | `records`, `chat` |
| `notify` | `records`, `rules`, `chat` |
| `bot` | `records`, `rules`, `linking`, `chat` |
| `slackhome` | `slackapp`, `records`, `linking`, `chat` |
| `setup` | `githubapp`, `slackapp` |
| `app` | Everything |

Feature packages also use `githubapp`, but only for its types, such as an event or a pull request's state. For the GitHub calls they make, each feature package declares a small interface of its own. The real client satisfies it, and tests supply a fake.

Feature packages do not use `slackapp` at all. They are handed the `chat` interfaces they need, as [The chat platform](#the-chat-platform) describes.

## Rules the layout follows

- **The edges know nothing.** `githubapp` and `slackapp` turn API calls and payloads into Go values and back. Neither reads the store or decides anything.
- **Only five packages know the chat platform is Slack.** They are `slackapp`, `slackhome`, and the three that configure and wire it: `config`, `setup` and `app`. Every other package sees `chat`.
- **One package builds keys.** Only `records` knows a key's layout, the order in which a record and its pointer are written, and how a claim is made.
- **Decisions are pure.** Working out what changed on a PR, whether a rule matches and what a message says are functions from values to values. They are tested without GitHub, Slack or a store.
- **Operations are services, surfaces are thin.** `bot` parses a command and calls `rules` or `linking`. Anything else that edits rules later, such as the App Home tab, calls the same methods.
- **Each app's needs are declared once.** The permissions, events and scopes are one value per app. The manifest, the enterprise registration link and startup validation all read it.
- **Objects hold configuration and dependencies, not shared state.** Anything two replicas must agree on is in the store. See [implementation.md](implementation.md#running-more-than-one-copy).
- **A package receives only what it needs.** `app` hands each object its own values from the configuration. Nothing but `app` and `config` sees the whole structure.

## Objects

### Foundation

| Object | Carries | Does |
|---|---|---|
| `config.Config` | Every resolved setting: URLs, listen address, the parsed TLS pair, the store URL, the setup token, the GitHub values with the private key parsed, the Slack tokens, the reactions | `Load` builds it from the two files, the environment and the `_FILE` variants, and returns warnings. `HasCredentials` chooses between setup and normal mode. `WebhookURL` and `CallbackURL` derive from the base URL |
| `store.Store` | Nothing. It is an interface | Get, Put, Create, Delete and List. A record comes back with its version, and Put can require one. Errors say not found, already exists or conflict |
| Store backends | A bbolt file, a Firestore client, or a map | Implement `Store`. `store.Open` picks one from the store URL. The map is for tests |
| `store.Sweep` | Nothing. It is a function | Lists the kinds of record that can expire and deletes those past their time. Skips a backend that says it expires records itself |
| `records.DB` | A `Store` | Typed reads and writes for every record: links and their pointers, subscriptions, rules, pull requests with their head and merge pointers, channel posts, sent notifications, the catch-up time. Claims and releases. Deleting everything under an installation or a repository |
| `records.PRRef`, ID types | An installation, repository and PR number | Give the key or prefix for what they name. Each kind of ID is its own type, so a repository ID cannot be passed where a team ID is wanted. A chat user is a `chat.User`, and `records` builds its keys from that |

The backends are files in the `store` package, not packages of their own, so that `Open` can construct them. One test function exercises a `Store`, and each backend's test calls it.

### The chat platform

Slack is the only chat platform today. Others may follow, as [design.md](design.md#other-chat-platforms) says. The `chat` package is what keeps that possible: it describes a chat platform as the features see it, and `slackapp` is the one implementation. What each operation has to do is in [implementation.md](implementation.md#the-chat-platform).

`chat` holds types and interfaces. It has no code that talks to anything.

| Object | Carries | Does |
|---|---|---|
| `chat.User` | A tenant and a user ID | Names a person on the chat platform. Both values are the platform's own, and the rest of Pull Cue only stores and compares them |
| `chat.Channel` | An ID | Names a channel, in the same way |
| `chat.MessageRef` | Whatever the platform needs to find a message again | Returned when a message is sent. Pull Cue stores it and hands it back to reply to, edit or react to that message |
| `chat.Message` | Lines made of text, links, and mentions of users and channels | A message with no platform's markup in it. The platform renders it |
| `chat.Command` | The user who ran it, the channel it was run in, and its text | A `/pullcue` command as it arrived. The platform has already verified the user |
| `chat.Sender` | Nothing. It is an interface | Sends a DM, posts in a channel, replies to a message, edits a message and adds a reaction. An error says whether trying again could help |
| `chat.Directory` | Nothing. It is an interface | Gives a user's display name. Turns a channel as typed in a command into a `chat.Channel`. Says whether the bot can post in a channel |
| `chat.Handler` | Nothing. It is an interface | What a platform calls when something arrives. One method takes a command and returns the reply. The other is told that a user was deactivated |

- **Delivery is `Sender`, and configuration is `Handler`.** `Sender` only goes out. `Handler` is the way in: commands arrive through it and their replies go back.
- **`slackapp` implements `Sender` and `Directory`, and calls a `Handler`.** `bot.Bot` is that `Handler`.
- **Each feature is handed only the interface it needs.** `notify` gets a `Sender`. `rules` gets a `Directory`. `linking` gets both.
- **How events arrive is the platform's own business.** Slack uses a websocket. A platform that sends commands by HTTP would get another path on the server that already receives GitHub's webhooks. `app` starts whichever it is, and `Handler` is the same.
- **A platform that has to store something uses the same store.** `slackapp` keeps nothing. A platform that had to remember something, for example before it could send a user a DM, would be handed `records.DB` like any feature, and `records` would define its records and keys.
- **The App Home tab is outside the interface.** It is a Slack surface, and no other platform is promised one. `slackhome` draws it and calls the same service methods as the commands do.
- **Startup validation is outside it too.** The install model and the list of workspaces are Slack's. `app` asks `slackapp` for them directly and reports them to `status`.
- **A second platform would be a package beside `slackapp`.** It would bring its own client, its own `Spec` and its own step in the wizard. `app` would choose between them from the configuration.

### GitHub and Slack

| Object | Carries | Does |
|---|---|---|
| `githubapp.Spec` | The permissions, events and URL paths this release expects | Renders the manifest and the enterprise registration link. Compares itself with the live registration and reports the differences |
| `githubapp.App` | The app ID, private key, API host and a cache of installation tokens | Calls made as the app: the registration, the installations, the installation for a repository, the delivery log and redelivery. Hands out a `Client` for an installation |
| `githubapp.Client` | One installation's token source | Calls made as an installation: a PR's current state, the checks on a commit, a team, a membership, a user's permission on a repository |
| `githubapp.OAuth` | The client ID and secret | Builds the authorize URL. Turns a code into a GitHub user, and never returns the token |
| `githubapp.Webhooks` | The webhook secret and a handler function | An HTTP handler. Verifies the signature, decodes the payload into a typed event and calls the function. Answers success or an error according to what the function returns, and keeps going if GitHub stops waiting |
| GitHub event types | IDs, and the facts that cannot go stale | One type per webhook event Pull Cue subscribes to |
| `slackapp.Spec` | The scopes, events and slash command | Renders the manifest for a workspace or an org-level install |
| `slackapp.Client` | The bot token and the install model read at startup | Implements `chat.Sender` and `chat.Directory`: renders a `chat.Message` as Slack's markup, sends it, and returns a `chat.MessageRef` holding the channel and timestamp. Also the calls only Slack has: publishing the App Home tab and listing workspaces |
| `slackapp.Socket` | The app-level token, a `chat.Handler` and a handler for App Home events | Runs the websocket: connect, acknowledge, reconnect. Turns a slash command into a `chat.Command` and a user change into a deactivation, and calls the `chat.Handler`. Sends the reply so that only the user sees it. Passes a home-opened event or a button press to the App Home handler |
| Slack event types | The user as a `chat.User`, with the tenant already worked out | The tenant rule is applied here once, so nothing else handles an enterprise ID or a team ID. Only `slackhome` sees these types |

### Features

| Object | Carries | Does |
|---|---|---|
| `notify.Engine` | `records.DB`, GitHub, a `chat.Sender`, a clock, the reactions and the time windows | One method per kind of GitHub event: a PR changed, a check failed, a workflow run failed, an installation or repository was removed. Each reads what it needs, decides, sends, saves the record last and returns an error if anything failed |
| `notify.Diff` | Nothing. It is a function | Takes the stored PR record and the state just read from GitHub. Returns the new record and a list of changes: opened, ready for review, team requested, labels changed, approved, approval lost, merged, closed, reopened |
| `notify.Notification` | A destination, a key, a message and a mode | What the personal and channel code both produce from a list of changes. One send function then claims the key, calls the `Sender`, stores the `chat.MessageRef` it returns and releases the key on failure |
| Message builders | Nothing. They are functions | Turn a PR and a change into the `chat.Message` of a DM, a channel post or a follow-up |
| `rules.Service` | `records.DB`, GitHub, a `chat.Directory` | Add, change, delete and list, each taking the `chat.User` who asked. Turns names into IDs, checks that the user can read every repository, checks the team and the channel, and claims the rule's number |
| `rules.Edit` | The fields of a rule as the user wrote them, with names and not IDs | The input to add and change |
| `rules.Match` | Nothing. It is a function | Says whether a rule matches a PR record |
| `linking.Linker` | `records.DB`, `githubapp.OAuth`, a signer, a `chat.Sender`, a `chat.Directory`, GitHub | Begins a link and returns the URL. Serves the callback and the confirmation page. Disconnects a user. Removes links when a chat user is deactivated or a GitHub user leaves. Imports supplied links |
| `linking.Signer` | A key derived from the GitHub client secret | Signs a value with an expiry, and verifies one |
| `catchup.Runner` | `githubapp.App`, `records.DB`, a clock, the interval and the retry limit | One pass over the delivery log. A loop that runs a pass at startup and then on the interval |

### Surfaces and wiring

| Object | Carries | Does |
|---|---|---|
| `bot.Bot` | `linking.Linker`, `rules.Service`, `records.DB` | The `chat.Handler`. Routes a command by its first words, calls the service and returns the reply as a `chat.Message`. Passes on a user's deactivation |
| `slackhome.Home` | `linking.Linker`, `records.DB`, `slackapp.Client` | The handler for App Home events. Draws the tab, and handles its buttons and toggles by calling the same methods as the commands |
| `bot.Parse` | Nothing. It is a function | Splits a command's text into the action, its arguments and its `name=value` fields, with quoting |
| `setup.Wizard` | The base URL, the owner, the GitHub host, the setup token, both `Spec` values, and the credentials gathered so far, in memory | An HTTP handler for each step. Exchanges the manifest code for credentials. Renders the `settings.env` and `secrets.env` blocks. Optionally writes a Kubernetes Secret |
| `status.Status` | Facts reported to it: validation results, whether the ping arrived, whether the socket is connected. A function to call for live counts | Setters for the facts. Serves the status page and the health check |
| `app.Run` | Nothing. It is a function | Loads the configuration. In setup mode, serves the wizard and nothing else. Otherwise builds every object, routes GitHub events to them, serves HTTP with or without TLS, and starts the socket, the catch-up loop and the sweep. Stops them on a signal |

The optional Kubernetes Secret write in `setup` is one HTTPS call to the cluster API with the pod's service account token. It does not need a Kubernetes client library.

## How a request moves through the packages

A GitHub webhook about a pull request:

1. `githubapp.Webhooks` verifies and decodes it, and calls the routing function in `app`.
2. `app` passes it to `notify.Engine`.
3. The engine reads the PR's state through `githubapp.Client` and the PR record through `records.DB`.
4. `notify.Diff` returns the new record and the changes. `rules.Match` picks the rules that apply.
5. The engine sends each `Notification` through its `chat.Sender`, which is `slackapp.Client`, claiming its key in `records.DB` first.
6. The engine saves the record and returns. `githubapp.Webhooks` answers GitHub.

A `/pullcue rule add` command:

1. `slackapp.Socket` turns it into a `chat.Command` and calls `bot.Bot`.
2. `bot.Parse` splits the text. The bot builds a `rules.Edit` and calls `rules.Service`.
3. The service checks the user's link, the repositories, the team and the channel, then writes the rule through `records.DB`.
4. The bot returns the reply as a `chat.Message`, and `slackapp.Socket` sends it to the user.

Other GitHub events take the same first step and are routed elsewhere: a member leaving goes to `linking.Linker`, and the ping goes to `status.Status`.

## Dependencies

| Library | Used by | Why |
|---|---|---|
| bbolt | `store` | The embedded file backend |
| The Cloud Firestore client | `store` | The Firestore backend |
| `slack-go/slack` | `slackapp` | Socket Mode needs a websocket client, which the standard library lacks, and has its own protocol for acknowledging and reconnecting |

GitHub needs no library. `githubapp` makes about a dozen REST calls and two GraphQL queries with `net/http`, and signs the app's token with the standard library.

## Testing

- **Pure functions** are tested with tables of inputs and outputs: `notify.Diff`, `rules.Match`, `bot.Parse`, the message builders and the private key parser.
- **Objects** are tested with the in-memory store, fakes for the GitHub interfaces their package declares, and one fake chat platform that records what was sent.
- **Store backends** share one test function. Firestore runs it against Google's emulator.
- **`githubapp` and `slackapp`** are tested against recorded payloads and a local HTTP server.

## Open questions

- **A GitHub client library.** Writing the calls by hand keeps a large dependency out. If the number of calls grows well past a dozen, `go-github` may be the better trade.
- **`catchup` as a package.** It is one object. It could live in `notify`, but it has nothing to do with notifications.
- **A chat platform that lacks something.** The `thread_channel` and `emoji` modes are things Slack can do. `Sender` has no way yet for a platform to say it cannot, so that a rule asking for one is refused when it is saved. That is left until a second platform needs it.
- **`slackhome` as a package.** It exists so that `bot` stays free of Slack. It is small, and could instead be a file in `app`.
- **One `records` package.** The alternative is for each feature to own its records. That was rejected because sending a notification reads links, subscriptions, rules and posts together, and the features would then import each other.
