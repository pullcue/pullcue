# PullCue code layout: packages and objects

Status: built, 2026-12-19.

This document describes how the Go code is organised: the packages, what each one is for, and the main objects in each. It gives the shape of the code and stops short of fields and signatures. What the code has to do is in [implementation.md](implementation.md). What PullCue looks like from the outside is in [design.md](design.md), and what it does for users is in [features.md](features.md).

Package, type and method names here are not final.

## Summary

- One binary, built from `cmd/pullcue`. Everything else is under `internal/`, but for `assets`, which embeds the icons and the screenshots the setup pages serve.
- Two packages talk to the outside world, one for GitHub and one for Slack. They know nothing about the store or the features.
- The features send through a neutral package, `chat`, and never through the Slack package. Another chat platform can then be added without changing them. See [The chat platform](#the-chat-platform).
- Everything a user sees in Slack besides a notification is in one package: the command, the rule forms, the App Home tab, the subscription form, the form of an account's defaults and the offer's buttons.
- One package owns every stored record and every key.
- Each feature is a package with one main object. The object carries its dependencies and has a method for each thing that can happen.
- Decisions are pure functions. Reading the store and calling GitHub or Slack happens around them.
- A webhook is handled without calling Slack. What it leads to waits in a queue in the store, and a worker sends it from there.

## Directories

```
cmd/pullcue/     main: reads flags, makes the logger, prints the version or calls app.Run with it, or runs copy-store, which calls store.Copy. A release build sets the version
internal/
  app/           wiring: choosing the mode, building every object, the route table and HTTP server, event routing, timers
  config/        loads the configuration into one structure
  store/         the key-value interface and its backends
  records/       typed records, ID types and every key
  chat/          sending to the chat platform as the features see it: neutral types and interfaces
  httpclient/    the HTTP clients that githubapp, slackapp and store's Firestore backend call with, which give up a connection that has died
  githubapp/     GitHub: app authentication, API calls, OAuth, webhooks, manifest
  slackapp/      Slack: Web API calls, Socket Mode, install model, manifest, creating the Slack App. Implements chat
  router/        what changed on a pull request, and what follows from it: the new record, and who is told what
  pass/          a pass over a pull request, for a webhook or a wait for labels that has ended: reads, has router decide, saves the record and queues what is to be told
  queue/         the queue of what is to be told: puts entries in it, and works them for whichever delivery they are for
  notify/        the delivery that sends what the queue hands it to the chat platform: DMs to authors, and posts, edits, replies and reactions in channels
  rules/         channel rule operations and matching
  settings/      what a person has chosen to be told, under their GitHub account: the kinds of notification, the deliveries they go to, whether one is sent, changing them, and offering a repository
  access/        whether a repository is covered by an installation and readable by one of a user's GitHub accounts
  signed/        signing a value with an expiry, and verifying one
  linking/       account linking and unlinking
  signin/        Sign in with GitHub for the status page: the two cookies, the callback and the pages
  catchup/       the pass over GitHub's delivery log
  alerts/        telling whoever runs PullCue, on the chat platform, what is wrong with the deployment, and when it is over
  slackui/       Slack's screens: the /pullcue command, the rule forms, the App Home tab, the subscription and defaults forms and the offer's buttons
  setup/         setup mode's pages: signing in, the setup home with a card for each half, creating the GitHub App from a manifest, saving its block and installing it, the screen for registering it by hand, its help screen, creating the Slack App from a configuration token, installing it and saving its block, and the screen for a Slack App made by hand, which checks its tokens. Each page is an HTML file in pages/, drawn inside layout.html with the pieces in partials.html, setup.css is its stylesheet, and setup.js its one script
  status/        the status page, the health check, and the judgement of what is wrong with the deployment
  installpages/  for tests only: finds the install pages in docs/installation and reads their tables and code blocks, and checks docs/nav.json against the docs folders
assets/          the logos, icons and screenshots, for the website as well as the binary. Package assets embeds the few the setup pages serve: the icon, the one to upload to GitHub, the favicon and the screenshots of where the Slack App's two tokens are
deploy/          Dockerfile, Helm chart (helm/pullcue, with its render checks in helm/test.sh), the systemd unit pullcue.service and the deb and rpm packages' scripts (scripts/). Not Go code. GoReleaser (.goreleaser.yaml) builds the tarballs, the packages and the image from them
dev/tool/        a command for development only, never shipped: reads GitHub's delivery log, asks for redeliveries, posts a signed delivery to several copies at once, prints the Slack manifest, prints the store's records, removes the pull requests' records of a build from before the first release, imports and removes links, publishes a user's App Home tab, sets a user's subscriptions, edits channel rules
dev/browser/     runs the tests of the setup pages that need a browser, with a pinned Chromium in a Docker container
dev/packages/    check.sh, which installs, starts, upgrades and removes a .deb or an .rpm under systemd. The packages workflow runs it
dev/licenses/    generates THIRD_PARTY_LICENSES, the licences of Go and of every module in the binary, with go-licenses
```

`githubapp` and `slackapp` are named that way so that they do not clash with the package names of client libraries.

`catchup` holds one object. It is a package of its own, because it has nothing to do with notifications.

## Which package uses which

| Package | Uses |
|---|---|
| `config`, `chat`, `httpclient`, `signed`, `status`, `assets`, `installpages` (tests only) | No other PullCue package |
| `githubapp`, `store` | `httpclient` |
| `slackapp` | `chat`, `httpclient` |
| `records` | `store`, `chat` |
| `catchup` | `records` |
| `access` | `records` |
| `rules`, `settings` | `records`, `chat`, `access` |
| `linking` | `records`, `chat`, `signed`, `access` |
| `alerts` | `records`, `chat` |
| `signin` | `signed` |
| `router` | `records`, `rules`, `settings`, `chat` |
| `queue` | `router`, `records`, `settings` |
| `pass` | `router`, `queue`, `records`, `settings` |
| `notify` | `router`, `queue`, `records`, `settings`, `chat` |
| `slackui` | `slackapp`, `records`, `rules`, `settings`, `linking`, `chat` |
| `setup` | `records`, `githubapp`, `slackapp`, `assets` |
| `app` | Everything |

Feature packages, `catchup` among them but not `alerts`, also use `githubapp`, for its types, such as an event or a pull request's state. `access`, `linking`, `rules` and `settings` also ask about people through its `People`. For the GitHub calls they make, each feature package declares a small interface of its own. The real client satisfies it, and tests supply a fake. `signin` does not use `githubapp` even for its types: it has an account type of its own.

Feature packages do not use `slackapp` or `slackui` at all. They are handed the `chat` interfaces they need, as [The chat platform](#the-chat-platform) describes.

## Rules the layout follows

- **The edges know nothing.** `githubapp` and `slackapp` turn API calls and payloads into Go values and back. Neither reads the store or decides anything.
- **Only five packages know the chat platform is Slack.** They are `slackapp`, `slackui`, and the three that configure and wire it: `config`, `setup` and `app`. Every other package sees `chat`.
- **One package builds keys.** Only `records` knows a key's layout, the order in which a record and its pointer are written, and how a claim is made.
- **Decisions are pure.** Working out what changed on a PR, whether a rule matches and what a message says are functions from values to values. They are tested without GitHub, Slack or a store.
- **Operations are services, surfaces are thin.** `slackui` turns a command, a button or a submitted form into a call to `rules`, `settings` or `linking`. Anything else that edits rules or settings later, such as a chatbot or another platform's screens, calls the same methods.
- **Each app's needs are declared once.** The permissions, events and scopes are one value per app. The manifests, the link for registering the GitHub App by hand, and the checks at startup, on the setup page and on the status page all read it.
- **Objects hold configuration and dependencies, not shared state.** Anything two replicas must agree on is in the store. See [implementation.md](implementation.md#running-more-than-one-copy).
- **A package receives only what it needs.** `app` hands each object its own values from the configuration. Nothing but `app` and `config` sees the whole structure.

## Objects

### Foundation

| Object | Carries | Does |
|---|---|---|
| `config.Config` | Every resolved setting: URLs, the two listen addresses, who can see the status page on the main port, the parsed TLS pair, the store URL, the setup token, the GitHub values with the private key parsed, the Slack tokens, the reactions, the channel or user that alerts go to, and how the log is written. Beside them, the credentials that are set but cannot be used, each with its reason | `Load` builds it from the two files, the environment and the `_FILE` variants, and returns warnings. `LoadWith` can keep a credential that cannot be used as a reason rather than failing, which `app` asks for. A setup token under 20 characters fails either way. `Missing` names the base URL and the credentials that are not set, and without the setup token PullCue will not start while any is. `WebhookURL` and `CallbackURL` derive from the base URL. `config.ReadLogFormat` reads the log's format alone, before the rest, for the logger |
| `store.Store` | Nothing. It is an interface | Get, Put, Create, Delete and List. A record comes back with its version, and Put can require one. Errors say not found, already exists or conflict |
| Store backends | A bbolt file, a Cloud Firestore database, or a map | Implement `Store`. `store.Open` picks one from the store URL, and `store.Describe` says in words which one that is, and of what kind. Firestore and the map are also `store.Expirer`s. The map is for tests |
| `store.Sweep` | Nothing. It is a function | Deletes the records past their time under the prefixes `records` gives, with whatever `records` keeps beside each. Asks a backend that is a `store.Expirer` for its expired keys, and lists the prefixes of any other |
| `records.DB` | A `Store` | Typed reads and writes for every record: links and their pointers, people with what they have chosen for every repository and for each one, and the pointers from a repository to the people who have it on, rules, pull requests with their head and merge pointers, the queue's entries, destinations, shown records and kept failures, the catch-up time, alerts with the time of the last check for them and the first message to each destination, and what was done on the setup page. Claims and releases. Checks that the store is in the format of this version, and marks a new store with it. Sweeps the expired records, each closed pull request with all that belongs to it. Deleting everything under an installation or a repository, and everything of a person |
| `records.PRRef`, ID types | An installation, repository and PR number | Name what a `records.DB` method reads or writes, and `records` builds the key or prefix from them. Each kind of ID is its own type, so a repository ID cannot be passed where a team ID is wanted. A chat user is a `chat.User`, and `records` builds its keys from that |

The backends are files in the `store` package, not packages of their own, so that `Open` can construct them. One test function exercises a `Store`, and each backend's test calls it.

### The chat platform

Slack is the only chat platform today. Others may follow, as [design.md](design.md#other-chat-platforms) says. The `chat` package is what keeps that possible: it describes sending to a chat platform as the features see it, and `slackapp` is the one implementation. What each operation has to do is in [implementation.md](implementation.md#the-chat-platform).

`chat` holds types and interfaces. It has no code that talks to anything.

| Object | Carries | Does |
|---|---|---|
| `chat.User` | A tenant and a user ID | Names a person on the chat platform. Both values are the platform's own, and the rest of PullCue only stores and compares them |
| `chat.Channel` | An ID | Names a channel, in the same way |
| `chat.MessageRef` | Whatever the platform needs to find a message again | Returned when a message is sent. PullCue stores it and hands it back to reply to, edit or react to that message |
| `chat.Message` | Lines made of text, bold text, code, links, links to the user's own settings page or to a user's profile in the chat app, mentions of users, groups and channels, and small pictures, and optionally a card: a title, subtitle, body and icon that present one item, shown open or closed, with a line above it that names the message, and one under that which calls on someone to look. Optionally buttons, each with an ID, a label, a value and whether it is the primary one | A message with no platform's markup in it. The platform renders it, a card as a card where it has them and as lines where it does not, and a link to the settings page or to a user's profile as a link to wherever the platform keeps it, or as text. One marked small is shown in small print, and any can end with some. A message edited with no buttons loses them |
| `chat.Sender` | Nothing. It is an interface | Sends a DM, posts in a channel, replies to a message, edits a message and adds a reaction. An error says whether trying again could help. Of one that may be tried again, it also says how long the platform asks to wait, whether the platform failed in a way that leaves open whether the request was carried out, and whether PullCue lacks an access that only this kind of request needs |
| `chat.Directory` | Nothing. It is an interface | Gives a user's display name. Gives a user's handle: the platform's own name for the account, or the user's ID. Says whether the bot can post in a channel, that is whether it is a member, or that it cannot tell. Joins a channel |

- **`chat` covers delivery, not configuration.** The command, the rule forms and the App Home tab are Slack's own screens, written for Slack in `slackui`. They are not behind an interface. Another platform would have its own screens over the same services.
- **`slackapp.Client` implements both interfaces.**
- **Each feature is handed only the interface it needs.** `notify`, `rules`, `linking` and `alerts` get a `Sender` and a `Directory`.
- **How events arrive is the platform's own business.** Slack uses a websocket. A platform that sends commands by HTTP would get another path on the server that already receives GitHub's webhooks. `app` starts whichever it is.
- **A platform that has to store something uses the same store.** `slackapp` keeps nothing. A platform that had to remember something, for example before it could send a user a DM, would be handed `records.DB` like any feature, and `records` would define its records and keys.
- **Startup validation is outside it too.** The install model and the list of workspaces are Slack's. `app` asks `slackapp` for them directly, as the value its check returns, and logs the install model at startup. Each time the status page is drawn, and in each check for alerts, `app` reads the install model again, and for an org-level install the list of workspaces, and hands them to `status` as plain values.
- **A second platform would be two packages beside Slack's.** One is its client, with its own `Spec`. The other is its screens. It would also bring its own half on the setup page, and `app` would choose between the platforms from the configuration.

### GitHub and Slack

| Object | Carries | Does |
|---|---|---|
| `githubapp.Spec` | The permissions, events and URL paths this release expects | Compares itself with the live registration and reports the differences. Renders the manifest, and the link to GitHub's registration form for an organisation or an enterprise. Names its permissions and events as GitHub's pages do, for the setup page's help screen |
| `githubapp.App` | The app ID, private key, API host, a cache of installation tokens, the registration as last read and GitHub's last answer to whether the app is public | Calls made as the app: the registration, the installations, the installation for a repository, the delivery log and redelivery. Hands out a `Client` for an installation. Its check returns a value, `githubapp.AppCheck`: whether GitHub accepted the credentials, the registration and its differences from a `Spec`, the installations with their repository counts, those PullCue ignores, and whether the app is public. For alerts, the same check without the counts, which asks GitHub afresh whether the app is public. The status page asks afresh while that alert is open. Says whether PullCue serves an account's installation, from the registration it keeps. It also lists the installations with the first 100 repositories of each, for the setup page |
| `githubapp.Client` | One installation's token source | Calls made as an installation: a PR's current state, with the checks on its head commit when asked, a repository, the installation's repositories, the first 100 of them with their number, and their number alone, a team by its name or its ID, a membership of an organisation or of a team, a user's permission on a repository, and a user by login or by ID. Questions about a person go through `githubapp.People` |
| `githubapp.People` | The calls about people, through a small interface of its own, a logger, and a function that is given a new login. In memory: the accounts it has read by ID | Made for one operation, such as saving a form. Says whether an account can read a repository, or is a member of an organisation or a team, and takes GitHub's answer only if it is about the account with that ID. See [Questions about a person](implementation.md#questions-about-a-person) |
| `githubapp.Registrar` | GitHub's API address | The calls made before there is an app, without credentials: an account's type, and turning a manifest code into the new app and its credentials, which no error carries |
| `githubapp.OAuth` | The client ID and secret | Builds the authorisation URL. Turns a code into a GitHub user, and never returns the token |
| `githubapp.Webhooks` | The webhook secret and a handler function | An HTTP handler. Limits the memory held by bodies it has not verified, verifies the signature, decodes the payload into a typed event and the account it comes from, and calls the function, which may say that it ignored the webhook. Answers success or an error according to what the function returns, and keeps going if GitHub stops waiting |
| GitHub event types | IDs, and the facts that cannot go stale | One type per webhook event PullCue subscribes to |
| `slackapp.Spec` | The scopes, events, slash command and interactivity setting | Renders the manifest for a workspace or an org-level install, and the link to Slack's creation page filled in with it |
| `slackapp.CreatedApp` | A Slack App's ID and workspace, and, where printing it cannot show them, its client ID and secret, its app-level token and its install page's address | `CreateApp` makes it from a configuration token, with the manifest and one redirect address. Gives the install link for a state, exchanges the code of an install for the bot token, and gives the app-level token. No error it returns holds a secret, and each has a sentence for the person |
| `slackapp.Client` | The bot token, and the install model and the app's ID read at startup | Implements `chat.Sender` and `chat.Directory`: renders a `chat.Message` as Slack's markup, with a link to the settings page as a link to the app's Home tab, sends it, and returns a `chat.MessageRef` holding the channel and timestamp. Asks `conversations.info` whether the bot is a member of a channel, and names the missing scopes when Slack refuses for want of them. Joins a public channel with `conversations.join`, and does the same for its scope. Also the calls only Slack has: opening, pushing and updating a modal view, and publishing the App Home tab. Lists the workspaces the bot token can reach with `auth.teams.list`, which for an org-level install are those the app has been added to. Says in a few words, from `auth.test`, why Slack takes no messages. A command's reply goes back in its acknowledgement, through `Socket`. Its check of the bot token and an app-level token returns a value, `slackapp.Check`: whether Slack accepted each token and, if not, a sentence saying why; the install model, the names, the bot's scopes, and whether the two tokens belong to one app |
| `slackapp.Socket` | The app-level token and a handler | Runs the websocket: connect, acknowledge, reconnect. Decodes what arrives into a command, a button press or other block action, with the `chat.MessageRef` of the message it is in or the values of the view it is in, a submitted form, a home-opened event or a user change, and calls the handler. Acknowledges at once, except for a command and a submitted form, whose acknowledgements carry what the handler returns. Reports to a callback when it connects and when it loses the connection |
| Slack event types | The user as a `chat.User`, with the tenant already worked out. The channel, the trigger, and the view with its metadata and values | The tenant rule is applied here once, so nothing else handles an enterprise ID or a team ID. Only `slackui` sees these types |

### Features

| Object | Carries | Does |
|---|---|---|
| `pass.Runner` | `records.DB`, GitHub, every delivery through a small interface of its own, `settings.Deliveries`, the name of the delivery that channels are on, a function to call with the entries it has queued, a clock and a logger | `Handle` takes any GitHub event about pull requests with the time it happened: a PR changed, a check or a status finished, a workflow run failed, an installation or repository was removed. `WaitsOver` is for a timer: it makes the pass that is due once a wait for labels has ended. Each reads what `router.Decide` needs, saves the record that it returns, queues the entries through `queue.HandOver`, and returns an error if anything failed. It starts again when another copy saved the record first. It keeps every failure under its commit, and handles the kept ones of a commit it has just learned of |
| `router.Diff` | Nothing. It is a function | Takes the stored PR record, if there is one, the state just read from GitHub, and the team a webhook named. Returns the new record and a list of changes: first seen, ready for review, reviewer requested, team requested, labels changed, new head, approved, approval lost, changes requested, merged, closed, reopened. The record also says where each team's approval stands, which is how a lost one is found. `router.ReviewsComplete` holds the definition of approved |
| `router.Decide` | Nothing. It is a function | Takes the stored PR record, the state just read from GitHub or a workflow run that failed, the rules, the author's destinations and settings, what each destination has been shown, and the time. Returns the new record with the entries to queue, one for each event and destination, and the pointers and the wait for labels to write. Beside it are the functions for what surrounds a pass: whether a check, a workflow run or a failure that was kept calls for one, what is kept of a failure, the record as it is saved when its entries are in the queue and the kept failures looked up, when a webhook took place, and the record that goes with an offer |
| `records.Entry`, `records.Dest`, `records.Shown`, `records.Unmatched` | What each record holds | One event for one destination, which copy may send to a destination and when, what a destination has been told and shown about a PR, and a failure that is kept under its commit |
| `queue.Worker` | `records.DB`, every `queue.Delivery`, this copy's name, a clock and a logger. In memory: what the last reading of the queue found, and how each delivery's service answers. The times and limits are constants | `Run` reads the queue at an interval and works its destinations, several at once and each under a lease in the destination's record. It decides which entries are still to be told, hands them to their delivery, and records the result. Entries that are late wait for others and are handed over together, up to the first that is on time. A destination that could not be told is tried again later, and a service that answers nobody is tried with one destination at a time. `Wake` tells it of entries this copy has just queued. `Snapshot` says how the queue stands and how this copy's sends go |
| `queue.HandOver` | Nothing. It is a function | Puts the entries that a PR's record owes in the queue, and records the offer of a repository before it queues one |
| `queue.Delivery` | Nothing. It is an interface | `notify.Delivery` implements it. One way of telling people: which destination it has for a GitHub account, showing a `queue.Job` to a destination, and saying what is wrong with its service |
| `notify.Delivery` | The name it is stored as, `records.DB`, a `chat.Sender`, a `chat.Directory`, the reactions, a function that says why the chat platform takes no messages, a clock and a logger. In memory: until when the platform asked for no more calls of each kind | Shows a `queue.Job` to a person or a channel. It makes the edits and the reactions first and sends the one new message last, turns each answer of the platform's into what became of an entry or into another try, and keeps what it has to remember of a message in the notes of the shown record. If a job has to be tried again, the notes also hold what was done for it, so that the next try goes on from there. A person's destination is the chat user of the account's link |
| Message builders | Nothing. They are functions | Turn a PR and a change into the `chat.Message` of a DM, a channel post or a follow-up. The subscription offer is built in `settings`, by `settings.OfferMessage`, and so are the messages that replace it once it is answered, `OfferAnswered` and `OfferRefused` |
| `rules.Service` | `records.DB`, GitHub, a `chat.Directory`, a `chat.Sender`, a logger | Add, change, delete and list, each taking the `chat.User` who asked. Turns names into IDs, checks that the user can read every repository through `access`, checks the team and the channel, and saves a new rule under a number no rule has had. A refusal says which field is at fault. Each add, change and delete is announced in the rule's channel. Also says whether PullCue can post in a channel, for the UI, taking yes and logging the failure when the platform cannot tell |
| `rules.Edit` | The fields of a rule as the user wrote them, with names and not IDs. The channel. For a change, the version of the rule that was read | The input to add and change |
| `rules.Match` | Nothing. It is a function | Says whether a rule matches a PR record. Its label test is `records.PullRequest.LabelsMatch`, which `settings.Decide` uses too |
| `settings.Deliveries` | The deliveries this deployment has, each with the name it is stored as, its label, how to connect it and a function that says whether a person has it connected, and the boxes a person's first delivery starts with. `app` gives them all, and `settings` names no delivery | Reads a person. A delivery they have connected that their record lacks is added first: their first with the boxes given, and a later one as a copy of the one connected first, with the boxes set for each repository and without its silences |
| `settings.Service` | `records.DB`, `access`, a `chat.Sender`, `settings.Deliveries`, a logger, and the GitHub site an offer links the repository to | Every operation on what people have chosen, each for one GitHub account. Read, which gives the person, the deliveries with their default boxes, and the repositories in every state with each box's result, and asks `access` whether each that is on is still available. ReadRepository, the same for one repository or none, without asking GitHub, for drawing a form. ChangeDefaults. Add, for a repository typed as owner/name; TurnOn, as an offer's button does; ChangeRepository; UseDefaults, which returns one delivery's boxes for a repository to the person's defaults; Ignore, which is both turning an offer down and unsubscribing; and Silence, which stops or starts one delivery for a repository. AnswerOffer, which applies a press and edits the offer. Accounts and AccountOf give the accounts linked to a `chat.User`, and refuse one that is not theirs. Checks a repository through `access` before it is turned on or changed, except by UseDefaults and Silence, and refuses a 51st that is on. The limit is a constant. A refusal says why, in a message for the person. Changes are written with the version read, and tried again on a conflict |
| `settings.Change` | The boxes to set for a repository, those to return to the person's defaults, and the filters changed | The input to Add and ChangeRepository. What it does not name stays as it is. `settings.ParseLabels` and `settings.ParseNames` read a filter as the person wrote it |
| `settings.OfferMessage`, `settings.OfferAnswered`, `settings.OfferRefused` | Nothing. They are functions | Build the DM that offers a repository, what it becomes once it is answered, and what it says when a press is refused. A button's value names the GitHub account and the repository: `settings.ButtonValue` writes it and `settings.ParseButtonValue` reads it, for the App Home tab's buttons too |
| `settings.Decide`, `settings.Boxes` | Nothing. They are functions | Say whether a person is sent a kind of notification about a PR on a delivery, and why not, from their record and their record for the repository; and give each kind's box on a delivery as a screen shows it: ticked or not, set for the repository or following the person's default, and new or not |
| `settings.NameMatches`, `settings.FailedChecks`, `settings.IgnoresWorkflow` | Nothing. They are functions | Say whether a check's or a workflow's name matches an entry of an ignore list, which of a PR's checks a checks failed DM is about, and whether a person's repository ignores a workflow's failed runs. `settings.DefaultFilters` gives the filters a repository starts with |
| `access.Checker` | GitHub, through a small interface of its own that `rules` adds to | Says whether an installation covers a repository and one of the GitHub accounts it is given can read it, for several repositories at once. A repository is found by its ID when it has one, so a rename changes nothing. Tells a repository no installation covers from one that cannot be read. `rules.Service` gives it all of a user's linked accounts, and `settings.Service` the one whose settings change. Also makes the `githubapp.People` that these two and `linking.Linker` ask with, which writes a new login to the account's link |
| `linking.Linker` | `records.DB`, `githubapp.OAuth`, a `signed.Signer`, a `chat.Sender`, a `chat.Directory`, GitHub and its web address | Begins a link and returns the URL. Serves the callback and the confirmation page. Disconnects a user. Removes links when a chat user is deactivated or a GitHub user leaves, and for one who leaves, everything they have chosen. Imports supplied links, which only the development tool calls for now |
| `signed.Signer` | A key derived from a secret and a label, which for linking and for the sign-in are the GitHub client secret and a label of their own | Signs a value of a named kind with an expiry, and verifies one. Refuses a value of another kind, or signed under another secret or label |
| `catchup.Runner` | `githubapp.App`, through a small interface of its own, `records.DB` and a clock. The interval, the overlap and the retry limit are constants | One pass over the delivery log, and the pass a timer runs, which is skipped if another pass finished recently. `app` runs the first at startup and the second on the interval |
| `alerts.Runner` | `records.DB`, a `chat.Sender`, a `chat.Directory`, the channel or user alerts go to, a function that reads the deployment's problems and one that judges this copy's socket, this copy's name and start time, the version and host that the messages name, a clock and a logger. In memory: whether it has seen the bot in the channel and the first message sent, and its last failure to join or post. The times are constants | The check for startup, and the check a timer runs, which leaves the deployment's problems alone if another copy has just read them. Joins the channel, sends the first message, and sends and resolves alerts. Takes a problem as its own `alerts.Problem`, so that it does not use `status`. `LastFailure` gives the last failure. `app` builds it unless alerts are off, runs the first check at startup and the second on the interval, and hands it the problems that `status` judges |
| `alerts`' decision and message builders | Nothing. They are functions | Say, from one kind of problem, its record and the time, what to do and what the record becomes. Build the first message, and an alert, open or resolved, from its record |

### Surfaces and wiring

| Object | Carries | Does |
|---|---|---|
| `slackui.UI` | `linking.Linker`, `rules.Service`, `settings.Service`, the name Slack has among the deliveries, `records.DB`, and `slackapp.Client` through a small interface for views | The handler for `slackapp.Socket`. Routes a command by its first word. Opens the rule list and the rule form, and handles their buttons and submissions by calling `rules.Service`. Draws the App Home tab and handles its buttons. Opens the subscription form and draws it again when its boxes change, and handles its submission, the form of an account's defaults, the tab's other buttons and the offer's buttons by calling `settings.Service`. Passes on a user's deactivation |
| View builders | Nothing. They are functions | Turn a channel's rules into the list view, a rule into the form view, a user's linked accounts, each with the repositories it has on, into the App Home tab, each repository in a layout block of its own, a subscription into the subscription form, and an account's defaults into theirs |
| `slackui.ReadForm`, `slackui.ReadSubscriptionForm` | Nothing. They are functions | Turn a submitted rule form's values, but for the ping, into a `rules.Edit`, and a subscription form's into a `slackui.SubscriptionForm`, a field the form does not hold keeping the value it is given. The form then gives the `settings.Change` that saves what is different |
| `setup.Wizard` | The base URL, the owner, GitHub's site and API addresses, the setup token, both `Spec` values, what the configuration holds of each half, its startup check and a way to check it again, a function that makes a `githubapp.App` from a new app's ID and key, and the data store's name in words with a function that opens it and gives what reads and writes the setup progress, which is `records.DB`. In memory: the latest check of each half, why the data store is not open, the states of the manifest flow and of the Slack App's install, the owner's account once GitHub has named it, and an app created from the pages: its credentials for up to an hour, and its names and what its install check found until a restart, or else that an installation it cannot check was made, until a restart, a Slack App created from the pages: its secrets for up to an hour, and which one it is, how far its setup got and where its bot connects until a restart, and where the Slack bot connects once a check of two tokens typed in has passed, until a restart, but no token typed in. Beside them, the setup progress, a `records.SetupProgress` | An HTTP handler for each path setup mode serves: the setup home, signing in, each half's first screen, the return from GitHub, the GitHub App's block and "I have saved it", the screen that leads to installing it, the screen that says where it is installed, the screen for registering it by hand, its help screen, creating the Slack App, the screen that leads to installing it, the return from Slack, its block and "I have saved it", the screen for a Slack App made by hand, its check and "I have saved it", and the webhook, callback and `/github/installed` answers of setup mode. Exchanges the manifest code through `githubapp.Registrar`, and creates the Slack App, exchanges its code and checks Slack tokens through `slackapp`. Renders the GitHub and Slack blocks. Reads the setup progress once the store is open, and writes it at each change, with no credential in it. Writes nothing else anywhere. `setup.Asset` serves the setup pages' script, icons, favicon and screenshots, and `setup.ToPage` leads `/setup/` to `/setup`. `setup.InstalledPage` is the `/github/installed` page of normal mode, drawn without the script, the icon and the favicon, which normal mode does not serve |
| `signin.Gate` | GitHub's OAuth flow, through a small interface of its own, a `signed.Signer`, a function that says whether an account may see the page, whether cookies are `Secure`, a clock and a logger | Wraps the status page's handler, so that a browser without a session gets the sign-in page. Starts a sign-in, and serves the callback, which sets the session's cookie. Says whether a state GitHub sent back is its own, so that the callback's path can be shared with `linking.Linker`. Stores nothing. The function answers yes, no, or an error when it could not find out, which is logged and not shown |
| `status.Status` | A function that gathers the facts about the whole deployment, and what belongs to this copy: its name, its version, its start time, its socket's state and a function that gives its last failure to post an alert | Serves the status page. Calls the function each time the page is drawn, and shows what it returns, a fact that could not be read with the reason, beside this copy's state. A setter takes the socket's state, and `ThisCopy` returns what belongs to this copy. `status.Healthz` serves the health check |
| `status.Alerts`, `status.SocketAlert` | Nothing. They are functions | Judge from the same facts, and from a copy's state, which problems there are, as `status.Alert` values: a key, a level, a title, the lines that say what is wrong and what to do, and how long the problem must last. What the lines say comes from the functions the page uses, where it has it. `status.AlertKeys` lists every key |
| `app.Build` | Nothing. It is a function | Builds every object from the configuration and returns them together, the queue's worker among them. The development tool calls it. `app.Run` builds the same objects around the store it has opened and the two clients its startup checks used |
| `app.Run` | Nothing. It is a function | Loads the configuration, whose setup token decides the mode. Outside setup mode opens the store first. Runs the startup checks of each half whose variables are all set and usable. In setup mode opens the store, carrying on if it cannot, builds the `setup.Wizard`, serves the paths of setup mode and closes the store. Otherwise logs what the checks found, builds every object as `Build` does, routes GitHub events to the objects with the time each happened, serves HTTP with or without TLS, serves the status page on the local port, and on the main port if the configuration says so, behind `signin.Gate` or not, and starts the socket, the queue's worker, the catch-up loop, the sweep, the timer that ends waits for labels, the check of the store's format and, unless alerts are off, the check for alerts. Stops them on a signal, or when a later version has converted the store. It is given the version, which it logs and hands to `status` |
| Who can sign in, in `app` | Nothing. They are functions | Ask GitHub whether an account may see the status page, for `signin.Gate`, and work out from the installations the page has read what it says of who can sign in |
| The route table in `app` | Every path, its methods, who reaches it, and its handler in each mode | Both modes build their `http.ServeMux` from it, so a path with no handler in a mode is not served in it. A handler may also be absent because of the configuration, as the status page's is on the main port. GitHub's callback goes to `signin.Gate` if the state is its own, and to `linking.Linker` otherwise. The local port has an `http.ServeMux` of its own, with the status page alone. The words for who reaches a path are those of the install pages, and a test compares the two |

## How a request moves through the packages

A GitHub webhook about a pull request:

1. `githubapp.Webhooks` verifies and decodes it, and calls the routing function in `app`.
2. `app` works out when the event happened, and passes it to `pass.Runner`.
3. The runner reads the PR record through `records.DB`, the PR's state through `githubapp.Client`, and what else the decision needs.
4. `router.Decide` returns the new record, with the entries that are to be told. `router.Diff` gives it the changes, `rules.Match` the rules that apply, and `settings.Decide` whether the author wants to hear.
5. The runner saves the record, puts the entries in the queue with `queue.HandOver`, and wakes the worker. It returns, and `githubapp.Webhooks` answers GitHub.
6. `queue.Worker` takes the lease of each destination, decides which entries are still to be told, and hands them to `notify.Delivery` as a `queue.Job`.
7. The delivery builds the messages and sends them through its `chat.Sender`, which is `slackapp.Client`.
8. The worker records what the destination was told, and deletes the entries.

Adding a rule from a channel's list:

1. `slackapp.Socket` decodes the press of the Add button and calls `slackui.UI`, which pushes the form through `slackapp.Client`.
2. The user submits the form. `slackapp.Socket` decodes the submission and calls `slackui.UI` again.
3. `slackui.ReadForm` builds a `rules.Edit`, and the UI calls `rules.Service`.
4. The service checks the user's link, the repositories, the team and the channel, then writes the rule through `records.DB`.
5. The UI returns nothing, or the fields at fault. `slackapp.Socket` sends that as the acknowledgement.
6. After a save, the UI redraws the list through `slackapp.Client`.

Checks, statuses and workflow runs go the same way. Other GitHub events take the same first step: a member leaving goes to `linking.Linker`, and the ping is logged.

## Dependencies

| Library | Used by | Why |
|---|---|---|
| bbolt | `store` | The embedded file backend |
| `golang.org/x/oauth2`, with `cloud.google.com/go/compute/metadata` | `store` | Google tokens for the Firestore backend, from a credentials file or from the machine's identity on Google Cloud. The backend calls Firestore's REST API with `net/http`, so Google's Firestore client, with gRPC and protobuf, is not used |
| `slack-go/slack` | `slackapp`, and `slackui` for its Block Kit types | Socket Mode needs a websocket client, which the standard library lacks, and has its own protocol for acknowledging and reconnecting. Its Block Kit types spare writing the views' JSON by hand |

GitHub needs no library. `githubapp` makes about a dozen REST calls and two GraphQL queries with `net/http`, and signs the app's token with the standard library.

## Testing

- **Pure functions** are tested with tables of inputs and outputs: `router.Diff`, `router.Decide`, `rules.Match`, `settings.Decide`, `settings.Boxes`, `settings.NameMatches`, `settings.FailedChecks`, `slackui.ReadForm`, `slackui.ReadSubscriptionForm`, the view builders, the message builders, the decision in `alerts` and the private key parser.
- **Objects** are tested with the in-memory store, fakes for the GitHub interfaces their package declares, and one fake chat platform, `chat/chattest`, that records what was sent and can be told to fail, or to lose an answer.
- **`pass`** is tested with a real `queue.Worker`, `notify.Delivery`, store and fake chat platform behind it, and a fake GitHub. A test hands it webhooks, and checks which messages a person or a channel then has.
- **`notify.Delivery`** is tested by itself with `chat/chattest`, with a real `queue.Worker` and store on a clock the test moves, and in `app` with `slackapp.Client` and a local HTTP server that gives each of Slack's answers to each method.
- **`queue`** is tested with a delivery that records what it is given, on a clock the test moves, with the bbolt file and with Firestore's emulator. Random schedules run several workers and passes over PRs one step at a time, stop them between any two steps, and check that nothing was lost, told twice without cause or told out of order. The same schedules are run without each of the queue's rules in turn, and must then fail. `go test ./internal/queue -run Schedules -schedules 100000` runs more of them than the usual few hundred.
- **The parts joined** are tested in `app`, on a clock the test moves: whole stories of a PR, webhooks that arrive together, a stop at each write in turn, a chat platform that fails for hours, and outages through the real `catchup.Runner`. Random schedules take a PR through its life on two copies that share a store, while passes stop, copies stop, the platform is down or answers are lost, and check that everyone was told what they should be and that nothing was told twice without cause. `go test ./internal/app -run WholeSchedules -whole-schedules 10000` runs more of them than the usual 200.
- **Store backends** share one test function. Firestore runs it against Google's emulator, through `dev/firestore/test.sh`, and against a real database in a live test.
- **`githubapp` and `slackapp`** are tested against recorded payloads and a local HTTP server.
- **`setup` and `status`** are tested through `httptest`, against local stand-ins for GitHub and Slack: each page's status, headers and text, including what must be absent. Every setup page's template is drawn in a test, with data for each of its cases. One test checks that the script, `setup.js`, names the GitHub block's variables in the order the server writes them, and another that a block made by its rules loads. For each flow that handles a secret, the log is searched for it. `app` starts PullCue against the same stand-ins to test the choice of mode and what each mode serves, and walks through the status page's sign-in and linking with a client that keeps cookies and follows redirects.
- **`signin`** is tested through `httptest`, with a fake OAuth flow, a clock the test moves and a browser's cookies: every way a callback can end, and every way a session can be bad. Each page and the log are searched for the code, the state and the cookies' values.
- **The setup pages in a browser** are tested by `TestInBrowser` in `setup`, which `dev/browser/test.sh` runs and which skips without it. No workflow runs it. It serves the route table of setup mode, with the same stand-ins, to a Chromium in a container, and tests only what a browser does with the pages: what **Back** shows, the script, downloads, the content security policy, a page with the script blocked, and the width of a phone. The test drives the browser itself, with the few commands of the DevTools protocol it needs, over the browser's standard input and output, so it adds no dependency.
- **The `deploy/` files** are tested by `deploy/helm/test.sh`, which renders the chart with several sets of values and checks the output, and by `helm lint`. The test workflow, `.github/workflows/ci.yml`, runs both and builds the image and the packages with `goreleaser release --snapshot --clean`, which publishes nothing.
- **The install pages** repeat facts that live in the code, and tests beside that code compare the two, through `installpages`: the Slack manifest, its two links and the scope table with `slackapp.Spec`; the permission and event lists with `githubapp.Spec`; the variable tables and the `_FILE` list with the variables `config` reads; the path table with the route table in `app`; the table of alerts with the problems `status` judges; and the log lines of a healthy start with what a start against local stand-ins for GitHub and Slack logs. `deploy/helm/test.sh` compares the Helm values table with the chart's `values.yaml`. A failure names the page, the fact and what the code has.

## Open questions

- **A GitHub client library.** Writing the calls by hand keeps a large dependency out. If the number of calls grows well past a dozen, `go-github` may be the better trade.
- **A chat platform that lacks something.** The `thread_channel` and `emoji` modes are things Slack can do. `Sender` has no way yet for a platform to say it cannot, so that a rule asking for one is refused when it is saved. That is left until a second platform needs it.
- **One `records` package.** The alternative is for each feature to own its records. That was rejected because deciding on a notification reads links, subscriptions, rules and what was shown before together, and the features would then import each other.
