# PullCue implementation: how it works inside

Status: built, 2026-12-18, apart from what is noted here. The [passes](#the-pass) and [the queue](#the-queue) have run against the real GitHub and Slack, and so have [the rounds](#the-round), with one account, one copy of PullCue and no webhook arriving. What is left to see of the rounds is under [Open questions](#open-questions). Not built yet: the option that restricts an enterprise-owned app to named organisations (all its installations are accepted), reading an org-level install's workspaces at startup with `auth.teams.list` (the status page, the check for alerts and the daily check for people who have left read them), and suggested links. The [alerts](#alerts) have been tried in a real public channel with one problem, failing webhooks: the join, the first message, the alert, a restart that repeated nothing, and the edit once it was over. Not yet in a private channel, as a DM, or with the other problems. The [daily check for people who have left](#the-daily-check-for-people-who-have-left) has listed the members of a real GitHub organisation. It has also removed someone who had left the last of two organisations. The rest of it has been tested only with stand-ins for GitHub and Slack. The paths for GitHub Enterprise Server are in the code but have not been tested. Those for an enterprise-owned GitHub App have been tried on two organisations of a trial enterprise on github.com, and those for Slack org-level installs in one workspace of a Grid sandbox. A person has created and installed a Slack App with the setup page as it now is, and has created a GitHub App with an earlier form of it. What is left to see there is under [Open questions](#open-questions). A person has signed in with GitHub to see the status page, as a member of a team and with `*`, been refused for a team that does not exist, and linked an account beside it, all on one organisation. A person has tried in Slack linking, the App Home tab, unsubscribing as it was before Slack's confirmation dialog, the rule forms, the subscription form and the offer's buttons. Not yet all that a ping does, the subscription form drawn again as its boxes change, links to the App Home tab, or Slack's confirmation dialog on Unsubscribe: see [Open questions](#open-questions).

This document describes how PullCue does what the other documents promise: the GitHub events it listens for, the API calls it makes, what it stores, how it finds out what no webhook told it and what runs on a timer. What PullCue looks like from the outside is in [design.md](design.md). What it does for users is in [features.md](features.md). How the code is organised is in [layout.md](layout.md).

What users see as a [channel notification](features.md#channel-notifications) is called a rule here, as in the code, the data store and the log.

Names, keys and layouts here are not final.

## Overview

PullCue hears of what happens on GitHub in two ways. A webhook tells it of one change at once. And every 5 minutes it asks GitHub which pull requests changed, and looks at those that differ from its own records. So a webhook that is lost makes a notification a few minutes late.

This is what follows from a webhook:

1. A GitHub webhook arrives. PullCue verifies its signature with the webhook secret.
2. The webhook says which pull request changed. PullCue reads that PR's current state from the GitHub API.
3. It compares that state with its own record of the PR to work out what changed, and from that which personal notifications and channel rules apply.
4. It saves its record of the PR, and puts an entry in a queue in the store for each person and channel that is to be told of something.
5. It answers GitHub with success. It has made no call to Slack.
6. A worker takes the entries from the queue, writes each message from the PR as it is by then, and calls Slack. An entry stays in the queue until Slack has taken its message or refused it, or until it is a day old.

Every 5 minutes PullCue also goes through steps 2 to 4 for each PR that GitHub gives as changed and whose record says something else. That makes up for a webhook that never came, for one that PullCue could not handle, and for all that happened while PullCue was stopped: see [Asking GitHub what changed](#asking-github-what-changed).

If a step before the answer fails, PullCue answers GitHub with an error, and GitHub records the delivery as failed. Trouble with Slack fails no webhook: see [The queue](#the-queue).

Slack events and commands arrive on the Socket Mode websocket and are handled the same way: verify, read or change the store, reply.

## HTTP paths

PullCue serves these paths on its base URL, except `/status`, which has a port of its own and is on the base URL only when the configuration says so. Who must be able to reach each one is in [design.md](design.md#connectivity) and [network.md](installation/network.md#paths).

| Path | Method | Used for | Reached by |
|---|---|---|---|
| `/github/webhook` | POST | GitHub webhooks. In setup mode, answered 503. See [What setup mode serves](#what-setup-mode-serves) | GitHub |
| `/github/connect` | GET | When a person [links their GitHub account](#the-flow) with `/pullcue connect`, and when someone [signs in to see the status page](#signing-in). In setup mode, a page saying PullCue is being set up, answered 503 | Your users' browsers |
| `/github/connect` | POST | The confirmation page's form. In setup mode, as for GET | Your users' browsers |
| `/github/installed` | GET | GitHub's redirect after the owner installs the app, the app's setup URL. In setup mode, a redirect to `/setup/github/installed`. Otherwise a page saying PullCue is installed and the tab can be closed, or, if the `installation_id` that GitHub adds is of an installation on an account that does not own the app, that PullCue uninstalls itself from there. See [Uninstalling](#uninstalling-from-other-accounts) | The browsers of the people doing the install |
| `/setup` | GET | The setup home, or the sign-in form. Setup mode only | The browsers of the people doing the install |
| `/setup/` | GET | A redirect to `/setup`. Setup mode only | The browsers of the people doing the install |
| `/setup/assets/{name}` | GET | The setup pages' script, icon, favicon and screenshots, from a fixed list of names, without sign-in. Setup mode only | The browsers of the people doing the install |
| `/setup/signin` | POST | The sign-in form. Setup mode only | The browsers of the people doing the install |
| `/setup/github` | GET | The GitHub App's first screen, which creates it, or the sign-in form. Setup mode only | The browsers of the people doing the install |
| `/setup/github/created` | GET | GitHub's redirect after it creates the app from the manifest. Setup mode only | The browsers of the people doing the install |
| `/setup/github/secrets` | GET | The new GitHub App's block of secrets, or the sign-in form. Setup mode only | The browsers of the people doing the install |
| `/setup/github/saved` | POST | "I have saved it", under the GitHub block. Setup mode only | The browsers of the people doing the install |
| `/setup/github/install` | GET | The screen that leads to the new GitHub App's install page, or the sign-in form. Setup mode only | The browsers of the people doing the install |
| `/setup/github/installed` | GET | The screen that says where the new GitHub App is installed and which repositories it sees, or the sign-in form. Setup mode only | The browsers of the people doing the install |
| `/setup/github/manual` | GET | The screen for registering the app by hand, or the sign-in form. Setup mode only | The browsers of the people doing the install |
| `/setup/github/manual/saved` | POST | "I have saved it", at the end of that screen. Setup mode only | The browsers of the people doing the install |
| `/setup/github/help` | GET | The GitHub App's help screen, or the sign-in form. Setup mode only | The browsers of the people doing the install |
| `/setup/slack` | GET | The Slack App's first screen, which takes a configuration token to create it, or the sign-in form. Setup mode only | The browsers of the people doing the install |
| `/setup/slack/create` | POST | Creates the Slack App with the configuration token. Setup mode only | The browsers of the people doing the install |
| `/setup/slack/install` | GET | The screen that leads to the new Slack App's install page, or the sign-in form. Setup mode only | The browsers of the people doing the install |
| `/setup/slack/installed` | GET | Slack's redirect after the install, or the sign-in form. Setup mode only | The browsers of the people doing the install |
| `/setup/slack/secrets` | GET | The new Slack App's block of secrets, or the sign-in form. Setup mode only | The browsers of the people doing the install |
| `/setup/slack/saved` | POST | "I have saved it", under the new Slack App's block. Setup mode only | The browsers of the people doing the install |
| `/setup/slack/manual` | GET | The screen for creating the Slack App by hand, which takes its two tokens, or the sign-in form. Setup mode only | The browsers of the people doing the install |
| `/setup/slack/manual/saved` | POST | "I have saved it", under the block of two tokens checked by hand. Setup mode only | The browsers of the people doing the install |
| `/setup/slack/check` | POST | The Slack tokens' check. Setup mode only | The browsers of the people doing the install |
| `/status` | GET | The status page. Normal mode only, and on the main port only with `PULLCUE_STATUS_BEHIND_PROXY` or `PULLCUE_STATUS_GITHUB_TEAM`. See [The status page](#the-status-page) | Whoever runs PullCue |
| `/status/signin` | GET | The start of the status page's sign-in, a redirect to GitHub. Normal mode only, on the main port only, and only with `PULLCUE_STATUS_GITHUB_TEAM`. See [Signing in](#signing-in) | Whoever runs PullCue |
| `/healthz` | GET | The health check, 200 while PullCue is serving. Both modes | Your orchestrator or load balancer |

- **One table.** Every path is a row of one route table in `app`, with its methods, who reaches it, and its handler in each mode. Both modes build their server from it, so a path with no handler in the running mode answers 404, and another method on a path answers 405. `/status` has a handler on the main port only in normal mode with `PULLCUE_STATUS_BEHIND_PROXY` or `PULLCUE_STATUS_GITHUB_TEAM` set, so with neither every method on the path answers 404 there. `/status/signin` has one only with the second. A test compares the table with [network.md](installation/network.md#paths).
- The webhook URL and the callback URL registered with GitHub are the base URL followed by these paths, and so are the manifest's redirect URL and setup URL.
- The confirmation form posts back to the same path, so a deployment that exposes only some paths needs just those under `/github/`, and `/setup` while it is being set up.
- **Headers are limited to 64 KB** on every path and every port. A request with larger ones is answered 431. PullCue holds a request's headers while it waits for the body, and anyone can send them.

## GitHub

### Authentication

PullCue signs a short-lived token with the app's private key and exchanges it for an installation token, which lasts one hour. It keeps one installation token per installation in memory and requests a new one when a call finds less than 5 minutes left on the old one. Callers that need the same installation's token at once wait for one request rather than each making their own.

### Installations

- Installations are a list, and PullCue does not store it. Every webhook carries an installation ID, and API tokens are minted per installation. When PullCue needs the whole list, or the installation that covers a repository, it asks GitHub.
- Apart from the timers, only rare actions need the list: opening the rule form, saving a rule, the membership checks after a user links or a member leaves, drawing the status page and signing in to see it. Each costs one extra API call, though a member leaving costs two, and sign-ins to the status page share one for 5 minutes. The [rounds](#the-round) list the installations every 5 minutes, and keep the last list in memory for the status page and for [late notifications](#late-notifications). Handling a webhook never needs it.
- Everything stored about a repository or a pull request is keyed on the installation ID first.
- The `installation` and `installation_repositories` events tell PullCue when an installation or a repository has been removed, so that it can delete what it stored for them. It does so at once and asks GitHub nothing first, because GitHub can go on naming the installation for a moment. A removal whose webhook was lost is found by the [daily comparison](#what-has-gone).
- PullCue serves an installation only if its account is the app's owner, compared by ID. A private app can be installed nowhere else, but a public one can be installed by anyone. PullCue [uninstalls itself](#uninstalling-from-other-accounts) from any other account. An enterprise-owned app, which GitHub allows only on the enterprise's organisations, has all its installations served. Its owner in `GET /app` has no `type`, which is how PullCue tells.
  - **Webhooks** from any other account are answered 200 and logged as `webhook ignored`, with the account. The one exception is an `installation` event that says an installation was deleted, which is handled whatever its account, because PullCue may have served it before the app was transferred. Nothing is stored for the others, and only the `installation` event leads PullCue to [ask GitHub about it](#uninstalling-from-other-accounts). GitHub's delivery log names only the installation's ID, so PullCue can [ask for one again](#showing-that-github-reaches-pullcue) that it then ignores. The rounds leave these installations out. The account is the installation's in the `installation` events, and otherwise the repository's owner or, in an `organization` event, the organisation. A webhook that names no account is ignored too, except a ping.
  - **Features** do not see any other installation. It is not in the rule form's organisations, its repositories count as not covered, and belonging to its account keeps no link.
  - **The owner** comes from the registration read at startup, kept in memory and replaced whenever it is read again. If it could not be read at startup, it is read when it is first needed. Until that succeeds, webhooks are answered 500 and no round is made. The first round after it makes up for both. After the app is transferred to another owner, the look for installations on other accounts, which reads the registration every 5 minutes, brings the new owner in, and PullCue uninstalls itself from the old one if it is still installed there.
- For an enterprise-owned app, an optional setting restricts PullCue to named organisations. Webhooks from an installation on any other organisation are ignored.

### Uninstalling from other accounts

PullCue removes its app from an installation on an account that does not own the app, with `DELETE /app/installations/{installation_id}`, which it calls as the app. In setup mode it removes nothing.

An installation is looked at on three occasions:

- **On a timer.** At startup and every 5 minutes, PullCue reads who owns the app and lists the installations, one call for each and one more for every further 100 installations. This finds the installations made while PullCue was stopped, and those whose webhook was lost.
- **On the `installation` webhook** from another account, unless it says that the installation was deleted. No other webhook from another account leads to a call.
- **On `/github/installed`** outside setup mode, when GitHub sends back the person who installed the app. Anyone can open the page with any `installation_id`, so each copy of PullCue looks for the record of at most 60 of them a minute, and asks GitHub about at most 10. An ID that is already recorded as uninstalled leads to no call. Past a limit, the page only says that PullCue is installed. For an installation on the owner's account, or an ID GitHub does not know, the page only says that PullCue is installed.

What is removed is decided from GitHub's answers alone, never from what a webhook or a browser said:

1. The installation is read from GitHub by its ID, or comes from the list. If GitHub knows none, or names no account for it, nothing happens.
2. The app's owner is read again with `GET /app` before each removal, since the app may have been transferred. If the account is the owner's, PullCue serves the installation, and handles the webhook. If an enterprise owns the app, PullCue serves every installation. If the answer names an organisation or a person as the owner without an ID or a login, or with an enterprise's slug too, that is an error and nothing is removed.
3. The `DELETE` is sent. An answer of 404 means that it is already gone.

The call that GitHub accepts logs `GitHub App uninstalled from an account that does not own it, because PullCue serves only the account that does` as a warning, with the account and the installation, and writes the [record](#records-and-keys) that the page goes by. When several copies try at once, GitHub usually accepts one call, so one copy logs it. If GitHub's answer is lost, the app is gone from the account and there is no record.

If the installation or the owner cannot be read, the `installation` webhook is answered 500. If the `DELETE` fails, the webhook is ignored and answered 200. The timer tries again in both cases.

PullCue does not know of an app that an organisation owns and has made internal to its enterprise. GitHub allows such an app on the enterprise's other organisations, and PullCue uninstalls itself from them, because the organisation owns the app. The enterprise has to own it instead. GitHub's API does not say that an app is internal, or that two accounts are in one enterprise, so the page at `/github/installed` and the setup page say this whenever the app is installed on an account that does not own it.

### Webhook events

| Event | Used for |
|---|---|
| `pull_request` | Opened, ready for review, reviewer requested, labelled, new push, closed, merged, reopened |
| `pull_request_review` | Reviews submitted and dismissed, for reviews complete, changes requested and approval follow-ups |
| `check_run` | Check runs finishing on a PR's head commit |
| `status` | Commit statuses on a PR's head commit |
| `workflow_run` | Workflow runs finishing on a merge commit |
| `installation`, `installation_repositories` | An installation or a repository being removed |
| `organization` | A member leaving an organisation, so that their link can be dropped. Not sent for a personal account. Available with Members: read, the only organisation permission the app asks for |

### Handling a webhook

A webhook can arrive late, twice or out of order, or not at all. A redelivered one can be days old. Four rules make that harmless:

- **A webhook is a prompt, not the truth.** A `pull_request` or `pull_request_review` webhook tells PullCue which PR to look at. PullCue then reads the PR's current state in one GraphQL query and works from that. A stale payload therefore cannot post a merged PR as new.
- **Only facts that cannot go stale are taken from the payload.** These are: a team was requested as a reviewer, a check or status finished with a result on a commit, and a workflow run finished with a result. The payload of most events also gives the time of the event, which says whether a notification is [late](#late-notifications).
- **The answer says whether the webhook was handled.** PullCue answers with success only when it has finished: the PR's record is saved, and what is to be told is in the queue. If the store or the GitHub API failed, it answers with an error, and the next [round](#the-round) makes up for it.
- **Handling happens in the request.** Nothing about a webhook waits for later but the messages it leads to. GitHub waits 10 seconds for an answer. If handling takes longer, PullCue finishes anyway, up to a limit of 2 minutes, GitHub records a failure, and the next round finds nothing left to do. When PullCue is stopped, it stops accepting requests and waits up to 30 seconds for those it is handling.

The webhook path accepts only a POST of `application/json` up to 25 MB, GitHub's limit for a payload. A larger body is answered 413, before it is read if its length is declared. A request whose `X-Hub-Signature-256` is missing or is not the HMAC-SHA256 of the body under the webhook secret is answered 401 with no detail. A header that is missing, or is not `sha256=` and 64 hex digits, is refused before the body is read.

Anyone can send a body, and its signature can be checked only once all of it has arrived, so two limits apply until then:

- **Memory.** All the bodies whose signature is not yet checked share 64 MB in each copy of PullCue. The buffer of each is counted as it grows with what arrives, whatever length the request declares, so connections that send little hold little. A body there is no room for is answered 503, and the next [round](#the-round) makes up for the webhook.
- **Time.** A body has 15 seconds to arrive, or it is answered 408. GitHub gives up after 10 seconds.

A verified webhook is answered 200 when it was handled, including an event PullCue does not use, and 500 when handling failed. A verified webhook whose payload does not decode as its event is answered 400 and logged, since sending it again cannot fix it.

A request that fails before its signature is verified is no sign of a fault, since anyone can send one, and another GitHub App can name PullCue's address as its own. So each is logged at DEBUG, which PullCue leaves out unless `PULLCUE_LOG_LEVEL` asks for it. The status page and [the alerts](#alerts) tell of a webhook secret that is wrong, from GitHub's delivery log. There are two exceptions, logged as warnings: a body there is no memory for, since webhooks from GitHub are then refused too, and a signed payload that does not decode.

### API calls

PullCue calls the GitHub API in response to an event or a user's action, or on a timer: for the [rounds](#asking-github-what-changed), for [GitHub's delivery log](#showing-that-github-reaches-pullcue), to look for [installations on other accounts](#uninstalling-from-other-accounts), at the end of a [wait for labels](#the-wait-for-labels), in the [daily check for people who have left](#the-daily-check-for-people-who-have-left) and, unless alerts are off, in the [check for alerts](#what-a-check-does).

| Call | When | Permission |
|---|---|---|
| The app's own registration | At startup, for validation, for the status page and for the check for alerts. Also when the owner is first needed, if it could not be read at startup, every 5 minutes, and before each [uninstall](#uninstalling-from-other-accounts) | None beyond being the app |
| The app as anyone sees it, `GET /apps/{slug}` without authentication | Whenever the app is checked: at startup, for the status page, for the check for alerts and for the setup page, to find out whether the app is public. The status page and the setup page use an answer that it is private for 15 minutes. Not for an enterprise-owned app. See [Startup validation](#startup-validation) | None |
| The app's installations | At startup while the setup token is set, for the setup page, for the membership checks, for the [daily check for people who have left](#the-daily-check-for-people-who-have-left) and again for each person it asks about, for the status page, when someone signs in to see it and the last such list is 5 minutes old, for the check for alerts, every 5 minutes for the [rounds](#the-round), and every 5 minutes to find those on other accounts, unless an enterprise owns the app | None beyond being the app |
| One installation, and uninstalling it, `GET` and `DELETE /app/installations/{id}` | When one is found on another account. See [Uninstalling](#uninstalling-from-other-accounts). One is also read to find out whether it [has gone](#what-has-gone) | None beyond being the app |
| The number of repositories an installation covers, from one short page of its list | At startup while the setup token is set, for the setup page, and for the status page | None beyond being the installation |
| The installation that covers a repository | When a rule is saved or deleted, or a subscription is saved, for each subscription when the App Home tab is drawn, in a round before [what it finds is told](#what-a-round-does-with-a-pull-request), if the installation is on selected repositories, and once a day for each repository that [may have gone](#what-has-gone) | None beyond being the app |
| The app's webhook deliveries, and requests to redeliver one | At startup and every 15 minutes, the first page alone. See [Showing that GitHub reaches PullCue](#showing-that-github-reaches-pullcue). The status page and the check for alerts read the same page | None beyond being the app |
| A PR's current state, by GraphQL: open, draft or merged, when it was last updated, description, author, head commit, labels, requested reviewers, reviews and the review decision. For an open PR also the checks on its head commit: each one's current result and whether it is required. The first 100 checks are in the same call, and each further 100 take one more | After a `pull_request` or `pull_request_review` event, after a check fails, after a check passes that the PR's record has as failed, at the end of a wait for labels, and for each PR that a [round](#the-round) finds changed | Pull requests, Checks, Commit statuses |
| The PRs of an account that were updated since a time, from GitHub's search by GraphQL, 100 to a call: each one's repository, number, state, update time, when it closed and merged, base branch and head commit, and how many of its checks are in each state | In each [round](#the-question-to-github) | Pull requests, Checks, Commit statuses |
| A merged PR's merge commit, by REST | With the PR's state, once it has merged | Pull requests |
| The reviewers a PR requests, by REST, `GET /repos/{owner}/{repo}/pulls/{number}/requested_reviewers` | With the PR's state, when GraphQL does not say who a review request is for. See [Enterprise teams](#enterprise-teams) | Pull requests |
| The workflow runs on a commit, `GET /repos/{owner}/{repo}/actions/runs?head_sha=`, 100 to a call | In each [round](#workflow-runs-after-a-merge), for the merge commit of each PR that it finds merged | Actions |
| A repository: its ID, current name, visibility and owner | When a rule is saved or deleted, or a subscription is saved. Also an internal repository that someone cannot read, before they are taken to [have left](#when-links-are-removed) | Metadata |
| A team by its slug, with its `privacy`, which is `secret` for a secret team | When a rule is saved with a team it did not name before, and for the status page when `PULLCUE_STATUS_GITHUB_TEAM` names a team | Members |
| An account by its ID, `GET /user/{account_id}`. A 404 means that it was deleted, or that the app may not see it | When GitHub answers a question about a user with a 404, or about another account than the one PullCue asked about. See [Questions about a person](#questions-about-a-person). Also for the current name of an organisation, for the log, when the [daily check for people who have left](#the-daily-check-for-people-who-have-left) waits for it | None |
| The members of an organisation, `GET /orgs/{org}/members`, 100 to a call | Once a day, for the [daily check for people who have left](#the-daily-check-for-people-who-have-left) | Members |
| A team by its organisation's ID and its own, `GET /organizations/{org_id}/team/{team_id}` | When a rule is changed and still names the team it named before | Members |
| Organisation membership of a user, `GET /orgs/{org}/memberships/{login}`. The answer's `state` is `active` for a member and `pending` for someone invited. A 404 means no member, or no such login | Before every question about membership of a team, and after a user links, for the wrong-account warning, after a member leaves an organisation, in the [daily check for people who have left](#the-daily-check-for-people-who-have-left) for each person who is on none of the lists of members, and when someone signs in to see the status page and `PULLCUE_STATUS_GITHUB_TEAM` is `*` | Members |
| Team membership of a user, `GET /orgs/{org}/teams/{team}/memberships/{login}`. The answer's `state` is `active` for a member, a child team's members included, and `pending` for someone invited. A 404 means no member, or no such team. The answer does not name the account | When someone signs in to see the status page and `PULLCUE_STATUS_GITHUB_TEAM` names a team, and when a rule is saved with a secret team it did not name before, or one that has been renamed since, for each of the user's linked accounts until one is a member | Members |
| The owner account's type and ID, `GET /users/{owner}` without authentication | When `/setup/github` is drawn, to tell a personal account from an organisation and to check who owns the new app, until GitHub first names the account. See [The manifest flow](#the-manifest-flow) | None |
| Whether an enterprise exists, from the address of its registration form on GitHub's site, `GET <web>/enterprises/<name>/settings/apps/new`, without authentication. This is not the API | When `/setup/github/manual` is drawn for an enterprise with a name, on github.com only. See [Registering by hand](#registering-by-hand) | None |
| Turning a manifest code into the new app and its credentials, `POST /app-manifests/{code}/conversions` | Once, when GitHub sends the owner back to the setup page after creating the app | None: the one-time code is the authority |
| A user's permission on a repository | When a rule is saved or deleted, or a subscription is saved. For one internal repository of each organisation, when someone is found to be a member of no organisation with an installation. See [When links are removed](#when-links-are-removed) | Metadata |
| The repositories an installation covers, `GET /installation/repositories`, 100 to a call | For that same question, up to the first one whose `visibility` is `internal`. For the wrong-account warning on a personal account, in a [round](#the-question-to-github) that has PRs to compare, if the installation is on selected repositories, and once a day for [what has gone](#what-has-gone). The first page of 100 names with the total when `/setup/github/installed` is drawn | None beyond being the installation |
| A user by login, for the numeric ID | When links are supplied rather than made by linking | None |
| The authenticated user | Once during linking, and once when someone signs in to see the status page, with the user's own token | None |

The installation that covers a repository is `GET /repos/{owner}/{repo}/installation`, or `GET /repositories/{id}/installation` for one named by its ID. A 404 means no installation covers it: the repository does not exist, or every installation that could cover it is on selected repositories and does not select it. The second was confirmed on 2026-12-17 with a public repository of an organisation whose installation does not select it.

The repository permission check uses `GET /repos/{owner}/{repo}/collaborators/{username}/permission` with the installation token. A result of `read` or higher passes. It needs only Metadata. A user who is not a collaborator gets `read` on a public repository and `none` on a private one, so the same test serves both.

#### Enterprise teams

GitHub does not show an app a team that an enterprise owns, whose slug begins with `ent:`, when a PR requests its review. For that request the GraphQL answer has `null` in place of the reviewer and an error of type `FORBIDDEN`, and the rest of the PR is there. Seen on 2026-12-28 with an app that an enterprise owns.

- **PullCue accepts that one error,** by its type and by its path, `repository.pullRequest.reviewRequests.nodes.<n>.requestedReviewer`. An answer with any other error is a failed read, unless the error says that the PR does not exist, or is [about its checks alone](#checks-failed).
- **The teams are then read by REST,** which names an enterprise team by the same ID as the `requested_team` of the webhook and as `GET /orgs/{org}/teams/{slug}`, with which the rule form finds it. If that read fails, so does the read of the PR.
- **GitHub names no enterprise team on a review.** A review's `onBehalfOf` is empty for one, so its approval is never recorded as the team's, and [the wait for a review's teams](#the-pull-request-record) leaves such a team out. See [features.md](features.md#approval).

#### Questions about a person

GitHub's addresses name a user by login, and a login can be given up and then registered by someone else. PullCue knows a person by their account's ID, and keeps the login only as last seen. So an answer about a user counts only if it is about the account with that ID:

1. PullCue asks with the login it has. The answers about a repository and about an organisation name the account they are about. If that is the right one, the answer stands, and nothing more is asked.
2. Otherwise, or if GitHub answers 404, PullCue reads the account by its ID. If it has another login now, or the first answer was about someone else, PullCue asks once more with the login it has now. A 404 then means no, and an answer about someone else again is an error. If the first answer was a 404 and the login was right, the answer is no.
3. An account that GitHub answers 404 for by its ID cannot be asked about, so the answer is no, and PullCue logs it.

GitHub's answer about a team does not name the account. So PullCue first asks whether the account is a member of the organisation, in the same way, and asks about the team with the login that GitHub has just confirmed.

An account is read by its ID once for one operation, such as saving a form, however many repositories are checked. If GitHub answers one installation with a 404, a question asked as another installation reads it again. A new login found this way is written to the person's link before the question is answered. The read and the write do not end with the time a form has, so that if this form is too late, the next one is not. The sign-in to the status page has no link, and writes nothing.

GitHub gives each check's current result, not the one in the webhook. A failure that has since been re-run and passed is therefore not reported, however late the webhook arrives. A check run counts as failed when it concludes `FAILURE`, `TIMED_OUT` or `STARTUP_FAILURE`, and a commit status when it is `FAILURE` or `ERROR`. Whether a check is required comes from GraphQL's `isRequired` for the PR, which needs only the Checks and Commit statuses permissions, not Administration: on a protected branch it answers true for the check that protection requires and false for the others. They are read from the PR's `statusCheckRollup`, 100 at a time. A PR that does not exist, or that the installation cannot see, is not an error: the webhook about it counts as handled, and so does the PR in a round.

The queries never ask for a `Commit` object: not the PR's `mergeCommit`, not its `commits`, and not the rollup's `commit`. On a private repository GitHub refuses those to an app without the Contents permission, and the whole query fails. That is why the merge commit comes from `GET /repos/{owner}/{repo}/pulls/{number}`, whose `merge_commit_sha` needs only Pull requests, and why paging the checks compares `headRefOid` to see that the head has not moved.

### Connections that die

When the network drops an HTTP/2 connection without closing it, a call on it runs out of time, but the connection stays open, and every later call would hang on it too. So a connection to GitHub, to Slack's Web API or to Firestore on which nothing has arrived for 15 seconds is sent a ping, and is closed if no answer comes in another 15 (both proposed). The calls waiting on it then fail, as after any lost connection, and the next call opens a new one. A dead connection is therefore in the way for about half a minute at most. The call that opens [Slack's websocket](#connection) has a new HTTP connection each time instead, because a server may answer pings and still not answer the call.

### Personal accounts

An installation on a personal account differs in three ways:

- GitHub does not apply organisation permissions, so the team and membership calls are never made and the `organization` event never arrives.
- The wrong-account warning uses the repository permission check instead of the membership check. It passes if the user can read any repository in the installation.
- Nothing tells PullCue that a collaborator was removed, so that does not remove a link.

## The chat platform

Slack is the only chat platform PullCue supports. The code that sends notifications does not call Slack directly, though. It asks a chat platform for a small set of operations, and the Slack code provides them. That keeps another platform possible later, as [design.md](design.md#other-chat-platforms) says. The packages involved are in [layout.md](layout.md#the-chat-platform).

### What PullCue asks of it

| Operation | Used for |
|---|---|
| Send a DM to a user | Personal notifications, the subscription offer, the linking confirmation, and [alerts](#alerts) that go to a user |
| Post in a channel | A PR's original message, the `message` mode, and [alerts](#alerts) |
| Reply to a message, optionally also in its channel | The `thread` and `thread_channel` modes |
| Edit a message | A checks-failed DM when more checks fail, a subscription offer once it is answered, a channel post when its PR's state changes, and an alert once its problem is over |
| Add a reaction to a message | The `emoji` mode |
| Give a user's display name | A channel post that names its author |
| Give a user's handle, which is the platform's own name for the account | The linking confirmation page |
| Say whether the bot can post in a channel | Listing, adding and changing rules, and the channel that [alerts](#alerts) are posted to |
| Join a channel | The channel that [alerts](#alerts) are posted to. On a platform where a bot needs no membership, there is nothing to do |

How Slack does each of these is in [Methods and events](#methods-and-events).

### What the platform owns

- **Users, channels and message references are the platform's values.** A user is a tenant ID and a user ID. A channel is an ID. A message reference is whatever the platform needs to find a message again. PullCue stores and compares them and never looks inside.
- **Messages carry no markup.** PullCue builds a message as lines of text, code, links, mentions and small pictures. The platform turns it into its own format.
- **Buttons.** A message can carry buttons, each with an ID, a label and a value, and one may be the primary one. The platform reports a press with the user, the button and the message it is in. Editing a message without buttons removes them.
- **The platform says whether a failure can be retried.** A deleted channel or a message the platform refuses cannot. An outage can. What becomes of a notification depends on the difference: see [When a message is not taken](#when-a-message-is-not-taken).

### What is outside it

- **Configuration.** The `/pullcue` command, the rule forms and the App Home tab are Slack's own screens and are written for Slack. They call the same operations that anything else would: link an account, change a subscription, and add, change or delete a rule. Another platform would have its own screens over those operations.
- **Who the user is.** Slack names the user on every command, button press and form. Linking and rule editing rest on that.
- **Registration, installation and credentials.** The manifest, the install models and the tokens below are Slack's. Another platform would have its own, with its own half on the setup page.
- **One platform per deployment.** Nothing in the store says which platform a user or a channel belongs to.

### What another platform might need

Neither of these needs anything new.

- **Records of its own.** The Slack code stores nothing. A platform that has to remember something, for example before it can send a user a DM, keeps it in the same store as everything else.
- **An inbound route.** Slack needs none, because commands arrive on the websocket. A platform that sends commands by HTTP gets another path on the server that already receives GitHub's webhooks. That path would have to be reachable from the platform, as the webhook path is from GitHub.

## Slack

### Connection

PullCue opens one Socket Mode websocket with the app-level token, and reconnects when Slack closes it or it goes silent. Slash commands, button presses, submitted forms, requests for a menu's options and App Home events all arrive on it. PullCue's answer to each goes back on the same connection, in its acknowledgement.

- **What is acknowledged when.** Slack waits 3 seconds for an acknowledgement. That of a slash command or a submitted form carries PullCue's answer: an ephemeral reply or nothing for a command, and for a form nothing, the fields at fault, or a view to replace it. That of a menu that PullCue fills carries the menu's options. The handler gives the answer when it has it, and goes on working. It does not wait for GitHub first. A form whose save asks GitHub is answered at once with a waiting view, as [Rule forms](#rule-forms) describes. Everything else, a button press, `app_home_opened` and `user_change`, is acknowledged as soon as it arrives and handled afterwards.
- **Each request is handled on its own**, so a slow one does not hold up the next.
- **A request that cannot be read** is acknowledged with nothing and logged, so that Slack does not send it again. Its content is not logged, because it can hold a trigger or a response URL.
- **No step waits for ever.** Asking Slack for a websocket may take 15 seconds, each time on a new HTTP connection, so that a dead one is not used again. Opening the websocket may take 45 seconds. PullCue does not wait for Slack's `hello`. Slack pings an open websocket, and PullCue replaces one that has had no ping for more than 30 seconds. It looks every 30 seconds, so that takes up to a minute. The last two limits are the Slack library's own.
- **If Slack cannot be reached**, PullCue logs a warning and keeps trying, and goes on receiving webhooks meanwhile. The wait between tries starts at a tenth of a second and doubles each time, up to 5 minutes. If Slack refuses the app-level token when the socket connects, PullCue exits with an error. A token refused at startup is caught earlier, by [startup validation](#startup-validation).

### Slash commands

There is one slash command, `/pullcue`. The first word of its text chooses the action. Case does not matter, and any words after the first are ignored:

| Text | Action |
|---|---|
| `connect` | Starts linking. See [The flow](#the-flow) |
| `disconnect` | Removes the user's links |
| `list` | Opens the rule list for the channel |
| `add` | Opens the form for a new rule in the channel |
| Nothing, `help` or any other word | Opens [the help](#the-help), a popup with buttons for what the four do |

- The command's payload names the user and the channel it was run in. It also carries a trigger, which is what lets PullCue open a form.
- No action takes arguments, so nothing a user types in a command has to be parsed.
- The command works in any channel, whether or not the bot is a member. `list` and `add` ask whether it is, as [Rule forms](#rule-forms) describes.
- Replies are ephemeral: only the user who ran the command sees them.
- A group direct message counts as a direct message, as a one-to-one one does. Slack names one `mpdm-` followed by its members.

### The help

`/pullcue` on its own opens a modal, the popup. It has one line on what PullCue does, and then two parts, one above the other, with a divider above each. The user's account comes first if they have no link, and the channel comes first otherwise:

| Part | Shows | Buttons |
|---|---|---|
| This channel | How many rules post there, and the first three repositories they name | List notifications, and Add a notification unless the channel has as many rules as it can |
| Your GitHub account | The linked accounts | Connect GitHub for a user with no link, or Disconnect, which asks to confirm |

- **It opens as a loading view,** before anything is read, and the command is answered then. PullCue reads the user's links and the channel's rules from the store, asks Slack whether it is in the channel, and replaces the view with the popup. GitHub is not asked.
- **List notifications and Add a notification replace the popup** with the rule list or the rule form, which are then as the command opens them. Add a notification from a user with no link puts a view on top that says to link first, so that closing it leads back to Connect GitHub. The popup beneath is drawn again, with a fresh link.
- **In a direct message, and in a channel PullCue is not in,** the channel's part says how to get to the rules and has no buttons.
- **Connect GitHub is a link,** the same as the one on the App Home tab. The popup is not drawn again when the user has linked, but its other buttons then work.
- **If the popup cannot be opened,** as when Slack's trigger has run out, the command is answered with the four commands as text.

### Rule forms

The rule list and the rule form are Slack modals built from Block Kit. What they look like to a user is in [features.md](features.md#editing-channel-notifications).

| View | Opened by | Holds |
|---|---|---|
| The list | `/pullcue list`, or List rules in [the help](#the-help) | One entry per rule that posts to the channel: a section for what it matches, with an overflow menu holding Edit and Delete, and a section of fields for what PullCue does when a pull request needs a review, is approved, needs another review, is merged and is closed. The fields are in pairs, a name and what is done, because Slack lays them out in two columns. The repositories and team link to their pages on GitHub, or on the GitHub Enterprise Server that `PULLCUE_GITHUB_HOST` names. An Add button, and a green Close button |
| The form | `/pullcue add`, Add a notification in the help, or Add or Edit in the list | A select of the organisations PullCue is installed on. A text input for the repositories, the team and, under the header Labels, each label field. Under Ping, a row with a select of people, and one with a select of user groups if the workspace has any. Under Actions, a row for the card and one for each follow-up. A row is a section with a name, what it means and a select at its right. For Edit, the rule's current values |
| The delete view | Delete in the list | The rule, as the list shows it, and a Delete button that confirms |

- **A trigger opens a view.** Slack sends one with a command or a button press. It lasts 3 seconds and works once. PullCue therefore opens the view at once, and gives up 2.5 seconds after the request arrived, so that a command can still be answered with an error. Before it, it reads the store and, for `/pullcue list` and `/pullcue add`, asks Slack whether the bot is in the channel, which is one call given at most a second.
- **The form opens as a loading view.** The organisation select needs the app's installations, which GitHub lists. So `/pullcue add`, Add and Edit open a view that says "Loading form…". The command is answered then. PullCue lists the installations, with a limit of 22 seconds, and replaces the view with the form, with a view that says PullCue is installed nowhere yet, or with one that says GitHub could not be reached. If the user has closed the loading view, nothing more is done.
- **From the list, the form and the delete view go on top.** PullCue pushes them onto the list. Slack allows three views in a stack, and PullCue uses two.
- **A view carries its own state.** Slack returns a view's private metadata with every button press and submission. PullCue puts the channel there. The form and the delete view also have the list view's ID, and for an edit or a delete the rule's number and the version that was read. Nothing is held in memory, so any replica can handle any step.
- **A submission is answered at once with a waiting view,** which takes the form's place and says in its title "Saving notification…", or "Deleting notification…" for a delete view. PullCue then checks and saves the rule, as [Channel rules](#channel-rules) describes, and draws the result into the same view with `views.update`, which needs no trigger. The waiting view's smaller text says what to do if nothing changes after a minute, which happens if PullCue is killed meanwhile or cannot draw the result.
- **The result is drawn by an external ID, never by the view's own ID.** Each waiting view is given a new external ID. The view's own ID is also the form's, and Slack takes an update sent straight after the answer before the answer itself, so the waiting view would then cover the result and stay. Slack does not know the external ID until it has taken the answer, which was seen to be within half a second. Until then it says `not_found`, and PullCue tries again, after 0.1 seconds at first and at most 0.4 seconds later, for 2 seconds in all. A view that the user has closed gives `not_found` as well.
- **The selects in sections.** An input block puts its label above its select, and a section puts its text beside it, which keeps the rows short. Slack sends a `block_actions` payload each time something is chosen in a section's select, which PullCue acknowledges and ignores, because the submission has the value of every select. Slack allows a text input only in an input block, so what is typed is not in a row, and nor is the organisation, which goes with it.
- **The green Close button** of the list, and of the view that says a rule was saved or deleted, is the view's submit button, because that is the only one Slack draws in green. PullCue answers its submission with `response_action: clear`, which closes every view. With a submit button, Slack also draws a white Close on the view after a save or a delete, whether PullCue asks for one or not, so PullCue labels it "Back to the list".
- **An edit is saved with the version that was read.** If the rule has been changed or deleted since the form was opened, the Put reports a conflict, and the user is told so.
- **A refused form comes back,** drawn from the values that were submitted, with the message of each field under it, and the labels of those fields at the top. Errors are alert blocks of the level `error`, which is the only red that `views.update` can draw: Slack marks a field itself as wrong only in the answer to the submission, which PullCue has used up by then. An alert block holds 200 characters, so a longer message takes several, up to 5. The organisations are those the submitted select held, so GitHub is not asked for them again. A refusal about the rule as a whole, such as a channel the bot cannot post in, is at the top. So is running out of time, or any other failure. If saving the same form again cannot succeed, because the user is not linked, the rule was changed, or the channel is at its limit, a view with the reason takes the form's place.
- **After a save, the user sees the rule or the list.** For a form that was pushed, PullCue redraws the list beneath it, and the waiting view becomes one that shows the saved rule. A form opened by `/pullcue add` or from the help has no list beneath it, so the waiting view becomes the list. The user closes the result, because Slack lets an app close a view only in the answer to a submission. Its green Close button closes the list beneath it too, and its white one goes back to the list. A view that says why a rule was not saved or deleted has only the white one.
- **Drawing a result has 6 seconds of its own,** apart from the time of the checks: 2 for reading and redrawing the list, or for the name of the user group in a form that comes back, 2 for the view and 2 for a direct message. With the 22 seconds of the checks, a handler ends within the 30 it has.
- **If the result cannot be drawn,** most often because the user closed the view, PullCue gives up: after those 2 seconds for `not_found`, and at once for any other error. What was saved stays saved. Someone whose rule was not saved or deleted gets a direct message that says so, why, and how to open the form again. It is sent once and not through the [queue](#the-queue), because it is of no use an hour later.
- **A lost acknowledgement.** If Slack does not get the answer, it shows an error on the form, which stays open, while the first save goes on. A second press of Save can then add the rule twice.
- **Delete asks to confirm in a view of its own.** An overflow menu cannot confirm one option and not the other, so Delete pushes a view that shows the rule. Its submission is the confirmation: PullCue checks the user's access, deletes the rule and redraws the list beneath. The view then says that the rule was deleted, or why it was not. Delete in the menu holds the version of the rule the list showed, so a rule changed since then is not deleted: the menu redraws the list saying so instead of asking, and the delete view, which holds the same version, refuses.
- **A full channel.** A channel can have 5 rules. The list of one that has as many or more says so in place of the Add button, and `/pullcue add` answers with the same text. Add in a list drawn before the last rule was added redraws the list.
- **A rule that has gone.** Edit or Delete on a rule that has been deleted since the list was drawn redraws the list, saying so.
- **Access is checked on Add, Edit and Delete, not on listing.**
- **A user with no link** can open the list. `/pullcue add` answers that they must run `/pullcue connect` first, and Add, Edit and Delete in the list push a view that says the same. A form or delete view submitted after the link was removed is replaced by a view that says it.
- **Direct messages.** In a direct message or a group direct message, `list` and `add` open nothing and answer that the command must be run in a channel.
- **A channel the bot is not in.** PullCue asks with `conversations.info`, as [Sending messages](#sending-messages) describes, in four places:
  - `/pullcue list`, before reading the rules. In a channel the bot is not in, the answer is an ephemeral reply that says so and how to invite it, and no list opens.
  - `/pullcue add`, after reading the user's links. The same reply, and no form opens.
  - Saving a rule. The service asks at the same time as it checks the repositories on GitHub, and a channel the bot is not in refuses the rule as a whole. This covers a list or form opened before the bot was removed, and any other caller of the service.
  - The help, `/pullcue` on its own. Its part for the channel then says so and how to invite the bot.

  Nothing else asks: Add, Edit and Delete in an open list push their views, the help's buttons open the list and the form, the list is redrawn, and a delete goes ahead, all without asking.
- **The organisation select.** Its options are the accounts of the app's installations, organisations and personal accounts, sorted by name. It is a static select, so it holds at most 100: past that, it lists the first 100 and its hint says so. The organisation of the rule being edited is always listed, first if it would otherwise be left out, as when PullCue has been removed from it. With one installation, the select starts on it. With none, or if GitHub cannot list the installations, the loading view becomes one that says so in place of the form, and a failure is logged.
- **Names in the organisation.** The form's repositories and team are names in the chosen organisation, which the service puts in front of them. A name written `org/name` is accepted when `org` is the chosen one, and refused otherwise. Edit fills the form from the stored full names, writing them without the rule's organisation, which is its first repository's owner.
- **The ping is a `multi_users_select` and a `multi_external_select`,** each limited to one choice. A plain select in a section cannot be cleared, and the ping can be left empty. Slack fills the first with the workspace's people. Block Kit has no select that lists user groups, so PullCue fills the second. Each submits a list with the ID of the one chosen, or an empty list, and Edit fills them with what is stored. A rule holds a person or a group, and the service refuses both.
- **The options of the user groups' menu.** Slack asks for them with a `block_suggestion`, when the menu is opened and at each character typed, and waits 3 seconds. PullCue answers from [the list it keeps](#sending-messages), and gives up after 2 seconds with no options. The options are the enabled groups whose handle or name contains what was typed, whatever the case: those whose handle starts with it first, then by handle. Each has the handle as its text and the name as its description. Slack takes at most 100, with 75 characters in each text and description. A request is logged at Debug, without what was typed.
- **When the form has the user groups' menu.** PullCue lists the groups while it lists the organisations, for at most 2 seconds. The menu is always in the form of a rule that already pings a group. In any other it is there if there is an enabled group or if Slack did not say, and left out if there is none, if the plan has none and if the Slack App lacks the scope. A form that is refused comes back with the menu if it had it. Slack is asked again then only if the form is drawn again with a group chosen, for its handle. A group that Slack has disabled is shown with "(disabled)" after its handle, and one whose handle is not known as "The current user group".
- **The list's length.** Each rule takes three blocks of the 100 a view may hold, a divider and two sections, so the list shows the first 30 rules and says how many there are. A rule's repositories are cut at 1,200 characters and its labels of each kind at 500, between names, so that the section stays within Slack's 3,000. The names are escaped, since users wrote them.
- **The manifest turns on interactivity.** Under Socket Mode that needs no request URL, and the view methods need no extra scope.

### App Home tab

What a user does there, with the subscription form and the offer's buttons, is in [features.md](features.md#subscribing).

- **It is drawn when it is opened.** On `app_home_opened` for the Home tab, PullCue reads the user's links and, for each linked account at the same time, what that account has chosen: its [person record](#records-and-keys) and one List of its repositories. It then publishes the tab with `views.publish`. Opening the Messages tab needs nothing.
- **A user with no link** sees what PullCue does and a "Connect GitHub" button. The button is a link that already holds a fresh signed state, as `/pullcue connect` would give, so each opening of the tab makes a new one. Pressing it opens the link in the browser. Slack still reports the press, and PullCue acknowledges it and does nothing more.
- **A linked user** sees their GitHub accounts and a Disconnect button behind Slack's confirmation dialog. Below them is a section for each account: a divider, then a `layout` block whose visible label is "Subscribed repositories", or "Subscribed repositories of @login" when more than one account is linked, holding a line about the list, or with no subscriptions a line that says no DMs are sent until they subscribe, and that PullCue offers a subscription the first time it sees one of their PRs. Beside that line is the "Edit my defaults" button. Then each repository in the `on` state, sorted by name without regard to case, is a `layout` block of its own with an outer border: a first row of two sections, the name linked to GitHub, narrow, beside the settings, wide, and a second row with an `actions` block of Edit, "Use my defaults" if a box is set for it on Slack, and Unsubscribe, aligned to the end. Last is a "Subscribe to a repository" button. Records in the `offered` and `ignored` states are not shown. The boxes shown are Slack's, worked out as [People's settings](#peoples-settings) describes.
- **The tab's size.** A view holds at most 100 blocks. Slack's documentation says that the blocks inside a layout count towards that, but Slack counts only the blocks at the top: publishing a tab of 100 layouts of 15 blocks each is accepted, and one of 101 blocks is refused. So each repository takes one block, and one account's 50 subscriptions fit. Two accounts' may not, so the tab draws as many as there is room for, in the order of the accounts: 100 less the two blocks at the top, the [legal line](#the-legal-line) at the end and four for each account, which are its divider, its heading, its button to subscribe and a line for what was left out. That is 89 for two accounts. The line says how many of the account's are not shown, and that "Subscribe to a repository" opens the settings of one that is typed. If none of them is shown, the line takes the place of the one under the heading. A live test checks Slack's count, so a change on its side shows there.
- **A repository that has gone.** While drawing the tab, PullCue asks GitHub for the installation that covers each subscribed repository, by its ID, with `GET /repositories/{id}/installation`, all at the same time and for at most 2 seconds together. A 404 shows the repository as not available, with a line that says so in place of its settings and only the Unsubscribe button, since saving its form would be refused. An error, or no answer within the 2 seconds, shows it as usual, so that the tab never says something that is not known, and the failure is logged as a warning. This is one call per subscription of each account, made as the app, with no installation token. Listing each installation's repositories instead would take one call per 100 repositories of every installation, which is more for any but the smallest organisations.
- **The buttons carry the account and the repository.** The value of Edit, "Use my defaults" and Unsubscribe is `<github_user_id>/<repository_id>`, and that of "Edit my defaults" and "Subscribe to a repository" is the GitHub user ID, so nothing is kept in memory between drawing the tab and a press. PullCue checks that the account is linked to the user who pressed. If it is not, or the repository is no longer subscribed, or the value is the repository ID alone, as it was on a tab drawn by an earlier release, the tab is published again instead.
- **Disconnect** removes the links as `/pullcue disconnect` does, and publishes the tab again, now offering to connect.
- **Unsubscribe asks to confirm in Slack's confirmation dialog**, on the button, which names the repository. Slack sends the press only once the user confirms, so PullCue then sets the record to `ignored`, so the repository is not offered again, and publishes the tab again. Nothing is checked first, so a repository that has gone can still be unsubscribed from.
- **Use my defaults** removes Slack's boxes from the repository's record, so that each follows the person's default again, leaves the filters and any other delivery's boxes, and publishes the tab again. Nothing is asked of GitHub. A repository that is no longer subscribed is not changed, also one unsubscribed from a moment before, and the tab is published again all the same.
- **A press of an element the tab no longer has**, such as the menu each repository had on a tab drawn by an earlier release, is acknowledged and does nothing. Opening the tab draws it afresh.
- **Changes are written with a version.** PullCue reads the record and writes it with the version it read, and on a conflict reads it again and applies the change again, up to five tries in all. Whatever the state was, the last decision wins.
- **The tab is not redrawn for changes made elsewhere**, such as a link confirmed in the browser or an offer answered in a DM. It is current the next time the user opens it.
- **Nothing in it is logged** but the element's action ID. The view is never logged, since it can hold a signed link.

The subscription form:

- **It is a modal** opened with `views.open`, with the trigger of the press that asked for it: Edit or "Subscribe to a repository". It holds a text input for the repository when it is new, which becomes plain text once the subscription exists, a checkbox for each event, whose description says "Set for this repository" if it is set there or "New" if the person's defaults do not hold it, a text input for each label field, the choice of checks and a multi-line input of checks to ignore while the checks box is ticked, and a multi-line input of workflows to ignore while the workflow box is.
- **Its private metadata** holds the GitHub user ID of the account it is for, the repository ID when it edits a subscription, what each box was when the form was opened, and whether it is the form that replaced a new one for a repository already subscribed, so that a redraw keeps the line that says so. Nothing is held in memory. The account is checked against the user's links each time the form comes back.
- **The boxes redraw the form.** A modal cannot hide a field by itself. The input block of the checkboxes has `dispatch_action` set, so ticking or clearing a box sends a `block_actions` payload, which an element in an input block otherwise does not. It is acknowledged at once, like any block action, and logged in the same one line. The payload carries the view's ID, its private metadata and its state: the values of its inputs as they are now. PullCue then calls `views.update` with the form built again: the repository, title and buttons as before, the boxes as ticked, and only the fields that now belong. Slack keeps what was entered in an input that is still in the view when the new view has the same `block_id` and `action_id` for it, and every input's IDs are fixed, so nothing typed in a field that stays is lost. Each field still shown also starts from the value in the payload, in case Slack does not keep it. A field shown again starts from the stored value, read from the store, or the default for a new one. No `hash` is passed: a second tick made before the first redraw landed would carry the old hash and be refused, leaving the form out of step with its boxes. Without it, the last update wins.
- **Saving names only what changed.** A box is named only if it is not what the metadata says it was when the form was opened. So a box that follows the person's default goes on following it, and one changed elsewhere in the meantime is kept. A filter is named only if its field was in the submitted form, so a field that was hidden keeps its stored value, or for a typed repository the default: clearing "Checks fail" and saving keeps the ignored checks and the choice of checks.
- **Saving goes as for a rule:** the submission is answered with a waiting view, the checks have 22 seconds, and the result is drawn into that view. For a repository that is typed, PullCue finds the installation that covers it, reads its ID and current name, and runs the [repository permission check](#api-calls) for the form's account. These are the calls a rule makes for each repository. A repository that is fixed, from Edit, is checked the same way by its ID. A repository that does not exist, that no installation covers or that the account cannot read is refused with one message, "PullCue can't find <owner/repo>, or your GitHub account can't read it." Text that is not `owner/name`, not being linked, the limit and running out of time are refusals too. A refused form comes back with what was typed and the message under the repository, or, when the repository is fixed and has no input, under the events. Running out of time, and any other failure, is said at the top of the form. The boxes are compared, when it is submitted again, with what they were when it was first opened. Without a link there is no form to draw, and a view gives the reason. Saving writes the repository's current name, so a renamed repository shows its new name.
- **A repository already subscribed** is not refused. The form is replaced by that subscription's form, with its settings and a line at the top that says so, and nothing is saved.
- **Labels** are read as in the rule form, separated by commas. Ignored names are one per line. Both are trimmed, with blanks left out and repeats, compared without regard to case, kept once.
- **The limit of 50.** Subscribing counts the account's other repositories in the `on` state, from the same List the tab uses, and refuses when there are 50. Changing a subscription the user has is not subscribing, so it is never refused for the limit. There is no lock, so two subscriptions saved at the same moment can make 51. That is harmless.
- **After a save**, the view says what was saved, and then the App Home tab is published again. If publishing fails, the failure is logged. Cancel changes nothing. Someone who closed the waiting view gets a direct message if the subscription was not saved, as for a rule.

The form of an account's defaults:

- **It is a modal** too, opened by "Edit my defaults", with the same checkboxes, ticked as Slack's defaults in the [person record](#records-and-keys) are. A box the record does not hold is off and described as "New". Its private metadata holds the GitHub user ID, what each box was, and which were new. Ticking a box does not redraw it.
- **Saving names only the boxes that changed**, and the new ones as they are, changed or not. So a default changed elsewhere in the meantime is kept, except one that was new, and a box that was new is stored and is not new any more. A box that the form did not have, because it was opened before an upgrade, is not stored. No repository's record is written: what a repository that follows the defaults gets is worked out each time, as [People's settings](#peoples-settings) describes.
- **The account is checked** against the user's links when the form comes back. If it is not theirs any more, the form says so and stays open. Saving asks GitHub nothing, so the submission is answered when it is done, within 2.8 seconds, and the form closes. The App Home tab is published again after that.

The offer's buttons:

- **Each button's value** is `<github_user_id>/<repository_id>`, naming the account that wrote the PR. PullCue checks that the account is linked to the user who pressed, and refuses the press if it is not. A press on an offer sent by an earlier release, whose value is the repository ID alone, does nothing.
- **Subscribe** checks the repository as the form does, by its ID, and sets the record to `on`, unless the account is at the limit. A record that was not on already starts with no box set, so that each follows the person's default, and with the default filters, and one that was keeps its own. **Ignore repository** sets it to `ignored`, checking nothing. Either way PullCue then edits the offer with `chat.update` to show the result, as a card with no icon and no buttons: "Subscribed to <owner/repo>" or "Repository <owner/repo> ignored", with a line that links to the App Home tab, as [Sending messages](#sending-messages) describes. The App Home tab is not published again.
- **A refused Subscribe**, at the limit or because the repository can no longer be read, edits the offer to show the refusal below its question, and keeps its icon and buttons, so that the user can press it again once they have dealt with it. The offer words each refusal for that place, starting "However", rather than using the form's message: the limit's links to the App Home tab, and every refusal about the repository but running out of time is one message. An empty line in the card's body puts space between the question and the refusal.
- **A failure**, of GitHub, the store or Slack, is logged and changes nothing the user sees. The press can be made again.
- **A press of a button offers no longer have**, Customize… on an offer sent by an earlier release, is acknowledged and does nothing, like any action PullCue does not know.
- **A press on an offer already answered**, on the App Home tab or with another button, is applied all the same. The last decision wins.

### Methods and events

| Method | Used for |
|---|---|
| `auth.test` | Working out the install model at startup, for the status page and for the [check for alerts](#what-a-check-does), with the bot token. Its `X-OAuth-Scopes` header, which Slack does not document, lists the bot token's scopes, which are compared with what this release needs. Called with the app-level token, it names only the token's app, in `app_id`, which is compared with the bot's |
| `bots.info` | Reading the app's own ID in the same three places, for links to its App Home tab and to compare the two tokens' Slack Apps. See [Sending messages](#sending-messages) |
| `apps.connections.open` | Checking the app-level token at startup, before the socket starts. The connection it offers is not used. The socket calls it again each time it connects |
| `apps.manifest.create` | Creating the Slack App from the setup page, with a configuration token. See [Creating the Slack App](#creating-the-slack-app) |
| `apps.icon.set` | Giving that Slack App PullCue's icon, with the same token |
| `oauth.v2.access` | Exchanging the code from installing that Slack App for its bot token |
| `auth.teams.list` | Listing the workspaces of an org-level install, for the status page, the check for alerts and, if a rule pings a user group, the [daily check](#the-daily-check-for-people-who-have-left) |
| `chat.postMessage` | DMs, channel posts, thread replies, alerts and the note of a changed rule. `reply_broadcast` gives the `thread_channel` mode |
| `chat.update` | Editing a checks-failed DM when more checks fail, a subscription offer once it is answered, a channel post when its PR's state changes, and an alert once its problem is over |
| `conversations.info` | Whether the bot is a member of a channel: for `/pullcue` on its own, `/pullcue list`, `/pullcue add` and saving a rule, and, for the channel that alerts are posted to, before the first alert and on the status page |
| `conversations.join` | Joining the public channel that [alerts](#alerts) are posted to, if the bot is not in it |
| `reactions.add` | The `emoji` mode |
| `usergroups.list` | The workspace's user groups, the disabled ones too, for the rule form and the [daily check](#the-daily-check-for-people-who-have-left) |
| `views.publish` | The App Home tab |
| `views.open`, `views.push`, `views.update` | [The help](#the-help), the rule list and the rule form. See [Rule forms](#rule-forms) |
| `views.open` | Also the subscription form and the form of an account's defaults, from the App Home tab. See [App Home tab](#app-home-tab) |
| `users.info` | A user's user name, for the linking confirmation page, and their display name, for a channel post that names its author. Whether a user has been deactivated, for the [daily check for people who have left](#the-daily-check-for-people-who-have-left). Both the user name and that, for the user that [alerts](#alerts) go to, on the status page. The user name alone, for the log line at startup that says where alerts go |

| Event | Used for |
|---|---|
| `app_home_opened` | Drawing the App Home tab |
| `user_change` | Noticing that a user was deactivated. Slack sends it for every change to anyone's profile. PullCue acknowledges any other change and does nothing more, and its log leaves the person out. See [When links are removed](#when-links-are-removed) |

| Interaction | Used for |
|---|---|
| Slash command | See [Slash commands](#slash-commands) |
| `block_actions` | A button or menu in the rule list, the help, the App Home tab or a subscription offer, or a box in the subscription form. A choice in a section of the rule form sends one too, which is ignored |
| `view_submission` | A submitted rule form, subscription form or form of an account's defaults, a confirmed delete, or the green Close button of the rule list and of what follows a save or a delete |

### Sending messages

- **Markup.** A message is sent as the `text` of `chat.postMessage`, in Slack's markup. `&`, `<` and `>` in text are escaped. Bold text is `*text*`, and code is in backticks. A link is `<url|text>`, a user mention `<@U…>`, a user group mention `<!subteam^S…>` and a channel mention `<#C…>`. Links and media are not unfurled. Text in blocks is sent with `verbatim` set. Without it, Slack also reads names in a block's text, so a PR whose title or description says `@channel` could notify everyone in the channel. With it, a web address in a description is not made a link.
- **Cards.** A message with a card, as every DM has, is also sent as blocks: one `container` block whose title, subtitle and icon are the card's, holding a `section` with the card's body, which may be several lines, then the card's quotation, if it has one, then a `divider` and a `context` block with the message's other lines, if it has any. The `text` holds all of it, for notifications and screen readers. The title is sent as rich text, which keeps its link, and the subtitle as plain text. Slack allows 150 characters in a title and subtitle, and a title longer than that is sent as plain text, without its link, and cut. A section holds 3,000 characters: the line of a body that does not fit loses its links and then its end, and any lines after it are left out. A checks failed DM keeps its list of checks short enough that this does not happen. A context text holds 3,000 characters and a block 10 texts, so the lines are packed into texts and any past the tenth are left out. The icons are pictures on `https://pullcue.dev/assets/`, which Slack fetches. An edit sends the blocks again, and an edit to a message that has none clears them.
- **A quotation,** which is what a reviewer wrote, is a `rich_text` block with one `rich_text_quote`, which holds one `text` element. Slack shows such an element as it is. In a section it would format any asterisks and backticks left in the text. In the message's `text`, each of its lines begins with `>`, and is escaped as all text is. The text is GitHub's `bodyText` for the review, read with the PR's state in the same query. Slack took such a block in a container on 2026-12-26, and kept markup for mentions and links in it as plain text.
- **The line above a card.** A channel post has a line of text above its card, sent as a `rich_text` block before the `container`. When a reply is also sent to the channel, Slack names the thread by the first message's text, and it does not look inside a container: without the line, the reply says only "replied to a thread". In the message's `text` the line takes the place of the card's title, which says the same.
- **The line that pings** is a `section` of its own between that line and the card, outside the container. It is not rich text, because Slack refuses a whole message with `invalid_blocks` if its rich text mentions a user group Slack cannot find, so a group that had gone would stop a rule's posts. In a section, Slack took such a mention when that was tried on 2026-12-19.
- **A flat card,** as a channel post in the Medium Flat style has, is not a `container`. It is one `section`, with the emoji for the card's icon, the PR's number and title, and the body with `>` before each line, then a `context` block with the message's lines, the one that pings included. Slack leaves a gap between blocks, so there are only two. The time since the PR was ready for review is Slack's date markup with `{ago}`, such as `<!date^1798479230^{ago}|28 Dec 2026 17:33 UTC>`, whose last part is shown where Slack cannot show the first.
- **A card that starts closed**, as a channel post's small one does, sets `is_collapsible` and `default_collapsed` on the container. Slack does not allow a container inside another, so a part of a card cannot be closed on its own.
- **Long sections.** Slack itself folds a long `section` text behind "Show more", unless `expand` is set. PullCue sets it on a message with no card, such as an alert, and not inside a card.
- **Small print.** A message can end with small print, as an alert does. It is a `context` block after the rest, and the lines above it, with no card, are a `section`. Slack looks for nothing in their text, so a web address is sent as a link, and a host name stays text.
- **Pictures in a line.** The context block holds a line's small pictures, an author's avatar or an icon, as `image` elements between its texts. Its limit of 10 counts both. A small message, as every follow-up is, has no card and is sent as a `context` block alone. One that says another review is required begins with the mention of whoever the rule pings. Slack accepted a context block in a container with a picture it could not fetch, from a host that answered 404 and from one that does not exist, when that was tried on 2026-12-18. That matters for a GitHub Enterprise Server that shows avatars only to people who are signed in.
- **Buttons.** A message with buttons, such as a subscription offer, is also sent with an `actions` block holding them, after the rest, with the primary one styled `primary`. Each button's value names what it acts on. An edit of a message without buttons sends no `actions` block, which removes them.
- **Links to the App Home tab.** A message that links to the user's settings page, such as an answered subscription offer, links to Slack's deep link for the app's Home tab: `slack://app?team=<team ID>&id=<app ID>&tab=home`, with the workspace's team ID from `auth.test` and the app's ID from `bots.info`. In the markup it is `<slack://app?…|App Home>`, as any link. Slack's documentation describes the link and says it opens the app's Home tab in Slack's desktop and mobile apps. It does not say whether a `slack://` link works in a message, or which workspace to name for an org-level install. An org-level install has no single workspace, whatever team `auth.test` names, so it sends the words as text. When the app's ID is not known, so does any install.
- **Links to a user's profile.** A channel post names its author's Slack user without a mention, which would notify them. The name is a link to `slack://user?team=<team ID>&id=<user ID>`, or text for an org-level install, as for the App Home tab.
- **References.** A DM is posted to the user's ID. Slack answers with the DM conversation's ID, and the message reference holds that, so the DM can be edited later. A reply uses the reference's timestamp as its thread.
- **Reactions.** `already_reacted` counts as success.
- **A request Slack refuses is not made again.** When Slack answers with an error code, the message is dropped and logged, whatever the code, including one PullCue does not know. Sending the same request again would get the same answer. The exceptions are a short list of codes after which it could succeed:
  - Slack's own faults and limits: `service_unavailable`, `update_failed`, `request_timeout`, `ratelimited`, `rate_limited` and `message_limit_exceeded`.
  - A workspace or a channel that is being migrated: `org_login_required`, `team_added_to_org` and `external_channel_migrating`.
  - The token, which someone can fix in time: `invalid_auth`, `not_authed`, `account_inactive`, `token_revoked`, `token_expired`, `not_allowed_token_type`, `missing_scope`, `team_access_not_granted`, `two_factor_setup_required` and `accesslimited`.
- **`fatal_error` and `internal_error`** are Slack's own faults too, and Slack's reference says of both that some aspect of the operation may have succeeded. A notification that gets one is dropped, so that it is not sent a second time and holds up nothing behind it. An [alert](#alerts) that gets one is tried again.
- **When Slack gives no such answer,** the request can be made again: after a timeout, a lost connection, an answer that is not Slack's, or an HTTP status other than 200. The statuses 400, 413 and 422 are the exceptions, since they blame the request. One call may take 15 seconds, so that a call Slack does not answer leaves time for the rest of [a job](#working-a-destination). A connection that has died is [given up](#connections-that-die).
- **Length.** `chat.update` takes 4,000 characters of text. `chat.postMessage` takes up to 40,000, but Slack splits a text of more than about 4,000 in several messages, and answers with the timestamp of the last, as was seen on 2026-12-27. It does not split a message with blocks. So a message with no card whose text is longer than 4,000 characters is sent as `section` blocks of up to 3,000 characters each, divided between lines. Slack took 13 such blocks, with 37,892 characters in all, as one message the same day. An edit of a message with blocks, such as a channel post with a long description, has its `text` cut to that. Its blocks, which are what people see, are whole.
- **Whether the bot can post in a channel** is `is_member` in the answer to `conversations.info`, which needs `channels:read` for a public channel and `groups:read` for a private one. `channel_not_found` means no: Slack hides a private channel from a bot that is not in it. Any other failure means PullCue cannot tell. `missing_scope`, which an app not reinstalled after an upgrade gives, becomes an error that names the two scopes to add.
- **When PullCue cannot tell**, or Slack has not answered within a second, the error is logged as a warning with the channel's ID, and PullCue goes on as if the bot were in the channel, as it did before it asked: the list and the form open and a rule is saved. A user is never told the bot is missing when that is not known. A rule saved that way in a channel the bot is not in behaves like one whose channel removed the bot later.
- **A bot removed from a channel after a rule was saved** is found out when a post fails with `not_in_channel`, which cannot be retried. The post is dropped, and the PR is posted at its next change on which the rules are tested, as [Channel rules](#channel-rules) describes. An alert is not: the next check joins the channel again if it can, and tries again.
- **Joining a channel** is `conversations.join`, which needs `channels:join` and joins public channels only. Joining a channel the bot is already in succeeds. An archived one fails with `is_archived`. Only a member can bring the bot into a private channel, with `/invite @PullCue`. Slack's documentation does not say how joining one fails, and it has not been tried: `channel_not_found` and `method_not_supported_for_channel_type` are the likely answers. None of the three can be retried. `missing_scope` becomes an error that names the scope to add.
- **Listing the user groups** is `usergroups.list`, which needs `usergroups:read` and gives every group of a workspace in one answer. For an org-level install it names the workspace, as `team_id`. A group with a `date_delete` other than 0 is disabled. `plan_upgrade_required`, which Slack documents for a plan without user groups, means that there are none. `missing_scope` becomes an error that names the scope to add. PullCue never asks who is in a group.
- **An answer about the user groups is kept in memory,** for each workspace, for a minute, and a failure for 5 seconds, because Slack takes only about 20 of these calls a minute. Whoever asks while a call is being made waits for the same answer. Someone who stops waiting does not stop the call, so the next to ask finds its answer. Each running copy keeps its own.

### Telling the install models apart

At startup PullCue calls `auth.test`:

- If the response has an `enterprise_id`, the workspace belongs to a Grid organisation.
- If `is_enterprise_install` is true, the install is org-level.
- If Slack refuses the bot token, PullCue exits with an error. If Slack cannot be reached, it logs a warning and starts anyway. In [setup mode](#which-mode) neither stops it, and the setup page shows which it was.

Then it calls `bots.info` with the `bot_id` that `auth.test` gave, and keeps the `app_id` of the answer. `auth.test` does not give the app's ID, and PullCue has no setting for it. An org-level token must name the organisation, so for an org-level install PullCue passes the enterprise ID as `team_id`. In the one Grid sandbox it was tried in, Slack refused that call with `team_access_not_granted`. If the call fails, PullCue logs a warning and starts anyway. It then sends "App Home" as text instead of a link, as an org-level install always does, and cannot tell whether the two tokens are from the same Slack App.

### Org-level installs

- Workspaces are a list, in the same way as GitHub installations, and PullCue keeps no copy of it either. It reads the list with `auth.teams.list` when the status page is drawn, in each [check for alerts](#what-a-check-does), and in the daily check when it has [user groups](#the-daily-check-for-people-who-have-left) to look for. Startup does not read it yet, so an org-level install in no workspace is reported on the status page and by an alert, but not in the log.
- Because nothing holds the list, an Org Admin's change to it needs nothing from PullCue. PullCue does not subscribe to the `team_access_granted` and `team_access_revoked` events.
- The bot token covers every workspace the app has been added to. The methods in the table above do not need to name a workspace.
- Methods that enumerate, such as `users.list` and `conversations.list`, need a `team_id` argument with an org-level token. The only one that PullCue uses is `usergroups.list`. The rule form asks it about the workspace the form is in, and the daily check about each one in the list. Any other install has one workspace, which is not named.

### The Slack tenant

Wherever PullCue stores a chat user, it stores a tenant ID beside the user ID. This is how the Slack code fills in the tenant. Nothing outside it knows the rule.

- The tenant ID is the enterprise ID if the workspace belongs to a Grid organisation, and the team ID otherwise. PullCue uses the enterprise ID whenever a payload carries one.
- On Grid a user has one ID across the whole organisation, which is why the tenant is the organisation and not the workspace.
- A deactivated user is looked for by the user ID alone, whatever tenant is stored beside it. What says that an account was deactivated can name another tenant than the one the user linked under.
- A message reference on Slack is the channel ID and the message's timestamp.
- Slack sends the enterprise ID from any Grid workspace, including under a workspace install. Stored users therefore survive a later move from a workspace install to an org-level one.

## Identity linking

The user's view of linking is in [features.md](features.md#linking-accounts).

### The flow

1. `/pullcue connect` arrives from Slack, or the user opens the App Home tab. The signed payload gives the Slack user ID and the tenant ID.
2. PullCue replies with an ephemeral link to `/github/connect`, or draws the App Home tab with that link in its "Connect GitHub" button. The link carries a `state` value that is signed by PullCue. It names the Slack user and tenant, has an ID of its own, and expires in 10 minutes.
3. The link opens a page that lists the three things GitHub's authorisation page says, with what each means for PullCue. PullCue first checks the state's signature and expiry, and that its ID has not been claimed. The page's **Continue to GitHub** link is GitHub's authorisation URL with the same `state`.
4. GitHub redirects the user's browser back to `/github/connect` with a code and the `state`. PullCue checks the state again, then exchanges the code for a user token, reads the user's numeric ID, login and account type, and discards the token. A bot account is refused.
5. PullCue shows the confirmation page. Its form carries a second signed value, which names both identities and the state's ID and has the same expiry. Nothing has been written yet.
6. On confirmation PullCue checks that value, claims the state's ID in the store so that it cannot be used a second time, writes the link, runs the wrong-account check and sends the Slack DM. If the link was taken from another chat user, that user gets a DM too. Once the state is claimed, these run to the end even if the browser goes away. A DM that fails is logged, and the link stands.

- **The DM to the previous holder** goes when the link record the write replaced named a different chat user: "GitHub @octocat is now linked to another Slack user. If that was not you, run /pullcue connect." It does not name the new holder. The previous holder is read from the link record just before it is written, never from the pointers, which a failed write can leave behind. Nothing goes on a first link, when the same chat user links the same account again, or when a supplied link is written. Each state is claimed once, so one takeover sends one such DM.
- **Someone GitHub does not let authorise** never comes back. GitHub answers the authorisation URL with a 404, so PullCue hears nothing and logs nothing. The text beside the link, and on the page it opens, is the only place PullCue can explain it. See [Who can link](design.md#who-can-link).
- **One path for both visits.** A visit with neither a code nor an error is the link from Slack. GitHub always sends one of them.
- **Opening the first page writes nothing,** so it does not use up the link.
- **The page says that PullCue only has read access** if the app's registration, as read at startup, holds no permission above read. Otherwise, or if it could not be read, the page says that PullCue does not use GitHub's leave to act for the person, which is true whatever the permissions.
- **The names on the confirmation page** are the Slack user name and the GitHub account's address.
  - The user name is the `name` field of `users.info`, shown with an @. The display name and the real name are never used, since a user can set theirs to another person's. If `name` is empty, or holds a character that does not print, such as one that hides or reverses text, the page shows the user ID.
  - Slack calls `name` deprecated. [Its changelog](https://docs.slack.dev/changelog/2017-09-the-one-about-usernames) says the field has always been mutable and that Slack cannot guarantee that it is unique, especially when several workspaces work together. The name on the page helps a person recognise their account, and is not proof of it.
  - The GitHub account is named by the GitHub site's address without its scheme, then the login, such as `github.com/octocat`. On GitHub Enterprise Server it has that server's host. It is text, not a link.
  - If `users.info` fails, the page is not shown and nothing can be linked, because the person could not tell what they were agreeing to. They see the page for a failure, with status 502.
- **The wrong-account check** passes if the GitHub user is a member of any organisation with an installation, or can read any repository of an installation on a personal account (see [Personal accounts](#personal-accounts)). If it does not pass, the DM carries a warning, and the link stands until the next [daily check for people who have left](#the-daily-check-for-people-who-have-left), which removes it unless the user has become a member of such an organisation by then. Someone who has been invited and has not accepted is not a member. With an installation on a personal account the check removes nobody. If GitHub cannot be asked, the link stands and no warning is sent.
- **The pages** are rendered from templates built into the binary, with no scripts and nothing loaded from elsewhere. They are sent with `Cache-Control: no-store`, `Referrer-Policy: no-referrer` and a Content-Security-Policy that allows only inline style and a form posting to the same origin. The form posts to a relative path, so it reaches PullCue whatever the base URL.
- **Every failure has a page that says what to do**, usually to run `/pullcue connect` again. A missing, malformed, expired or already used value, a denied authorisation and a bot account are answered 400. A failed exchange with GitHub or call to Slack is answered 502, and a failure of the store 500. A refusal writes nothing.
- **Nothing secret is logged.** Each request logs one line: `GitHub account linked`, `GitHub account not linked` with the step and the reason, or a DEBUG line for a page that leads to the next step. The line has the chat user and the GitHub login where they are known. It never logs the code, the user token or a signed value.

### Signed values

Linking's `state` and its confirmation form's value are signed in the same way. So are the `state` and the session of [the status page's sign-in](#signing-in).

- **The signature is an HMAC-SHA256.** Its key is derived from the GitHub client secret with HKDF and a fixed label, so there is no extra variable to configure. Linking and the sign-in have a label each, so neither accepts a value the other signed.
- **A signed value is two base64url parts joined by a dot:** a JSON payload and the signature over the encoded payload. The payload holds the value's kind, its expiry to the second, and the value. Linking's kinds are `state` and `confirm`, and the sign-in's are `status-state` and `status-session`. A value is refused as any other kind, so a state cannot be posted as a confirmation or used as a session.
- **PullCue keeps nothing between the steps.** Each step carries what the next one needs, so any replica can serve any step. Linking has no session. The sign-in's session is a signed value in the browser's cookie, and PullCue stores nothing of it.
- **A new client secret ends links in progress,** and signs everyone out of the status page. A user who was part-way through linking runs `/pullcue connect` again.

### The link record

```
link
  github_user_id       -- the key
  github_login         -- cached, refreshed when GitHub gives another login for the account, as a PR's author or when PullCue asks about it
  chat_tenant_id
  chat_user_id
  source               -- self_oauth | admin | sso
  linked_at
```

- The key is the numeric GitHub user ID, because logins can be renamed. Webhook payloads carry the ID for authors, reviewers and senders.
- Keying on the GitHub user ID is what makes a GitHub account linkable to only one chat user. The chat side is deliberately not unique, so a person with two GitHub accounts can link both.
- A pointer record keyed on the chat tenant, chat user and GitHub user ID finds a person's links from the chat side. `/pullcue disconnect`, the App Home tab and the checks on a rule use it. A deactivation does not: it goes through all the links, because it looks for the user ID under any tenant.

### When links are removed

| Trigger | How PullCue learns of it |
|---|---|
| `/pullcue disconnect`, or Disconnect on the App Home tab or in the help | The slash command, or the button's `block_actions` event |
| The Slack user is deactivated | The `user_change` event, or the [daily check for people who have left](#the-daily-check-for-people-who-have-left). On Grid this means deactivated in the organisation. Removal from one workspace does not count |
| The GitHub user leaves every organisation with an installation | The `organization` event, or the [daily check for people who have left](#the-daily-check-for-people-who-have-left), followed by a membership check against every installation's organisation, and then a check that they cannot read [an internal repository](#internal-repositories) there. Both are about the account's ID, so someone who has renamed their account keeps their link while they have not left, and whoever has their old login does not count. An account that GitHub answers 404 for by its ID counts as a member of none, and PullCue cannot tell a deleted account from one it may not read. If PullCue serves an installation on a personal account, the link is kept, because membership cannot be checked there |

What a person has chosen is stored under their GitHub account, so the first two leave it, and it applies again when the account is linked. The third deletes it too, after the link: the person record and everything under it. It does so for a GitHub user with no link as well, since an account that was unlinked earlier can still have settings.

- **Before anything is removed for the third, the installations are listed a second time.** If they are not the same as before the questions, nothing is removed and the webhook is answered 500. The daily check then finds whoever has left. GitHub's answer about an organisation that has been renamed, or has uninstalled the app meanwhile, is the one for someone who is no member.
- **Someone who can read an internal repository has not left.** See [Internal repositories](#internal-repositories).
- **A deactivated Slack user is taken off the rules that ping them** as well. The rule is written with its version, and read again if it has changed, so the ping is cleared only while it still names them. Who saved the rule last, and when, stay as they are. The rule's channel gets [a note](#channel-rules) that says why. Posts already made are not edited.
- **If alerts go to the deactivated user,** PullCue logs a warning that names `PULLCUE_ALERTS_TO`, with the user's name and ID. It goes on trying to send them there.

#### Internal repositories

GitHub lets the members of every organisation in an enterprise read the internal repositories of all of them. An enterprise-owned GitHub App can be authorised by all of those people too. So someone can link, and subscribe to an internal repository, without being a member of any organisation that has PullCue. A check of membership alone would take them for someone who has left.

So for someone who is a member of no organisation with an installation, PullCue takes the first internal repository in the list of each installation on an organisation, and asks GitHub for their permission on it. If they can read one, their link and settings stay, and the warning after linking is not sent.

- **One repository is enough,** because a member of any organisation in the enterprise can read all of its internal repositories.
- **A guest collaborator counts as having left,** unless they are a member of an organisation with an installation. An enterprise with managed users can have guests, and GitHub shows them internal repositories only in the organisations they are members of. One who was given access to a single internal repository is kept only if that is the one PullCue asks about.
- **Public and private repositories do not count.** Everyone can read a public one. A private one can be read by someone who has left the organisation and stayed as an outside collaborator, and PullCue cannot see whether that person is in the enterprise.
- **Without an internal repository that PullCue covers, membership alone decides.** Someone who was given access to a private repository of an organisation they are not in then loses the link at the next daily check.
- **There is no wait when PullCue stops covering internal repositories,** as there is for [an organisation that goes away](#the-daily-check-for-people-who-have-left). If the last one is made private or taken out of the installation, the people who were kept because of it are removed at the next daily check.
- **Before a no counts, GitHub is asked again.** If the repository was deleted, renamed or is no longer internal, or if there was none and there is one by then, nothing is removed. The webhook is answered 500, and the daily check tries again an hour later.
- **What it costs.** The daily check looks for each installation's internal repository once in a run. Each person who is kept this way then costs one list of the installations and, for each organisation, a question about membership and up to one about the repository, and a read of the account by its ID. Each person who is removed costs more, once, to ask again: a second list of the installations and, for each organisation, a read of its internal repository or, if it has none, a second list of all its repositories, 100 to a call.

### The daily check for people who have left

PullCue can miss someone who leaves: a Slack user who was deactivated, or a member who left GitHub, while it was stopped, and a member who left by being taken out of an enterprise team, of which GitHub sent no webhook when it was tried. Neither service lists who has left, so once a day PullCue asks both about the people it knows. The check has two halves, one for each, which do not depend on each other. Each looks at startup and then every hour whether it is due, which it is 24 hours after it last finished, whichever copy ran it. The times are in the people check record. A half that fails logs why, records no time, and is tried again an hour later.

**The Slack half** asks `users.info` about each Slack user that a link or a rule's ping names, and about the one that alerts go to, each once and a second apart.

- **Only Slack's word that the account is deactivated removes anyone,** as the `user_change` event does. A user Slack does not know, or does not show to the bot, is kept. The bot of another workspace gets that answer for everyone.
- **If Slack cannot be asked, the half ends there.** If Slack says it was asked too often, PullCue waits for as long as Slack wants and asks again. It asks about one user at most three times.
- **A removal that has begun is finished at a shutdown.** It has up to 30 seconds more. A note that is still to be posted in a channel then is lost, as the note of any other change to a rule would be, and the ping stays removed.
- **User groups come after the people.** If a rule pings a user group, PullCue lists the groups of each workspace with `usergroups.list`, 3 seconds apart, and takes each one that Slack lists as disabled off the rules that ping it, with a note in the channel, as for a person. The removals are a second apart, because Slack takes about one message a second in a channel. Nothing else removes a group: one that is in no list is kept, as are all of them if the plan has no user groups.
- **If the groups of a workspace cannot be listed,** as when the Slack App lacks `usergroups:read`, PullCue logs a warning and asks again the next day. The half still finishes, because such a failure is likely to last, and would otherwise have the half ask about everyone again every hour. If Slack says it was asked too often, PullCue waits and asks again, as it does about a user.

**The GitHub half** finds the accounts that are in no organisation with an installation, and that cannot read [an internal repository](#internal-repositories) there.

1. It lists the installations. With none, or only suspended ones, it ends and records no time, because everyone would look as if they had left. With one on a personal account it ends after noting the organisations, and counts as finished, because membership cannot be checked there.
2. It compares the organisations with those in the record. If one is away, it removes nobody: see below.
3. It lists the members of every organisation.
4. It asks GitHub about each account that has a link or settings and is on none of the lists. This is the check made after an `organization` event, and it removes the same. Someone who is kept only because they can read an internal repository is on none of the lists, and so is asked about every day. The lists only save questions: nobody is removed for not being on one, since a list can leave someone out. If one person cannot be checked, the others still are, and the half counts as failed.
5. If the installations change meanwhile, the half stops, and the next one an hour later starts from the new ones.

**An organisation that goes away is waited for.** One that has uninstalled the app or suspended it may put it back, and the settings of everyone who is only in that organisation would be gone by then. So for 7 days after the half first finds it away, it removes nobody, not even someone from another organisation, because PullCue does not store which organisation a person is in.

- **The 7 days are counted for each organisation by itself.** One that comes back is no longer waited for, and starts again from nothing if it goes a second time. With two away, removals start again 7 days after the later of them went.
- **After 7 days the organisation is left out of the record,** and those who were only in it are removed.
- **The log says so each day,** as a warning that names the organisations and the day removals start again.
- **The `organization` event has no such wait.** It is about one person, and removes them if they have left, going by the installations there are then.

### Supplied links

Whoever runs the deployment can supply a list of GitHub-to-Slack account pairs. PullCue writes them as links with source `admin`. A self-made link for the same GitHub account replaces a supplied one, and a supplied link never replaces a self-made one. How the list reaches PullCue is not decided.

A user who proves a GitHub account by authorising takes its link, whoever held it before. The previous chat user's pointer is deleted, and that user is told by DM, as [the flow](#the-flow) describes.

### Suggested links, later

For organisations with SAML single sign-on, GitHub's GraphQL API exposes each member's SAML name ID, usually the corporate email, next to their GitHub login. Slack's `users.lookupByEmail` turns that email into a Slack user ID. That join needs no identity provider API.

- The planned use is to DM people a "confirm your link" prompt. A setting would let the customer trust the match outright, recorded with source `sso`.
- It needs the `users:read.email` Slack scope, which the first version does not request.
- It is not part of the first version.

## Storage

The store is a key-value store, as [design.md](design.md#storage) explains.

### Interface

A backend implements five operations and nothing else:

| Operation | What it does |
|---|---|
| Get | Reads one record by its key |
| Put | Writes a record, replacing any that exists |
| Create | Writes a record only if the key is absent |
| Delete | Removes a record |
| List | Reads the records whose keys start with a prefix |

- A record is a JSON document. A key is a string built from IDs.
- There are no queries, no joins and no transactions across records.
- Get and List return a version with each record. The version is an opaque value that changes whenever the record is written.
- Put takes an optional version. Given one, it writes only if the record still has that version, and otherwise reports a conflict. A record that has been deleted is a conflict too. This is how PullCue changes a record without losing a change made by another webhook or another replica.
- Deleting a record that is not there succeeds.
- Create and Put with a version are the only operations that must be atomic.
- Put and Create take an optional expiry time. See [Removing old records](#removing-old-records).
- These operations map directly onto a document database, onto an embedded key-value file, and onto a SQL table with a key column, a version column and a document column.

### Pointer records

A lookup by anything other than the key uses a second record that PullCue writes itself. The link's pointer from the chat side is one example.

The two writes are not atomic. PullCue writes the pointer first and deletes it last, and ignores a pointer whose target is missing. A link pointer is also ignored when its link now belongs to another chat user, and when a link moves to another chat user, the old user's pointer is deleted after the link is written.

### Records and keys

| Record | Key | Holds |
|---|---|---|
| Link | `links/<github_user_id>` | See [The link record](#the-link-record) |
| Link pointer | `links_by_chat/<tenant>/<chat_user>/<github_user_id>` | Nothing. The key is the content |
| Used linking state | `link_states/<state_id>` | Nothing |
| Person | `people/<github_user_id>` | What a GitHub account has chosen for every repository. Each delivery it has ever had connected, under the delivery's stored name, which for Slack is `slack`: when it was first found connected, and the default of each box. The login when the record was last written, for display. When it last changed |
| Person's repository | `people_repos/<github_user_id>/<repository_id>` | One account's decision on one repository: `offered`, `on` or `ignored`. The boxes set for it on each delivery, true or false, where one that is not there follows the default, and the deliveries it is silenced on. The filters, shared by every delivery: required checks only, the labels to require and to skip, and the checks and workflows to ignore. The repository's full name, for display. The offer's message reference, if an offer was sent. When it last changed |
| Repository pointer | `repo_people/<repository_id>/<github_user_id>` | Nothing. A List by repository finds the accounts that have it on |
| Channel rule | `rules/<number>` | The rule's fields, with repositories, team and channel held as IDs, the card style, which is medium where a rule has none, the Slack user or user group it pings if any, and beside each repository and the team its name when the rule was saved. Plus who saved it and when |
| Rule counter | `rule_counter` | The last number given to a channel rule |
| Pull request | `prs/<installation>/<repository>/<number>` | The PR as last read from GitHub: the repository's name, the PR's URL, title, author with their page and picture, base branch, labels, the start of its description, open, closed or merged, draft or not, when it was opened or last marked ready for review, GitHub's time of its last update, head commit, the number of review requests outstanding, the approvers, and the IDs of the reviews that approve and of those that request changes. For each team that has reviewed, and for the PR as a whole, whether its approval is given, gone or needed again, how many times it has been given, the accounts that have reviewed for the team, by ID, and those that approved for it, by ID and login. The PR's own approvers are kept by login, for showing. Also the merge commit, the merge and close times, every team ever requested, whether it is approved and how many times it has become approved. For requested changes, the count of the rounds, the head commit that the last one started on, and each reviewer whose latest review requests changes, with that review and the start of what they wrote in it, 1,000 characters. The channels that a rule has matched it for, the checks that had failed on its head commit when it was last read while open, and the workflow runs that failed on its merge commit. A random value that tells it apart from an earlier record of the same PR, when it was last changed, and the queue entries it still owes. See [The pull request record](#the-pull-request-record) |
| Head pointer | `heads/<installation>/<repository>/<head_commit>/<number>` | Nothing. A List by commit finds the PRs whose head it is or was, so a check or status can be matched to its PR |
| Merge pointer | `merges/<installation>/<repository>/<merge_commit>` | The PR number, so a workflow run can be matched to its PR |
| Shown record | `shown/<installation>/<repository>/<number>/<delivery>/<destination>` | What one person or channel has been told and shown about one PR: the event keys of what it was told, the state that its post shows, the rule that made the post, and the Slack code's notes, such as the message's reference. See [What a destination has been shown](#what-a-destination-has-been-shown) |
| Queue entry | `queue/<delivery>/<destination>/<saved>/<installation>/<repository>/<number>/<n>` | One event for one person or channel, that is still to be told. See [An entry](#an-entry) |
| Destination | `dest/<delivery>/<destination>` | Which copy of PullCue may send to one person or channel and until when, a time before which nothing is sent there, how many tries have failed in a row and when the next is due. See [Working a destination](#working-a-destination) |
| Wait for labels | `waits/<installation>/<repository>/<number>/<end of the wait>` | The repository's name, when the wait ends, GitHub's ID of the webhook that began it, for the log, and after a failure when to try again |
| Catch-up | `catchup` | When PullCue last read [GitHub's delivery log](#showing-that-github-reaches-pullcue), and when it finished. When PullCue first started with this store, whether it has still to ask for the webhooks that setup mode refused, and whether its installations have their records of rounds, which matters [after 0.1.0](#the-first-round) |
| Rounds | `polls/<installation>` | How far PullCue has got with asking GitHub what changed in one installation's account. See [The record of rounds](#the-record-of-rounds) |
| Alert | `alerts/<problem key>` | When the [problem](#alerts) was first seen, and when it was first seen gone, if it is. When its message was claimed, the message's reference once it is posted, and what the message shows: the level, the title, the lines that say what is wrong and what to do, and which PullCue posted it. Once the problem is taken to be over, the status that says so. For `socket`, the name and start time of the copy whose problem it is, and when that copy last looked at it |
| Store format | `format` | Which form the records are in. See [The store's format](#the-stores-format) |
| Alert check | `alert_check` | When the last reading of the deployment's problems finished, and whether it was complete, so that no other copy has to read them again soon. When PullCue last started after a stop: the start time of the first copy to check after 15 minutes or more without a check |
| First message of alerts | `alert_hello/<destination>` | Nothing. The key says that the channel or user with this ID has had the message that says alerts will come there |
| People check | `people_check` | For the daily check for people who have left Slack or GitHub: when its Slack half last finished, when its GitHub half last finished, and the organisations that the GitHub half knows of, each by its account ID, with the time since which it has had no installation or a suspended one, if it is away. It is written with its version, because the two halves can finish at the same time |
| Uninstalled installation | `uninstalled/<installation_id>` | The account that PullCue uninstalled itself from, by ID and login, and when. The page at `/github/installed` names the account from it once the installation is gone |
| Setup progress | `setup/progress` | What was done on the [setup page](#setup-mode), as facts and never a secret, with one part for each step. For a GitHub App created there: its App ID, name, slug and owner's login, when it was created, when its secrets were marked as saved, the accounts the last check found it installed on, with their repository counts and whether each was suspended, when that check was made, and whether GitHub said the app was deleted. For each of up to five GitHub Apps created there before it: its App ID, name, slug and owner's login, when it was created, and whether GitHub said it was deleted. When there was last a sign of a GitHub App that PullCue could not check: GitHub sent someone back after an installation, or someone said that they had saved the secrets of one registered by hand. For a Slack App created there: its ID and workspace, when it was created, when it was installed, when its secrets were marked as saved, what the check of its tokens came to, and where its bot connects: the name of the workspace or organisation, which of the two it is, and the bot's name. For a check that passed of two Slack tokens typed in by hand: when, where the bot connects, the Slack App's ID, and when the tokens were marked as saved |

- Repositories, teams, channels and users are held by ID, never by name.
- The key of a person's repository has no installation in it, and no chat user. Repository IDs are unique on a GitHub host, and a repository moved to another organisation or installation keeps what people chose for it. One List of `people_repos/<github_user_id>/` gives an account's repositories, and the prefix ends in `/`, so that one account's never reach another's.
- Chat users, channels and message references are stored as the chat platform gave them. Where one is part of a key, it is percent-escaped, so that it cannot contain a slash. Keys and fields say `chat`, not `slack`, so that a store would not need renaming for another platform.
- Every record about a pull request starts with the installation and the repository after its first segment. One List by prefix therefore finds everything for a repository or an installation. A queue entry is the exception: its key starts with its destination, so that one List gives what is waiting for a person or a channel, in order.
- An event key names what a destination is told, so that it is told once. A person's are `complete/<approval count>`, `changes/<reviewer>/<round>`, `check/<head commit>/<check>` and `run/<run ID>`. A channel's are `post` for the PR's first post, `approved/<team>/<approval count>`, `again/<team>/<approval count>`, `merged` and `closed/<close time>`, the close time in Unix seconds, so that closing a PR again after a reopen is a new follow-up. The team is 0 for the PR as a whole, and otherwise the count is that of the team's own approvals.
- A delivery is a way of telling people, and `slack` is the only one. A person's destination on it is `<tenant>/<user ID>`, and a channel's is its ID.
- There is one alert record for each kind of problem, whichever copy of PullCue found it. Its message is claimed by writing the record with its version, not with Create, since the record is there before the message is due. Once the problem is over, the record is written empty, with its version, and not deleted. A Delete takes no version, so it could remove a claim that another copy has just made, and the message would be sent twice. An empty record counts as none, and a new alert is written over it with its version.
- A check run or a commit status names a commit, not a PR. The head pointer is what connects them. PullCue writes it when it first sees a PR's head commit. When the head moves on, the pointer stays until the PR's record is deleted. The commit can become the head again, and a pass that deleted the pointer could be held up until after that.

### The store's format

A later version of PullCue may change the form of the records. An earlier one that went on using the store could then misread a record, write one back without what was added to it, or tell something twice. So PullCue stops when it finds that the store is newer than itself.

The record `format` says which form the records are in. This version uses format 2, and writes the record when it opens a store that has neither the record nor anything about a pull request, as a new store has. Its fields are fixed from here on, because the versions already released go by them:

| Field | What it holds |
|---|---|
| `format` | The number of the form the records are in |
| `converting_to` | The number of the form they are being converted to, while a version converts them |
| `version` | The first version of PullCue that can use the store, such as `0.3.0`. Optional, and only for the error's text |

- **What counts as newer.** `format` or `converting_to` is above 2, or the record cannot be understood.
- **What counts as older.** Format 1, or records about pull requests and no `format` record. Only builds from before the first release wrote either. PullCue exits with an error that names the command that removes those records, `go run ./dev/tool remove-prs`, which is not part of a release. The command keeps links, people's settings and rules, and is run while PullCue is stopped.
- **At startup** PullCue reads the record when it opens the store, and exits with an error if the store is newer, which says to run the later version or restore a backup. It opens the store before it calls GitHub or Slack. Whatever runs PullCue starts it again and again, and each start would otherwise use up calls that the later version needs. Slack allows few new Socket Mode connections a minute.
- **While it runs** PullCue reads the record once a minute, and stops with the same error, as it does for a shutdown: work in hand has 30 seconds to finish. This matters for several copies on Firestore or Postgres, since only one process can open the file. A reading that fails is logged and made again a minute later, and does not stop PullCue.
- **What a later version must do.** It writes `converting_to`, and then waits before it changes any record, long enough for every earlier copy to have stopped. That is a minute for the check, another for one reading that failed, and up to about 40 seconds for the work in hand, so three minutes.
- **In [setup mode](#the-data-store-in-setup-mode)** a store of another format counts as one that cannot be opened, and the setup page gives the reason. A store already open there is not checked again.
- **`copy-store`** stops before it copies anything if either store is of another format.

### Backends

Embedded file, using bbolt:

- bbolt is pure Go, so the binary stays static.
- The file is created in the working directory. The package's systemd unit sets that to `/var/lib/pullcue`.
- bbolt locks the file, which is why this backend allows only one PullCue process. A second process that opens the file waits a second and then stops, saying that another PullCue process has it open. In [setup mode](#the-data-store-in-setup-mode) it goes on without the store and tries again later.
- All records are in one bucket. The version is the bucket's sequence number at the time of the write, stored with the record. Every write therefore gets a version no record has had before, and a record that is deleted and created again never repeats one.
- A Put with a version and a Create each check the existing record inside the same bbolt write transaction that writes the new one.

Cloud Firestore, through its REST API with `net/http`:

- This is Cloud Firestore in Native mode, not the Firebase Realtime Database. A database in Datastore mode is refused at startup.
- The store URL is `firestore://<project>` for the project's default database, or `firestore://<project>/<database>`.
- **One collection.** Every record is a document in the top-level collection `records`. The document ID is the key with each byte outside `A-Z`, `a-z`, `0-9`, `-`, `_` and `.` written as `%` and two upper-case hex digits, so that slashes and the `%` of keys already escaped cannot reach the ID. A key whose ID would be longer than 1,500 bytes, or that Firestore reserves, is refused.
- **Three fields.** `value` holds the record's JSON as a string, byte for byte, since values need not be objects and Firestore's own types would lose the difference between an integer and a float. `expires` is a timestamp, absent when the record is kept. `write` is explained below.
- **Each write is one commit of one write,** with a precondition. Create has `exists: false`, which Firestore answers `ALREADY_EXISTS` when the document is there. A Put with a version has `updateTime` equal to the version, which Firestore answers `FAILED_PRECONDITION` when the document has changed or gone. A Put without a version and a Delete have none.
- **The version is the document's update time,** as Firestore gives it, to the microsecond. Firestore keeps the update time of a write that changes nothing, so every write sets `write` to 16 random hex digits, which makes every write a change and gives it a new version.
- **Get** is one `documents:batchGet` call with the document's name in the body. A GET of the document's path would need the ID escaped again for the URL, and the emulator and the real service decode such a path differently.
- **List and the expiry query are read in pages** of 500. List is a query on `__name__` from the escaped prefix up to the escaped prefix followed by `~`, which sorts after every byte an ID can hold, and each page starts after the last document of the one before. The result is sorted by key, since escaping changes the order. The expiry query is `expires < now`, ordered by `expires` and then `__name__`, which Firestore requires, and each page starts after both values of the last document.
- **`ABORTED`.** Firestore can answer `ABORTED` when several writers reach one document at once. Create, a Put without a version and a Delete are sent again, up to 5 more times, waiting 20 ms and doubling, with up to half again at random. A Put with a version is not sent again: `ABORTED` counts as a conflict, and the caller reads the record again, as for any conflict. Each `ABORTED` is logged with the key.
- **The startup check.** When the store opens, PullCue writes and deletes the document `checks/startup`. A missing database, a database in Datastore mode, a wrong project and an account without the role `roles/datastore.user` each fail there, and the error says which. Google answers `PERMISSION_DENIED` for both of the last two, so that error names both.
- **Credentials.** `PULLCUE_FIRESTORE_CREDENTIALS_FILE` names a Google credentials file. Unset, PullCue uses Google's standard discovery: `GOOGLE_APPLICATION_CREDENTIALS`, then gcloud's well-known file, then the identity of the machine on Google Cloud. Tokens have the scope `https://www.googleapis.com/auth/datastore` and are refreshed by `golang.org/x/oauth2`. A request for one with a credentials file may take 10 seconds, like a call to Firestore, because every call waits while a new token is fetched. If the token service does not answer, the calls that wait ask for a token one after another, so a call can wait for several of these requests. A connection to Firestore or to the token service that has died is [given up](#connections-that-die).
- **The emulator.** With `FIRESTORE_EMULATOR_HOST` set, PullCue talks to Google's emulator at that address over plain HTTP, with no credentials, and logs a warning that it does.

Postgres, through the driver `pgx`:

- pgx is pure Go, so the binary stays static.
- **One table,** `pullcue_records`, with its primary key's index and nothing else. PullCue never alters or drops it.

  | Column | Holds |
  |---|---|
  | `key` | The record's key, as text. It is the primary key, and its collation `"C"` orders keys by their bytes, which is the order in which every backend returns a list |
  | `value` | The record's JSON as text, byte for byte |
  | `version` | A random UUID, made for each write |
  | `expires` | The time after which the record may be removed, to the microsecond, and null when the record is kept |

- **Each operation is one statement,** which Postgres commits by itself. Create is an insert that does nothing if the key is there, and a Put without a version is an insert that replaces the row. A Put with a version is an update that also names the version. If it reaches no row, the record has changed or gone, and that is a conflict.
- **Why the version is random.** A counter in the row would start again when a record is deleted and created again. A copy of PullCue that still held an old version could then write over the new record.
- **Read committed.** PullCue sets this isolation on every connection. A Put with a version that has waited for another writer then looks at the row again, finds the other version and writes nothing. In a stricter isolation, Postgres would answer it with an error.
- **List and the expiry query are read in pages** of 500, each a statement of its own. No index serves the expiry query, which runs once a day.
- **At most 4 connections** for each copy of PullCue. An operation has 10 seconds, with the wait for a connection, and opening a connection has 15, or what `connect_timeout` in the address says. If the server does not take the connection within 5, PullCue gives up sooner.
- **A connection that has died** is found by a test, before an operation uses one that has been idle. The test has 2 seconds, and the connections are tested one after another. An operation that finds all 4 dead therefore takes about 8 seconds, and then succeeds on a new one.
- **No statement is sent twice.** One that ran out of time, or whose connection broke, returns an error, but Postgres may have carried it out all the same. It is the same with a call to Firestore whose answer is lost.
- **The check when the store opens** goes from the address to the rows, and the error says which step failed:
  1. The address can be read, has no password and has only the parameters that PullCue accepts. None of Postgres's own environment variables, such as `PGHOST`, has a value, because the driver would use them.
  2. A connection opens.
  3. The server is Postgres 15 or later and not a replica, and the database has the encoding UTF8.
  4. The table is there, or PullCue creates it. Two copies that start together can both try, and Postgres can refuse one of them. PullCue therefore looks for the table again after a failure.
  5. The table is an ordinary, logged table with the four columns, the primary key and the collation.
  6. PullCue can add a row, read it, change it and delete it. It does so in a transaction that it rolls back.
- **IAM login on Cloud SQL.** With `PULLCUE_POSTGRES_AUTH=google-iam`, the password of each new connection is a Google token with the scope `https://www.googleapis.com/auth/sqlservice.login`. A token is used again for as long as it has more than a minute left. A connection that is open when its token ends is left alone, because Cloud SQL leaves it open too. The credentials are found as for Firestore, with `PULLCUE_POSTGRES_GOOGLE_CREDENTIALS_FILE` in place of Firestore's variable. PullCue refuses an address with which the driver would not check the server's certificate, because a machine that answered in the instance's place would be given the token. When a token cannot be had while PullCue runs, it logs a warning, at most once in 5 minutes.
- **An unencrypted connection** to another machine is logged as a warning.
- **What Postgres has to guarantee.** What a person or a channel has been told is in the store, so a database that loses writes it has confirmed can make PullCue tell something twice. This can happen with `synchronous_commit` off, after a failover to a standby with asynchronous replication, and after a backup is restored. PullCue refuses a table that is not logged, and sees none of the others.

One shared test suite runs against every backend. The Firestore backend is tested against Google's Firestore emulator, and the Postgres backend against Postgres 15 and the newest release, in a container.

### Removing old records

Records are removed in two ways: at once when an event makes them pointless, and by a periodic sweep when they have simply aged.

| Record | Removed by an event | Removed by the sweep |
|---|---|---|
| Link and its pointer | See [When links are removed](#when-links-are-removed) | Never |
| Person, their repositories and the pointers to them | The GitHub user leaves every organisation with an installation. See [When links are removed](#when-links-are-removed). Not when a repository leaves an installation or is deleted, so that it works again if the repository comes back | Never |
| Channel rule | A user deletes it | Never |
| Rule counter | None | Never |
| Used linking state | None | Once its 10-minute life has passed |
| Rounds | GitHub says that there is no such installation any more. See [What has gone](#what-has-gone) | Never |
| Queue entry | It was told or refused, or is not to be told any more, or is 24 hours old when a worker comes to it | 25 hours after it was queued |
| Destination | None | 30 days after it was last written |
| Wait for labels | The wait ends, or PullCue has failed to end it for 24 hours. Its repository leaves the installation, or the installation is deleted | Never |
| Catch-up | None | Never |
| Alert | Its problem is over. The record is emptied, not deleted, so at most eleven empty ones stay, one for each kind of problem | Never |
| Alert check, and first message of alerts | None | Never |
| People check | None | Never |
| Uninstalled installation | None | 30 days after PullCue uninstalled itself |
| Setup progress | None | 30 days after it was last written |
| Pull request, with its head and merge pointers and what its destinations have been shown | Its repository leaves the installation, or the installation is deleted | A set time after the PR is closed or merged. Proposed: 30 days |

- **Put and Create take an optional expiry time.** It marks when a record may be removed.
- **A PR's expiry is on its own record alone.** Each save of the record sets it: 30 days after the close time GitHub gives if the PR is closed or merged, and none if it is open. When the time has passed, the sweep deletes what the PR's destinations have been shown and its pointers, and the record last. Nothing names every commit that has been the PR's head, so the sweep lists the pointers of the PR's repository, once for all the PRs that it deletes there. The record goes last, so that a sweep that fails part-way is finished by the next. A PR that has been opened again meanwhile is left alone.
- **The sweep is a List and some Deletes.** It reads each kind of record that can expire (used linking states, queue entries, destinations, uninstalled installations, the setup progress, the records of pull requests, and three kinds that only PullCue 0.1.0 wrote) and deletes those past their time. It needs nothing new from a backend. It runs at startup and then once a day, so that a PullCue restarted more often than daily still sweeps. A sweep that fails is logged and carries on at the next one.
- **A backend may find its expired records itself.** A backend that can query by expiry returns the keys of the expired records, and the sweep then deletes those under the expiring prefixes. The only other records it reads are those that go with an expired PR, and the expired record of a PR once more, because it may have been used again meanwhile. Firestore does this with one query, since every record read there is charged, and so does Postgres. The bbolt file is listed as above.
- **Expiry is housekeeping, not logic.** A record may outlive its expiry time by a day or more. PullCue never relies on a record having gone. Where a time limit matters, as with a linking state, the setup progress or the post-merge window, PullCue checks the time itself.

An open PR is kept for as long as it is open. A PR reopened after its records were swept is treated as new.

## Notifications

### The pass

PullCue handles a webhook about a PR in one pass. A `pull_request` or `pull_request_review` webhook starts one, and so does a check, a status or a workflow run, for each PR it belongs to. So does the end of a [wait for labels](#the-wait-for-labels), and a [round](#the-round), for each PR that has changed. A pass decides what happened and who is told, and calls no chat platform.

1. It reads the PR's record.
2. If the record owes entries, it puts them in [the queue](#the-queue). An earlier pass saved them and did not finish.
3. It reads the PR from GitHub, with the checks on its head commit if it is open. A workflow run needs no read.
4. It reads what the decision needs from the store: the rules, where the author's notifications go, what the author has chosen for the repository, and what each destination has been shown of the PR.
5. It works out the new record and the entries, in one function that reads and writes nothing.
6. It writes what other webhooks find the PR by: the head pointer if the head commit is new, and the merge pointer if the PR has merged. It writes the wait for labels, if a rule has to wait.
7. It saves the record, which names the entries that it owes. If another webhook or another replica changed the record in the meantime, the write reports a conflict, and the pass starts again from step 1.
8. It puts the entries in the queue with Create, and wakes this copy's worker.
9. It saves the record once more, with nothing owed.
10. It returns. If a webhook led to it, GitHub is answered with success.

- **The last save is tried once.** If another pass has saved the record first, that pass read it with the same entries, and put them in the queue before it decided anything. If the record goes on owing them all the same, the next pass puts them in the queue again, and the worker drops those that were told.
- **The order makes a stop harmless.** A pass that stops before the record is saved has decided nothing, and the next [round](#the-round) finds that the PR differs from its record. One that stops after it leaves a record that names what it owes, and the PR's next pass puts that in the queue. That is as a rule the next round's too. An entry that was in the queue already, or that has been told by then, is not told again: see [Sending once](#sending-once).
- **A pass for a webhook that names the PR, for the end of a wait for labels or for a round saves the record** also if nothing changed. Take a PR that is closed and reopened at once. The pass for the first webhook reads "closed" and is held up before its save. The pass for the second reads "open", which is what the record says. If it saved nothing, the first pass would then save "closed", and the record would be wrong until the next pass. As the second pass saves, the first conflicts and reads GitHub again.
- **A pass for a check or a workflow run** saves only if something changed, be it only the time of the PR's last update, or if something is owed. It needs no such save, because every change of the PR has a webhook of its own. Many checks can fail at the same moment, and if each of their passes saved, they would hold each other up until some webhooks failed.
- **A pass that keeps losing the save to others** starts 10 times at most. Then the webhook fails, and the next round makes up for it.
- **A PR that GitHub does not find,** or whose name leads to another repository by now, is logged, and the webhook counts as handled, or the round goes on.
- **A round's pass** is that of a webhook that names the PR, with two differences. It takes the teams that GitHub names on the PR's reviews to have been requested: see [The pull request record](#the-pull-request-record). And it does not wait for GitHub to name [a review's teams](#the-pull-request-record).
- **The log** has a DEBUG line for each entry that is queued, `notification queued`, and one for each notification that the author is not sent because of their settings, `notification skipped`, with the `reason`. The worker logs what becomes of each entry: see [Whether an entry is told](#whether-an-entry-is-told).

### The pull request record

PullCue keeps one record per open pull request. Comparing the PR's current state, as just read from GitHub, with the record is how PullCue knows that something changed, for example that the review state went from pending to approved.

The record holds nothing about what anyone has been told. A message can expire, be refused, or stop being true before it is sent, so an entry in the queue does not say that its message arrived. What a destination was told is in [its own record](#what-a-destination-has-been-shown), written once it was told.

The record also remembers every team that was ever requested as a reviewer. GitHub removes a team's request when one of its members reviews, so the current request list is not enough to match a rule. PullCue adds a team when a webhook says it was requested, and when the PR's current state shows its request. A round has no such webhook, so its pass also adds the teams that GitHub names on the PR's reviews, dismissed ones included. A team whose request PullCue missed, and one of whose members has reviewed since, is known that way.

The comparison yields a list of changes: first seen, ready for review, reviewer requested, team requested, labels changed, a new head commit, approved, approval lost, changes requested, merged, closed and reopened.

- **Approved means reviews complete and not a draft.** The record's approved flag follows the definition in [features.md](features.md#reviews-complete), and a draft is never approved. An approved draft therefore becomes approved when it is marked ready for review.
- **Approval is counted.** The record counts each time the flag turns on, and the reviews complete DM's key holds the count. Approval, dismissal and approval again on one commit therefore tells twice, and a repeated webhook tells once.
- **Approval is reported only for an open PR.** A PR that has merged or closed by the time it is read reports that instead, and approval lost is not reported for it either.
- **Each team's approval has a state of its own.** The record holds one for every team that has reviewed the PR, and one, as team 0, for the PR as a whole once it has had every review it needs. An approval is not given, given, gone or needed again. It turns from given to gone when none of the team's reviewers approves any more. It turns from gone to needed again once the PR is open, is not a draft, lacks a review it needs, and no reviewer of the team requests changes. That last turn is what leads to the re-review follow-up, so an approval dismissed on a draft is reported when the draft is marked ready. The turn to given leads to the approval follow-up of a rule with a team, once the PR is open and not a draft. A draft marked ready, or a PR reopened, while a team's approval stands reports it again, and the key, which holds the same count, stops it being told twice. Such a rule also follows up the PR's own approval, with the key of a rule with no team, if its team's approval is not given at the time. The state also counts the times the approval was given, and the follow-up's key holds the count. A channel post made while the approval is needed again asks for the review itself, so the key of that follow-up is recorded as told with the post.
- **Which team a review is for** is `onBehalfOf` in GitHub's answer. GitHub fills it in 1 to 2 seconds after the review, as measured on 2026-12-20, and the review's webhook often arrives sooner. So the webhook about an approval may not see its teams, and two things make up for it. The query also reads the dismissed reviews, the last 40 of them, with their teams. One whose ID the record holds as an approval was given for those teams, whether or not any webhook saw that. And the record keeps the IDs of the accounts that have reviewed for each team, so that an approval that names no team counts for the teams its author is listed under. An approval that is given stands for as long as one of those people approves, whichever teams GitHub names by then. A request for changes counts for every team its author is listed under. The ID is what is compared, so a reviewer who renames their account is still the same reviewer, and someone who takes their old login is not. Logins are kept beside the IDs to name the people who approved. A reviewer whose account has no ID in GitHub's answer is not remembered, so their approval counts only for the teams GitHub names on it.
- **The wait for a review's teams.** A team's first approval comes from someone not yet listed under it, so the pass waits for GitHub to name the team. While the PR just read is open, is not a draft, has an approval that names no team and whose ID the record does not hold, and has a team, requested now or before, that has not approved and that no approval names, and a rule that has matched the PR for a channel names such a team, PullCue waits 2 seconds and reads the PR again, then 3 seconds and once more, stopping once GitHub names a team for every such approval. Only a webhook's first try waits: one started again after a conflict does not, and neither does a round's pass, which seldom comes so soon after a review. It then goes on with what it read. If a read again fails, it goes on with the one before. GitHub waits 10 seconds for the webhook's answer. An approval from someone in none of the PR's teams waits the full 5 seconds, once. A rule whose team an [enterprise owns](#enterprise-teams) does not lead to a wait. The approvers a team's follow-up names are those whose approval names the team, or names no team and comes from someone listed under it.
- **Requests for changes come in rounds.** GitHub's `latestOpinionatedReviews` gives each reviewer's latest review that approves or requests changes. The record holds the IDs of those that request changes, and one it does not hold is a change. GitHub keeps a request outstanding after a push, until its reviewer approves or the review is dismissed. So the record also counts rounds: a new request starts one if none was outstanding or the head commit has moved since the last round started, and otherwise joins the last round. A round starts on the head commit PullCue reads, not the one that was reviewed. If the author pushes before PullCue handles a request, for example while it is stopped, that reviewer's next request on the new commit tells nothing. The DM's key names the reviewer, by their account's ID, and the round, so the author is told once about each reviewer in a round. A reviewer whose account has been deleted has no ID, and nor has one of a kind that GitHub gives none for. Their review's ID stands in for it, so each of their requests counts. If a reviewer's first request in the round was not told, for example because the event was switched off, a later one of theirs in the round still is. Like approval, changes requested is reported only for an open PR, but a draft counts.
- **A PR seen for the first time** is compared with an empty record. Its head commit, labels, review requests and teams all count as changes, as do approved, changes requested, merged or closed if it already is. An open PR that is already approved therefore tells its author.
- **Labels are compared as a set,** so GitHub listing them in another order is not a change.

### People's settings

Each personal notification depends on what the PR's author has chosen for its repository. The settings are described in [features.md](features.md#subscription-settings).

- **They belong to the GitHub account.** The author's link gives the chat user to send to, and the settings are read by the author's GitHub user ID. An author with no link is sent nothing, and nothing of theirs is read.
- **Two Gets.** PullCue reads the author's person record and their record for the PR's repository. A missing repository record, or any state but `on`, sends nothing. Neither does a delivery that the repository is silenced on. Otherwise the PR must have every label the filters require and none they skip, compared without regard to case. Then the kind's box on the delivery must be ticked: as set for the repository or, if it is not set there, as the person's default, where a default that is not there counts as off. The log says which of these it was, in the `reason` of its DEBUG line `notification skipped`, such as `the author has not subscribed to the repository` or `the author has turned off this kind of notification`.
- **They are read twice.** The pass reads them to decide whether to queue an entry, and the worker reads them and the link again when it comes to the entry. Someone who unticks a notification, unsubscribes or removes their link stops what is waiting for them. A change never adds an entry.
- **A delivery is added when it is first found connected.** Slack is connected while the account is linked. When a person is read and a delivery they have connected is not in their record, it is added: their first delivery starts with every box ticked. The write is made with Create or the record's version, so two copies that find it at once add it once.
- **Which labels.** Those in the PR's record, which a pass that read the PR has just brought up to date. For a post-merge failure they are the ones the PR had when it merged.
- **Names to ignore.** A check's or a workflow's name matches an entry of the repository's ignore lists without regard to case, with `*` matching any run of characters, including none, and nothing else special.
- **The stored name follows renames.** When the record's repository name differs from the repository's name now, PullCue writes the new name with the record's version, and ignores a conflict. The name now is the one GitHub just gave for a `pull_request` or `pull_request_review` webhook or for a round, and the webhook's own for a check, status or workflow run webhook, never the PR record's, which can be older than a name saved from the form. The login in the author's link follows in the same way.

#### The subscription offer

The offer is queued while handling a `pull_request` or `pull_request_review` webhook, or in a round's pass, once the author's link has been read. A failed check or workflow run never leads to one: its webhook skips an author with no record for the repository. A push gives a `pull_request` webhook, so the offer comes before the push's checks finish.

1. The PR must be open and not a draft, its author linked, and the author's GitHub account must have no record for the repository. Marking a draft ready for review is a `pull_request` webhook, so it leads to the offer then.
2. Before the pass puts the offer in the queue, it calls Create on that record, with the state `offered`.
3. The worker sends the offer if the record says `offered` and holds no message. If the user has decided in the meantime, on the App Home tab, there is nothing to send.
4. It stores the offer's message reference in the record. A user who has answered already has changed the record, and the reference is left out.
5. The pass queues none of the personal notifications it would otherwise have led to, because the repository was not on when it happened. Channel posts and follow-ups go as usual.

- **Once.** An offer the user leaves unanswered stays `offered`, with its message, and is not sent again. Two PRs of one author can each lead to an entry, and the worker finds the offer sent when it comes to the second.
- **One that was never sent.** A record that says `offered`, holds no message and is more than 24 hours old is of an offer that expired in the queue or that Slack refused. The next PR of the author's that is seen in the repository leads to another.
- **If the reference cannot be stored** after the offer has gone, that is logged, and the entry counts as told. The offer can then be made once more, a day later.
- **The buttons.** Each of the offer's two buttons holds the author's GitHub user ID and the repository ID. A press is handled as [App Home tab](#app-home-tab) describes.

### Checks failed

A `check_run` or `status` webhook names a commit and a result. PullCue handles it like this:

1. A check run that is not `completed`, or a status that is `pending`, is ignored without reading anything. One fails with `failure`, `timed_out` or `startup_failure`, or as a status with `failure` or `error`. Any other result is one that finished without failing.
2. The head pointers for the commit give the PRs whose head it is or was. If there are none, there is nothing to do: the pass that writes the pointer reads the checks itself.
3. For each PR, the record must say it is open. A failed check goes on only if its commit is the record's head commit, and the PR's author is linked and has the repository on with checks failed ticked. One that did not fail goes on only if the record has a failed check of that name on that commit. Otherwise nothing is read from GitHub.
4. [A pass](#the-pass) reads the PR with its checks, and saves the ones that fail now in the PR's record, with its head commit.
5. A failed check that the record did not have, and that counts for the author, leads to an entry: only a required one counts if the author's filters ask for that, and none whose name matches the ignored checks. So does one that the record has and that a destination of the author's has not been told of. The PR must be open, and its labels must pass the filters. If nothing counts, a re-run passed, or only ignored checks failed.
6. When the worker comes to the entry, it reads the record again. It lists the checks that fail by then and count for the author, with any that the author has been told about on that commit. If none of them is new to the author, nothing is sent. If the author has a DM about that commit, PullCue edits it. Otherwise it sends one.

- **What was told** is recorded for each check, by the head commit and the check's name. A later entry for the commit is told only if a check is failing that is not recorded. A new head commit starts again.
- **Any pass that reads an open PR does steps 4 to 6,** whatever led to it. So a check that failed before the PR was opened, or before a push reached PullCue, is told by the pass of the opening or the push. A check that failed while the PR was closed is told when it is reopened. If the pass reads GitHub a moment before the failure, the check's webhook or the next [round](#what-a-round-does-with-a-pull-request) finds it.
- **A check that nobody was told of.** The record has a check as failed whether or not the author was told. They were not if they had not linked their account or had not asked for it then, if the DM was refused or expired, or if a filter ruled the check out. The first pass after they can be told queues it. That can be weeks after the failure, for example when a bot adds a label.
- **Not twice for one failure.** An entry lists every check that fails when it is told. The PR's record holds when one about the commit's checks was last queued, and a pass for something that happened before that queues no other, unless a check is new to the record. So webhooks that arrive together, or twice, queue no more.
- **If GitHub gives the PR without its checks,** the pass tells everything else, and leaves the checks that the record has for the commit as they are. A warning in the log says so. A pass that a check led to cannot do its work then, so a check's webhook fails, and a round leaves the checks to the next one. A rate limit, or a head commit that moves while the checks are read, fails the whole read.
- **Two checks that fail together** lead to an entry each. The DM for the first lists both if both are in the record by then, and the second entry has nothing left to tell.
- **A check that passes before the DM goes out** is not in it. One that a DM lists stays listed, also if it passes later or the user ignores it later.
- **An edit that Slack refuses,** such as one to a DM the user deleted, is logged. The checks it would have added are not recorded as told, so the next pass over the PR leads to another try.
- **Editing takes less text than sending.** Slack's `chat.update` takes 4,000 characters where `chat.postMessage` takes 40,000. The DM lists at most 20 checks, and fewer if their names and links together pass 2,500 characters, then says how many more failed.

### Channel rules

- **Evaluation.** Rules are tested only on the changes [features.md](features.md#matching) lists: first seen, ready for review, a reviewer or team requested, and labels changed. The PR must be open and not a draft. PullCue reads the list of rules, which is small, and tests each against the PR record, whose teams are every team ever requested. A rule added later therefore does not post the PRs that already match it; they are posted at their next such change.
- **The wait for labels.** A rule that skips labels may have to wait before it posts: see [The wait for labels](#the-wait-for-labels).
- **One rule per channel.** Of the rules that match in one channel, the one with the lowest number, which is the one added first, decides the post and its follow-ups. Rules in different channels are independent. The PR's record holds each channel that a rule has matched it for, with the rule that decides and whether it still matched when the rules were last tested.
- **Posting.** Each time the rules are tested, a channel with a match and no post of the PR gets an entry for the first post. The worker posts it if the rule still exists, still names the repository, and still matched when the rules were last tested, and if the PR is open and not a draft. So a PR that gets a label its rule skips while its post waits is not posted. Once the message has gone, its reference and the rule's number are written into the channel's [shown record](#what-a-destination-has-been-shown), and the PR is not posted there again.
- **A post that Slack refuses,** for example because the bot is not in the channel, is logged and dropped. The PR's next listed change can post it.
- **The original message** is described in [features.md](features.md#the-original-message). It is built when it is sent, from the PR's record. The description is GitHub's `bodyText`, the description as plain text, read with the PR's state in the same query, along with the author's page and avatar, and the record keeps the start of it, 2,000 characters. A description is cut by a size that counts each `&`, `<` and `>` as five characters, since Slack's markup escapes them, so that the card's body holds it and the link after it. The chat user's name is read when the post is sent, and if that fails, the post leaves it out and goes anyway.
- **Saving.** A rule is saved from the [rule form](#rule-forms). Slack names the user, and the form carries the channel. PullCue finds the user's links, and for each repository the rule names, old and new, finds the installation that covers it, reads its ID and current name, and calls the repository permission check, which is about the ID of each linked account. See [Questions about a person](#questions-about-a-person). It makes those calls for every repository at the same time, so that the user does not wait long, and at the same time asks whether the bot is in the rule's channel, with a limit of a second. The team is read after that, as the installation of the rule's repositories. If a change leaves the team as the rule was saved with it, organisation included and without regard to case, PullCue reads it by its stored ID and the ID of the organisation that owns the repositories. So the rule keeps its own team if the team or the organisation has been renamed, even if another team has the old name. If that team is secret and its slug is not the one stored, PullCue asks whether the user is in it. If they are not, the change is saved with the stored slug, because the rule, its note in the channel and the list would otherwise show the new name to people outside the team. Any other team is read by its organisation and slug. Whether the team is in the organisation that owns every repository is compared by ID.
- **Any linked account will do.** A user with several linked GitHub accounts may save a rule if, for each repository, one of their accounts can read it.
- **One message for a repository that cannot be used.** A repository that does not exist, that no installation covers, or that none of the user's accounts can read gets the same message, so that the form does not confirm that a private repository exists. The one exception is a repository a change keeps that no installation covers any more, below.
- **The checks on save**, beside that: an organisation; at least one repository, each a name in the organisation, or written `org/name` with the same organisation, and none named twice; a team written the same way, in the organisation that owns every repository, not for a repository owned by a personal account, and found on GitHub; no label in both lists; the card one of the three styles; each follow-up one of the five modes; and a channel the bot can post in. A refusal names each field at fault, and every check runs, so the user sees all of them at once, except that the repositories and team are not read without an organisation. Not being linked, a rule changed or deleted since it was read, a channel at its limit and running out of time are refusals of their own.
- **The note in the channel.** Once a rule is added, changed or deleted in the store, the service posts a small message in the rule's channel through `chat.Sender`, as [features.md](features.md#editing-channel-notifications) describes. It is posted in a goroutine of its own, with a limit of 10 seconds of its own, after the save and apart from it, so that the user sees the result without waiting for the note. A failed post is logged at Warn, with the rule's number and the channel, and is not tried again. The notes for a ping that was removed because [the user was deactivated](#when-links-are-removed), or the user group disabled, are posted in the same way. If several rules pinged them, the notes go one after another, a second apart, because Slack takes about one message a second in a channel. Two people who delete the same rule at the same moment can each be announced, since the store's delete does not say whether the rule was still there.
- **A time limit.** Adding, changing or deleting a rule, checks included, has 22 seconds, one figure for all its calls to GitHub. Most rules need three to five calls, one after another, so each may take several seconds. If the time runs out, the refusal says that GitHub did not answer in time, and the log says how long it took and what was being asked.
- **A delete is of the rule the user saw.** The service is given the version the list showed, and compares it before the checks and again after them, so a change that somebody else makes during the checks is not lost. The store's delete takes no version, so a change in the moment between that last read and the delete still is.
- **The limit of 5 rules** is checked first, from the store. The count and the save are two steps, so two people who add a rule at the same moment can leave a channel with 6.
- **Names and IDs.** A rule stores each repository's and the team's ID, which is what matching uses, and beside it the name as it was when the rule was saved, which is what the list shows. Opening the list reads only the store, so it cannot ask GitHub for current names. Saving a rule again stores the current names, the team's included, except a secret team's new name when the user is not in the team.
- **A change keeps the rule's channel.** A repository the rule already names, whether a change keeps it (the form still lists it by the name it was saved with), removes it, or the rule is deleted, is looked up by its stored ID, not its name: the installation that covers it with `GET /repositories/{id}/installation`, and the repository with `GET /repositories/{id}`. A rename therefore changes nothing, and nor does another repository taking the old name. A change that keeps a renamed repository stores its new name.
- **A stored repository that no installation covers.** Nobody can show they can read a repository that was deleted or left every installation, so without an exception a rule naming one could never be changed or deleted. When a change or a delete checks the repositories the stored rule names, it therefore skips the access check for one that GitHub definitely says is not covered: the installation lookup by its stored ID answers 404, or the installation it names answers 404 for the repository. Everything else is checked as for any save. The user must be linked and able to read the rule's other stored repositories. A repository an installation covers is checked even if the user cannot read it, whatever it is called now. An error, or running out of time, refuses the save. A repository moved to an account no installation covers is uncovered. The new version of the rule is checked like any other, so a change that keeps such a repository is refused on the repositories field with "<owner/name> is no longer available to PullCue. Remove it from the notification." Adding a rule is not affected.
- **Rules for a removed repository stay.** Removing a repository or an installation deletes its pull requests' records, not the rules that name it. Such a rule matches nothing.
- **Numbering.** A rule's number is its key, and no two rules ever have the same one, even after a rule is deleted. The rule counter holds the last number given. To add a rule, PullCue raises the counter with a Put with the version it read, reading it again on a conflict, and then creates the rule under the number that Put wrote. Two replicas adding at once therefore get different numbers, and a crash between the two writes only wastes a number. With no counter, as in a store whose rules were added before there was one, PullCue creates it holding one more than the highest number in use. If a rule already has the number the counter gives, it raises the counter again. Rules are therefore listed in the order they were added. Keys sort as text, so the list is sorted by number after it is read.
- **Numbers are not shown.** A rule's number is only how it is stored. It travels in the views' private metadata and button values and appears in the log, but the list, the form and their messages never show it.
- **Follow-ups.** Approval, another review being required, merge and close each queue an entry for every channel in the PR's record, whatever its rule says to do. The worker reads the rule when it comes to the entry, and acts on the mode the rule sets for the event. `message` posts a new message that names and links the PR. `thread` replies in the post's thread, and `thread_channel` sets the reply to show in the channel too. `emoji` adds each of the event's `PULLCUE_REACTIONS_` names. `none` does nothing. A channel that has no post of the PR gets no follow-up. Another review being required is an event of the rule's team, or of team 0 for a rule that names none, so it reaches only the posts whose rule names a team that has to review again. Its message has the rule's ping as the rule is now, and the others have none.
- **The state a post shows.** The card's icon comes from the PR's record and the post's rule: merged, closed, approved or, failing those, open. A post is approved when the PR has every review it needs, and, for a rule with a team, also when the team's approval is given and the PR is not a draft. Every entry for a channel that has a post brings it up to date first: if the shown record names another state than the PR has, the post is edited with `chat.update`. The whole message is built again, from the PR's record and the rule as they are now. A change of the state that leads to no follow-up, such as a PR reopened, queues an entry that does this alone.
- **When it is not known what a post shows.** Before an edit, the worker writes the state as `unknown` into the shown record, and after Slack has confirmed the edit, the new state. An edit whose answer is lost, and a copy that is killed after an edit, therefore leave `unknown`, which matches no PR, so the next entry for the channel edits the post. If no other entry comes, a webhook about the PR queues one, at most every 10 minutes.
- **An edit that Slack refuses,** for example because someone deleted the post, is logged. The follow-up is sent all the same, and the next entry for the channel tries the edit again.
- **The post's rule.** The shown record holds the number of the rule that made the post. Numbers are not given again and a rule keeps its channel, so the number names that rule for good, and it decides for the channel for as long as there is a post. If the rule has been deleted, the post gets no follow-ups and no edits, even if another rule now posts to the channel.
- **One channel does not hold up another.** Each has its own entries, and a failure in one does not stop the others. A reaction name Slack does not know is logged and left out, and the other reactions are added.

### The wait for labels

A rule that skips labels posts nothing until the labels a workflow adds are taken to be there, as [features.md](features.md#matching) says.

- **The time comes from GitHub.** It is a minute after the PR's `createdAt` or, if it was a draft, after its last `ReadyForReviewEvent`, both read with the PR. Every webhook, retry and copy of PullCue therefore works out the same time, and a PR that has been open for longer does not wait.
- **The wait is a record of its own.** If a rule that skips labels matches before that time, PullCue queues no post. It writes a wait record instead, unless there is one, before it saves the PR's record, and the webhook counts as handled. Nothing is held in memory, so a restart loses no post. Other rules post at once, except a later rule in the same channel, since the first that matches decides.
- **A timer ends it.** PullCue lists the wait records at startup and every 10 seconds. For each whose time has come, it makes [a pass](#the-pass) over the PR as a webhook would, reading it from GitHub, and tests the rules although nothing changed. Then it deletes the wait record. The end of the wait is in the record's key, so a wait that begins meanwhile, because a draft was marked ready again, is another record.
- **A failure is tried again** a minute later, for up to 24 hours after the wait ended. Then it is logged and given up.
- **Stopping PullCue** lets the PR in hand finish, for up to 40 seconds, and leaves the rest for the next start.

### The post-merge window

When a PR merges, PullCue writes the merge pointer. A `workflow_run` event is matched to a PR by looking up its head commit there. PullCue ignores the run if it started more than 24 hours after the merge, or more than a minute before it. A commit can have been on a branch of the same name before the merge, such as the `main` of a fork that is merged by a fast-forward, and the runs from then are not the merge's. The minute is there because the two times can be from different clocks of GitHub's. The comparison uses the run's own start time and not the clock, so a run that PullCue learns of late is judged as it would have been when it finished. Nothing is scheduled.

1. Only a `completed` run that concludes `failure`, `timed_out` or `startup_failure` counts, as for check runs. Anything else is ignored without reading the store.
2. The merge pointer for the commit gives the PR. If there is none, or if the PR's record does not say merged yet, there is nothing to do, and the next [round](#workflow-runs-after-a-merge) finds the run.
3. The PR's record gives the author, the base branch, the merge time and the labels, so nothing is read from GitHub. The run's branch must be the base branch. The run is added to the record, with its workflow, branch, commit and link.
4. The author must have the repository on with post-merge failures ticked, with the labels in the record, which are those the PR had when it merged. A run whose workflow name, the `name` of the webhook's `workflow_run`, matches one of their ignored workflows for the repository queues nothing, and the log has a DEBUG line `notification skipped`, whose `reason` is `the author ignores this workflow`.
5. An entry is queued for each destination of the author's that has not been told of the run. The DM's key holds the run's ID. A re-run keeps the ID, so a second attempt that fails tells nothing more.

The start is that of the run's latest attempt. So a run from before the merge that someone runs again after it counts, and one of the merge's that is run again more than a day later does not.

When an installation is deleted, or a repository is removed from one, PullCue deletes the records of their PRs by prefix, in this order: the waits for labels, the head and merge pointers, what the PRs' destinations have been shown, and the PR records. What the destinations have been shown is deleted once more at the end, for a record written in between. The PR records go after what belongs to them, because the [daily comparison](#what-has-gone) goes by them, and so finds a deletion that failed part-way. Entries about them that are still in the queue find no record, and are deleted when the worker comes to them. Each PR's record has a random value, which its entries and shown records carry too, so that what is left of a repository that is added again cannot be mistaken for something of the new records.

## The queue

A pass puts what is to be told in a queue in the store, and each copy of PullCue has a worker that takes it from there. So trouble with Slack never fails a webhook, and a message waits until Slack takes it. The code is `queue`, and it knows nothing of Slack. What it hands entries to is a delivery, and the Slack one, which writes the messages, is in `notify`.

These go through the queue: the personal notifications, the subscription offer, and the channel posts with their edits, replies and reactions. Answers to something a person has just done, the DMs that follow a link, the note of a changed rule and [alerts](#alerts) do not. They are sent directly.

### An entry

An entry is one event for one destination, which is one person's DMs or one channel. It holds the event, its key, the few facts that name it, such as the GitHub account, the rule, the reviewer, by the ID of their account, or the run, when it was queued, when it happened, and [GitHub's ID of the webhook](#the-logs-fields) that led to it, if one did, which is only for the log. It holds no text. The message is written when it is sent, from the PR's record as it is by then.

An entry is never changed. It is deleted when it is finished with, and not before, so a copy that stops loses nothing.

### Working a destination

The worker finds entries in two ways. A pass tells its own copy's worker what it has queued, so on an ordinary day a message goes out at once. Each worker also reads the whole queue at startup and every 15 seconds. That finds what a copy that has stopped left behind, and what has to be tried again.

1. **It takes the lease,** by writing its name and a time 3 minutes ahead into the destination's record, with the version it read. Of two copies that try, one write succeeds, so one copy at a time sends to a person or a channel.
2. **It lists the destination's entries,** and deletes those that are more than 24 hours old.
3. **It takes the first,** and decides [whether it is told](#whether-an-entry-is-told). One that is late waits, as [Late notifications](#late-notifications) says.
4. **It hands the entry to the delivery,** which has 60 seconds.
5. **It records what the destination was told** and shown, and then deletes the entry.
6. **It goes on with the next,** a second or more after the last new message, since Slack takes about one a second in a channel. When a listing is empty, it gives the lease up.

- **Entries go in order.** The key of an entry starts, after its destination, with the time its pass saved the PR's record, and that time only goes forward for a PR. So what happened to a PR is told in the order it happened. Entries about different PRs can be told in another order.
- **At most 8 destinations at once** are worked by a copy.
- **A lease lapses by itself,** 3 minutes after it was written, if its holder was killed. A job begins with at least 2 minutes of it left. The copies' clocks must agree to within a minute, or two of them can send the same message.
- **A record that cannot be read** stops nothing but what it is about. A damaged entry is logged and deleted, and an entry whose PR, rule or person has a damaged record counts as refused.

### Whether an entry is told

An entry can wait, so the worker decides again when it comes to it, from the records as they are by then:

1. **It is of the PR's present record.** If the PR has no record any more, or a new one, the entry is deleted.
2. **It is still wanted.** For a person, the link and the [settings](#peoples-settings) still ask for it. For a channel, the rule still exists, and for a first post it still matches.
3. **It has not been told.** Its event key is not in the destination's shown record.
4. **It is still true.** Reviews complete needs an open PR that is approved, changes requested an open PR whose reviewer still requests changes, checks failed an open PR on the same head commit with a failed check that was not told, a first post an open PR that is not a draft, and an approval or another review being required that it still stands. A close needs the PR to be closed. A merge and a failed workflow run stay true.

An entry for a channel that is not told for the last two reasons still brings the post's icon up to date. Then it is deleted, as an entry that was told is.

What came of an entry is a line in the log. Its message says it in words, and its `outcome` is one fixed word, which is the metrics' word where they count it too:

| `outcome` | Severity | When |
|---|---|---|
| `told` | INFO | The message was sent |
| `not_told` | INFO | It is no longer true or wanted. The `reason` says which |
| `nothing_to_tell` | DEBUG | There was nothing to send for it |
| `refused` | WARNING | Slack refused it, or PullCue could not build it |
| `refused` | ERROR | A record it needs cannot be read |
| `edit_refused`, `reaction_refused` | WARNING | Slack refused an edit or a reaction. What came of the rest of the entry has a line of its own |
| `expired` | ERROR | It could not be sent for 24 hours |

The line of a refused edit or reaction can come beside another line for the entry, such as `told` or `not_told`. If the edit was all there was to do, the metrics count the entry as `refused`.

Before that, `queued` and `skipped` are the DEBUG lines of [the pass](#the-pass).

### What a destination has been shown

For each PR and destination there is one shown record. It holds the event keys of what the destination was told, the state that a channel's post shows, the rule that made the post, and the notes of the delivery: the reference of the post or of the checks failed DM, whom the post mentions, so that an edit mentions the same, whether the message says that it is late, and whether the post is a list. Only the copy that holds the destination's lease writes it, and with its version.

### Sending once

- **A webhook that is repeated,** sent again or handled by two replicas, and a round that comes after a webhook was handled, find no difference between GitHub and the PR's record, or lose the save, and queue nothing. If an event is queued twice all the same, the worker finds its key in the shown record at the second, and deletes the entry.
- **An event that was never told can be told when it occurs again.** Its key is recorded only once the message has gone. A refused post is made at the next change on which its rule is tested, a request for changes that expired is told at the reviewer's next one, and a failed check at the next pass over the PR if it still fails.
- **A message can go twice in two cases,** and in no other while the copies' clocks agree. PullCue is killed after Slack took the message and before that is recorded. Or Slack takes a message and its answer is lost, in a timeout for example. PullCue cannot look for the message, since it has no scope that reads messages. In both cases the alternative is to risk losing it, and a duplicate was preferred. Such a message is tried again as [below](#when-a-message-is-not-taken), so if every answer is lost, it goes at every try.
- **To keep that to one message,** a job makes the calls that can be repeated without effect first, which are edits and reactions, and sends its one new message last. What an earlier try of a job got done is in the notes, and is not done again.

### When a message is not taken

[Sending messages](#sending-messages) says which of Slack's answers are refusals.

- **A refusal** ends the entry. It is logged and deleted, and nothing is recorded as told. The destination's other entries go on. A message that PullCue cannot build counts as refused, and so does a reaction that Slack refuses because the token lacks its scope.
- **Any other failure** leaves the entry where it is. The destination is tried again 10 seconds later, then after 20, 40, 80, 160, 320 and 640 seconds, and then every 15 minutes, each with up to a fifth more at random. A try that got something done starts the count again. Its other entries wait behind it, because such a failure would stop them too.
- **A wait that Slack asks for** with HTTP 429 is kept in the destination's record, for every copy. The copy that got it also makes no call of that method to anyone until it is over.
- **An entry is given up after 24 hours.** It is logged with the `outcome` `expired`.
- **When Slack takes nothing,** a copy does not try every destination. After three failed tries in a row it tries one at a time, 10 seconds apart at first and then twice as long each time, up to 2 minutes. It takes only a destination whose own wait is over. When few are waiting, the first try after Slack works again can therefore come up to 18 minutes later, which is 15 minutes and a fifth. At the first request that Slack takes, a message, an edit or a reaction, it tries everyone who is waiting. Slack's answers to PullCue's own messages alone decide this. `auth.test` is asked too, at most once a minute, but only to say in the log and on the status page what is wrong.
- **A failure of PullCue's own,** such as a store that cannot be reached, is tried again in the same way, and Slack is not blamed for it.

### Late notifications

After an outage, a message for every change that was missed would flood people and channels. An entry is late when it is handled more than 30 minutes after it happened, and the late entries of a destination are told together. It makes no difference whether PullCue was stopped, GitHub delivered late or Slack took no messages.

**When it happened** is, for a webhook, the time in its payload:

| Webhook | Time |
|---|---|
| `pull_request` | `pull_request.updated_at` |
| `pull_request_review`, for a review that was submitted | `review.submitted_at` |
| `status` | `updated_at` |
| `workflow_run` | `workflow_run.updated_at` |

For any other webhook, and if the payload gives none, it is the time PullCue received the webhook. A `check_run` is among those, although its payload has a `completed_at`: the app that reports the check sets that time, and it can be hours before the webhook. If GitHub delivers a `check_run` late by itself, PullCue therefore does not notice. For the end of a [wait for labels](#the-wait-for-labels) it is the time the wait was due to end. What a round finds is dated as [The round](#the-round) says, as a rule at the start of the last round that finished.

**Late entries are held while more are coming,** so that they can be told together. A destination whose oldest entry is late is left alone in two cases: an entry that was late when it was queued has been queued in the last 2 minutes, for anyone, or PullCue is behind. It is behind while the last finished round of an account began more than 30 minutes ago, not counting the accounts where the GitHub App is suspended, and until this copy has listed the installations. The destination is held for 10 minutes at most, counted from when its oldest entry was queued.

Then the entries at the front of the destination's line are handled as one job, up to the last that is late, and up to 30 PRs. An offer ends the job before it. Entries on time that stand between two late ones are in it, because a destination's entries go in order. Those after the last late one go out as on any day, and so do those after which no late one is still to be told:

- **A person** gets one DM. A checks failed DM that is there already for the same commit is edited first, since an edit notifies nobody, and its entry then counts as told. If one entry is left, the DM is the usual one, with "This notification is late because PullCue is catching up" in small print if the entry is late. If several are, it is a list with a line for each PR. The keys of the checks that a line stands for are recorded as told, and no DM is noted for the commit, because a line of a list cannot be edited. The next check that fails there has a DM of its own, which lists them all.
- **A channel** gets its posts brought up to date and the reactions of its rules. Then it gets one message for what is left: the first posts, and the follow-ups that their rules want as a reply or a new message. If one is left, it is sent as on any day, with the same small print if its own entry is late. If several are, it is a list, with a line for each PR. A first post shows the PR as it is, on its card or its line, so the PR's other entries in the job are told by it.
- **A list is the post of each PR that it shows for the first time.** Its reference is in the PR's shown record, with a note that it is a list and with no state. So a pass queues no entry to bring it up to date, and the delivery neither edits it nor adds a reaction. A later follow-up is a reply in its thread that names the PR, or a new message if the rule wants one. If that follow-up is late, it is a line of the next list, as for any other PR with a post.
- **An approval that a list says is told.** The line of a first post says "Approved" if the PR is approved when the list is sent. The keys of that approval are recorded as told, so its own entry, which may come behind the list and on time, sends nothing more.
- **A list has no card.** It is plain text, or sections if it is [too long for one text](#sending-messages).
- **If Slack refuses a list,** every entry in it is refused, for up to 30 PRs.
- **A message that says it is late** goes on saying so when it is edited.
- **The subscription offer** is never late, and is sent as on any day.

Three limits are accepted for now:

- **More than one late message for one outage.** A destination gets another when late entries come after the first message has gone, as when the first round takes longer than the 10 minutes, when more than 30 PRs are waiting, and when a subscription offer stands between two late ones.
- **Lateness belongs to the pass, not to the change.** PullCue reads the PR as it is, so whichever pass comes first handles every change. A change made during the outage is treated as on time if a webhook about the PR that is not late comes before the round. The other way round, a change made just before PullCue came back, or after it, counts as late if the round is the first to read it, because it dates all it finds at the start of the outage.
- **A PR that came and went.** One that was opened and then merged or closed during the outage is not in a channel's list, because the rules are tested only on an open PR.

### Stopping

When PullCue is told to stop, the worker begins no new job. The one in hand has 20 seconds more, and then the worker gives its leases up, so that another copy or the next start can go on at once. What is left in the queue waits there. In setup mode no worker runs.

## Asking GitHub what changed

GitHub does not send a webhook again when it fails, and it never makes some. So PullCue does not depend on them. Every 5 minutes, it asks GitHub which PRs changed in each account it serves, and makes [a pass](#the-pass) over those that differ from its own records. That is called a round. The webhooks are the fast way to hear of one change. What a webhook has told is on record by the time a round comes, so the round finds no difference.

An outage needs nothing of its own. A round asks about the 24 hours before the start of the last round that finished, so the first one after a stop of three hours asks about 27. It takes as long as it takes to read the PRs that changed, however many webhooks were missed.

A round goes by what is so when it asks. What came and went before that is told to nobody, such as a check that failed and has passed since. Something can also be missed, in the rare cases that [What PullCue can miss](#what-pullcue-can-miss) lists. That is accepted, because what matters is what people have to do at present. Approved: developer.

The code is `poll`. Slack is not part of this: a message that Slack did not take waits in [the queue](#the-queue).

### The round

A timer goes through the installations at startup and every 5 minutes. It makes the round of one after another, and begins with the one whose last finished round is the oldest. An installation that is suspended is passed over, and so is one whose calls to GitHub [have to wait](#what-stops-a-round). A round goes like this:

1. PullCue claims the round in the installation's [record of rounds](#the-record-of-rounds). If another round of it began less than 4 minutes ago (proposed), or another copy is making one, it is left out. That holds at a start too, so a PullCue that is back within 4 minutes of its last round makes the next one 5 minutes after it started.
2. It [searches GitHub](#the-question-to-github) for the PRs that were updated since a time.
3. It [compares each with its record](#what-a-round-does-with-a-pull-request), and makes a pass over those that differ: the one updated first at the front, and four at a time. Each has the 2 minutes that a webhook has.
4. Once every pass has had its turn, it asks for the [workflow runs](#workflow-runs-after-a-merge) on the merge commit of each PR that has merged.
5. Once a day, it looks for [repositories that have gone](#what-has-gone).
6. It writes into the record how the round ended. If it finished, the next one goes on from the start of this one.

- **What a round finds is dated** at the start of the last round that finished, because PullCue was up to date then. On an ordinary day that is 5 minutes before, so the notification is on time. After an outage of more than about 25 minutes it is [late](#late-notifications), like everything else that the first round finds. A PR that PullCue has no record of is dated at its own last update if that is earlier. So in a repository that has just joined the installation, most of what is found is late, and comes as one list.
- **It makes up for a webhook that failed.** If the pass stopped before it saved the PR's record, the record differs from GitHub's answer. If it stopped after that, the record owes entries.
- **A PR that changes while the round goes on** has a webhook of its own, or is found by the next round. Both passes read the same PR, and the second to save finds no difference.
- **A round that does not finish** leaves the start of the last finished round as it was, so the next one asks from the same time. The passes that were made are not made again, because their PRs' records are up to date.
- **Stopping PullCue** cuts the passes in hand short and begins no other. The round ends unfinished.
- **The log** has one line for each round. It is INFO if the round made a pass or found a failed workflow run, and DEBUG if nothing had changed. A round that did not finish is a WARNING, and one that a shutdown, an uninstall or another copy ended is INFO. What makes the rounds of an account wait, such as a rate limit, is logged once for each wait.

### The question to GitHub

PullCue asks GitHub's search, as the installation, with one GraphQL query: `user:<account> is:pr updated:>=<since> sort:updated-desc`. It covers all the repositories of the account, an organisation or a person. Each page has 100 PRs and costs one point of the installation's hourly GraphQL allowance.

- **How far back.** 24 hours before the start of the last finished round. The search can be behind, and a PR that it gives too late for one round is found by a later one. It never asks about more than 30 days, because the records of closed PRs are kept no longer, and never about the time before PullCue first saw the installation.
- **More than 100 PRs** are read by going on in time. The next call asks for those updated up to about the time that the last one reached. GitHub's cursor counts places in the list, and a PR that is updated between two calls would shift them. GitHub orders the results by its index, which can be behind the update time that it gives with them, so the time is the 6th earliest of the last 20 results, and two calls overlap by a few. The cursor is followed only where the time does not get earlier, as when a whole page was updated in one second.
- **If the search fails half-way,** or ten calls in a row give little that is new, the PRs that it has given are worked on all the same, and the round ends unfinished.
- **A PR that GitHub gives without its details** is left out. If GitHub gives more than about 1,000 PRs that were updated in one second, some of them can be missing. The log then has a warning, and the round can still finish, because the next one asks about the same 24 hours.
- **An installation on selected repositories.** The search also gives the PRs of the account's public repositories that the installation does not cover. So the round reads the installation's list of repositories and leaves out the PRs of any other. It does so in each round that has a PR to compare, and keeps nothing: a list from before could still have a repository that was taken out meanwhile. If the list cannot be read, the round makes no pass and ends unfinished.

### What a round does with a pull request

The first row that fits decides:

| GitHub's answer and PullCue's record | What the round does |
|---|---|
| The record owes entries to the queue | A pass |
| There is no record, and the PR was closed or merged before the last finished round began | Nothing. Someone commented on an old PR |
| The PR is closed or merged, and the record says the same | Nothing |
| There is no record, or the PR was updated after the time on the record, or its state or its head commit is another | A pass |
| The PR is open, and the number of failed checks is not that on the record | A pass, if the author is told of failed checks there |
| Anything else | Nothing |

- **The number of failed checks** is compared because a check that finishes does not change the time of the PR's last update. GitHub gives how many are in each state, and PullCue counts those that it [takes as failed](#checks-failed). If GitHub does not give the number, the rest is compared.
- **A pass for the number alone** ends before it asks GitHub if the author is not told of failed checks, or if the record has another head commit by then. If GitHub does not give the checks, the log has a warning, and the next round finds the same difference again.
- **What led to nothing is remembered.** A copy keeps in memory the answers for which there was nothing to do, and those for which it made a pass about the number of failed checks. It does not compare a PR again while GitHub's answer about it is the same. The memory is emptied once an hour. So a quiet round reads almost nothing from the store, and what the memory hides is found within the hour. An example is an author who has turned on notifications about failed checks since.
- **Before a PR with no record gets its pass,** GitHub is asked once more whether the installation covers the repository, if it is on selected repositories. The repository can leave while the round works, and its PRs would then look new.

### Workflow runs after a merge

A workflow that finishes changes nothing of the PR that led to it. So for each merged PR that the search gives and that PullCue has a record of, the round asks for the runs on its merge commit, and hands each that failed on as [its webhook would have been](#the-post-merge-window). A run that was told is on record by its ID, and is not told again.

- **When there is nothing new, the request is free.** A copy keeps in memory the `ETag` of GitHub's last answer for each merge commit, once every run in it has been handled. GitHub then answers 304 while nothing has changed, and does not count that against the hourly allowance.
- **An `ETag` lasts as long as the installation's token,** so about once an hour the runs are read again. A failed run that someone was not told of, because they had not linked then or because Slack refused the message, is told at that point. The answer for a commit with more than 100 runs is never kept.
- **The date** is the round's, as for anything it finds, or the end of the run if that is earlier.
- **The merge that was answered the longest ago comes first,** so that rounds that are cut short get to them all. A merge that the search has not given for an hour is forgotten.
- **Without the Actions permission,** the round asks for no more runs of that account after the first refusal, and finishes all the same. A warning in the log says so, once for each account since the start. GitHub sends no `workflow_run` webhook without the permission either.
- **On selected repositories,** GitHub is asked whether the installation still covers the repository before a run is handed on.

### What stops a round

| What happens | What PullCue does |
|---|---|
| GitHub refuses a call for a rate limit | Makes no round of that installation until the time GitHub names, or for a minute if that is longer. The minute doubles at each refusal in a row, up to 15 minutes |
| Less than a fifth of the installation's hourly calls is left, for the REST API or for GraphQL | Makes no round of that installation until the count starts again. The passes of webhooks need the rest |
| The installation is suspended | Makes no round of it until GitHub lists it as not suspended. If PullCue learns of the suspension from a call that GitHub refused, it waits at least 15 minutes. The next round goes on from the last that finished |
| The GitHub App was uninstalled there | Ends the round. See [What has gone](#what-has-gone) |
| One PR fails, at its pass or at its workflow runs | Does the others. The round ends unfinished, and the next one tries that PR again, whether or not the search still gives it |
| The same PR fails in a fifth round | Lets the round finish without it from then on, with an error in the log that names it. Each round goes on trying it. What it finds in the end is dated as in the round that failed first |
| The same PR has failed in 300 rounds, which takes 25 hours | Gives it up until it changes again, with a second error in the log |
| Another copy has taken the round over | Begins no other pass |

A rate limit, the fifth that is left for webhooks and a stop of PullCue do not count as a failure of a PR. What GitHub allows an installation is in the memory of the copy that heard it. Another copy, or the same one after a start, learns it from GitHub's next answer. The fifth is a proposal, and so are the numbers in the table.

### The record of rounds

There is one record for each installation, `polls/<installation>`. It holds:

- when PullCue first saw the installation, and the ID of the GitHub App it ran as;
- when the last finished round began and ended, and when the last round began;
- which copy of PullCue is making a round, and when it last said so;
- the PRs that fail, up to 1,000: each one's repository and number, the time at which what is found there is dated, and in how many rounds it has failed since when;
- when what is stored is next [compared](#what-has-gone) with what GitHub has.

A copy claims a round by writing its own random ID into the record, with the version it read, so of two copies that try, one succeeds. It renews the claim each minute. Another copy can take the round over 3 minutes after the last renewal. The copy that lost it finds that out before its next pass, and stops. If the clocks of two copies are 3 minutes or more apart, each takes over the other's rounds.

A record that is damaged is written over, as if the installation were new, with an error in the log.

#### The first round

An installation that has no record gets one that says that PullCue first saw it at that moment, and that a round finished then. So its first round comes 5 minutes later, and no round asks about anything from before. Otherwise a new PullCue would tell of all that changed the day before.

A store that PullCue 0.1.0 has used has no records of rounds. They are made at the first start of a later version, and go on from the time up to which 0.1.0 had caught up. 0.1.0 found out from GitHub's delivery log what it had missed. The catch-up record says how far it had read, and the records under `looks/` name the repositories that it had still to look at. The latter are deleted then. What 0.1.0 kept under `retries/` and `unmatched/` is not read, and the sweep removes it.

### What has gone

Nothing that GitHub lists shows what is no longer there. The webhook of a [removal](#installations) has the records deleted at once. If it was lost, the rounds find the removal within about a day:

- **Repositories.** 24 hours after the last comparison, at the end of a round, PullCue compares the repositories that it has PR records of with the installation's list. It asks GitHub about each that is not on the list, by its ID, which installation covers it, because the list can be behind. Only if the answer names no installation or another one are the records of its PRs deleted.
- **Installations.** For one that has a record of rounds and that PullCue does not serve, it asks GitHub for the installation by its ID, also once a day. If GitHub answers 404, everything about its PRs is deleted, and the record of rounds last.
- **An error deletes nothing.** The comparison is tried again 4 hours later. It has 5 minutes at most, and what it has not got to is left for the next one.
- **The uninstall webhook** deletes the records of the PRs, ends a round that is being made, and leaves the record of rounds, marked for a comparison. The next one deletes what a pass wrote after the webhook, and then the record.
- **Another GitHub App.** If the record was made while PullCue ran as another GitHub App, nothing is compared, because GitHub would say that none of it exists. A warning in the log says so.

### Showing that GitHub reaches PullCue

The [status page](#the-status-page) and the [alerts](#alerts) judge from GitHub's log of the webhooks it sent whether GitHub reaches PullCue. After a failure, the log would not change until something happens on GitHub. So at startup and every 15 minutes (proposed), PullCue reads the first page of the log, which has the 100 newest attempts. If the newest webhook was not accepted at any attempt, it asks GitHub to send that one again.

- **It asks every 15 minutes** for as long as that stays so, and makes no record of it. When the webhook arrives, it is handled like any other. As a rule a round has told by then what there was to tell.
- **Which webhooks count.** Those of the events that PullCue [uses](#webhook-events), and whose latest attempt PullCue did not answer with 400. It could not decode those, and sending them again cannot change that.
- **What counts as failed.** Any attempt that GitHub did not record as exactly `OK`: an error status, no answer within 10 seconds, or no connection. With nothing listening behind a proxy, GitHub records `502 ` with a trailing space, and with no connection at all `failed to connect to host`, also with code 502.
- **First start.** With no catch-up record, PullCue writes one, and waits a minute (proposed). By then a proxy or a load balancer should send webhooks to this copy, and not to the one in setup mode or to none. Then it asks for the webhooks that installing the GitHub App sent, `installation.created` and `installation_repositories.added`, because setup mode refused them. That tests the way from GitHub to PullCue without waiting for something to happen on GitHub. The record says that this is still to be done until it has succeeded.
- **No other webhook from before the first start is asked for.** One about a PR could send a notification long after the event.
- **Authentication.** These calls are made as the app, with the same signed token used to request installation tokens. They need no permission.

### What PullCue can miss

The webhook tells of each of these at once, if it arrives and its pass succeeds. The cases are for one that was lost.

| What happened | What is missed | Until |
|---|---|---|
| A check fails on a PR that nobody has changed for more than 24 hours. Someone ran it again, or it runs on a schedule | The failure | The next pass over the PR |
| A workflow run that a merge led to fails, more than 24 hours after the PR last changed | The failure | The PR changes again, for example by a comment |
| Between two rounds, one check of a commit passes and another fails, so that as many fail as before | The new failure | The next pass over the PR |
| A team was asked to review and is not asked any more, and no review of its members names it. GitHub names no [enterprise's team](#enterprise-teams) on a review | The team's post | The team is asked again |
| GitHub's search learns of a change more than 24 hours late | The change | The PR changes again |
| Something about a PR changes without moving the time of its last update. GitHub promises nothing about that time. Every kind of change that was tried moved it, but for a check that finishes | The change | The next pass over the PR |
| PullCue was stopped for more than 30 days | What changed before the last 30 | The PR changes again |
| A PR could not be read in 300 rounds | What changed there | The PR changes again. The log has an error that says so |

What came and went is not told either. A PR that was opened and merged between two rounds, with no webhook, is not posted in a channel.

**Slack events are not covered.** Slack has no log to read back. A slash command run or a form submitted while PullCue is stopped fails visibly, and the user tries again. A deactivation that PullCue missed is found by the [daily check for people who have left](#the-daily-check-for-people-who-have-left), and so is a member who left GitHub. Until then the DMs to a deactivated user fail, and a rule that pings them pings nobody.

## Running more than one copy

Several PullCue replicas can run against one store. They do not know about each other. There is no leader and no message between them. What only one of them may do at a time, it claims in the store first. GitHub's webhooks reach whichever replica the load balancer picks. Each replica opens its own Slack websocket, and Slack sends each event to one of them.

These rules make that safe, and each is described where it applies:

| Rule | Where |
|---|---|
| Anything that must happen once and is not in the queue is claimed with Create: a used linking state, the first message of alerts | [The flow](#the-flow), [Alerts](#what-a-check-does) |
| One copy at a time sends to a person or a channel. It holds a lease, which it takes with a write that carries the version it read, and it checks what the destination has been told before it tells it anything | [Working a destination](#working-a-destination), [Sending once](#sending-once) |
| One copy at a time makes a round of an installation. It claims the round with a write that carries the version it read, and renews the claim each minute. Another copy can take the round over 3 minutes after the last renewal | [The record of rounds](#the-record-of-rounds) |
| A record that is read, changed and written back is written with its version: a pull request, a destination, a shown record, a rule, the rule counter, a person, a person's repository, a record of rounds, the catch-up record, the people check, and an alert, whose message is claimed this way | [The pull request record](#the-pull-request-record), [Channel rules](#channel-rules), [Alerts](#what-a-check-does) |
| Nothing learned from an event is kept only in memory. PullCue holds no list of workspaces, and only recent ones of the installations: that of its last round, and one of up to 5 minutes, to answer who may sign in to the status page | [Installations](#installations), [Org-level installs](#org-level-installs), [Signing in](#signing-in) |
| Nothing is kept between the steps of a browser flow | [Signed values](#signed-values) |
| Nothing is kept between the steps of a Slack form. The replica that receives a submission holds it in memory while it checks and saves it, for up to 28 seconds. If that replica is killed, no other goes on with it | [Rule forms](#rule-forms), [App Home tab](#app-home-tab) |

What a replica does keep in memory is its own to keep: the configuration, the installation tokens, the GitHub App's registration and the Slack install model. Each replica works these out for itself. What the last reading of the queue found, and how Slack answered this copy's own messages, are in memory too. So are the installations as its last [round](#the-round) listed them, how many calls GitHub allows each of them, by which this copy's rounds wait, the answers that led to nothing, the `ETag`s of the [workflow runs](#workflow-runs-after-a-merge), the number of sign-ins to the status page in the last minute, and [what GitHub said](#signing-in) of who may see it. With alerts on, it also remembers that it has seen the bot in their channel and their first message sent, and its last failure to post. The status page shows the replica's start time, whether its own socket is connected, how its own messages go and that failure, with a note that says they are this copy's.

The timers need no leader either:

- **The rounds.** Every replica runs the timer, and leaves out a round that another is making or that began less than 4 minutes ago. So the search is made about as often as with one copy. What each remembers is its own, so a replica that did not make the last round reads each PR's record once, and pays once for each request about workflow runs.
- **Reading GitHub's delivery log.** A replica leaves it out on its timer if the catch-up record shows that it was read less than half the interval ago. Half, so that the replica's own previous reading, one interval ago, never counts, while replicas whose timers fall in the same half of an interval read it once between them. The one at startup is always made. If two replicas ask for the same webhook, the second to arrive finds nothing to do.
- **The sweep.** Two replicas deleting the same expired record is harmless.
- **The look for installations on other accounts.** Every replica looks. When two remove the same installation, GitHub accepts one call and answers the other 404, which counts as done. If it accepts both, the only effect is a second log line.
- **The end of a wait for labels.** Two replicas may end the same wait. Both can queue the post, and the channel is told once.
- **The [daily check for people who have left](#the-daily-check-for-people-who-have-left).** A replica leaves out a half that finished less than 24 hours ago, as the record says. Two replicas can still run the same half together. What one has removed the other does not find, and a ping's removal is written with the rule's version, so its channel gets one note.
- **The queue.** Every replica reads it. A replica leaves alone a destination that another has the lease of.
- **The check for alerts.** Every replica checks. One on its timer leaves the deployment's problems alone if another's check on its timer read them all less than half an interval ago, which only saves calls. One that cannot reach GitHub, or that has only just started, does not stop the others from reading. Two that find the same problem together make one message, since one of them claims it. Two that resolve the same alert together write the same text.

Two things still need a single replica:

- **The embedded file store.** Only one process can open the file.
- **Setup mode.** The setup page keeps in memory a new GitHub App's and a new Slack App's credentials, the states of the manifest flow and of the Slack App's install, the owner's account type, and what each half has done since PullCue started. What was done is also in the store, in [the setup progress](#the-setup-progress), which one copy at a time may write.

## Configuration and startup

### Loading configuration

One loader does all of this and produces one configuration structure:

1. It reads `settings.env` and `secrets.env` from the config directory, if they exist.
2. It lets variables in the process environment override them.
3. It resolves each `_FILE` variant by reading the named file.

The rest of PullCue does not know where a value came from or how PullCue is hosted. If TLS is configured, the certificate and key are read here too, once.

- **An invalid value stops PullCue,** with a message that names the variable and holds no part of the value. The one exception is a credential while the setup token is set: one that is set but cannot be used, such as a private key that does not parse, an app ID that is not a number, a `_FILE` that cannot be read or a variable set together with its `_FILE`, is kept beside the configuration as a problem on that variable. The setup page shows it as that half's reason.
- **The status page's address,** `PULLCUE_STATUS_LISTEN_ADDR`, must name a port. Its default is `127.0.0.1:8081`.
- **The metrics' address,** `PULLCUE_METRICS_LISTEN_ADDR`, must name a port if it is set. Unset, there is no [such port](#metrics).
- **`PULLCUE_STATUS_BEHIND_PROXY`** is `true` or `false`, the default. Anything else is an invalid value.
- **`PULLCUE_STATUS_GITHUB_TEAM`** is `*`, or an organisation and a team's slug around one slash, without spaces. PullCue refuses to start if it is set while `PULLCUE_STATUS_BEHIND_PROXY` is `true`. Whether the team exists is not checked at startup. The status page shows it.
- **The setup token** must be at least 20 characters, counted as characters, or PullCue names it and exits, in either mode.
- **Where alerts go,** `PULLCUE_ALERTS_TO`, is one Slack ID, whose first letter tells a channel from a user. Anything else stops PullCue, in setup mode too. Slack is not asked about the ID at startup. The first [check for alerts](#what-a-check-does) finds out whether PullCue can post there.
- **How the log is written,** `PULLCUE_LOG_FORMAT`, and the [least severe lines](#the-severity-of-a-log-line) it has, `PULLCUE_LOG_LEVEL`, are read by themselves before the rest, because the logger also reports what is wrong with the configuration. A file that cannot be read or parsed is passed over in that first reading, so set the format in the process environment to be sure that every failed start is JSON. A value that is neither `text` nor `json` stops PullCue, and is reported as text. So does a level other than `debug`, `info`, `warn` or `error`.
- **As JSON,** each line is an object on stdout, with the names that Google Cloud Logging reads: `severity`, whose values are `DEBUG`, `INFO`, `WARNING` and `ERROR`, `time` and `message`. The [other fields](#the-logs-fields) have the names they have in the text log. A duration is text, such as `1.5s`. What Go's own packages log, such as the HTTP server's errors, goes there too, as `WARNING`. Only a crash of the Go runtime and the usage text for a wrong flag go to stderr. `copy-store` prints for a person, and always writes text.
- **The version** is set by the release build, and is `dev` in any other build. `pullcue --version` prints it and exits before reading anything. PullCue logs it on its first line, `PullCue is starting, configuration loaded`, and the status page shows it.

### The severity of a log line

| Severity | What it is for |
|---|---|
| DEBUG | Developing PullCue: a line for every webhook, for every request from Slack, and for every notification that is queued, or that someone's settings leave out. It is off by default, and nobody who runs PullCue should need it. A page of the docs never sends anyone to a DEBUG line |
| INFO | What PullCue and people did. That includes saying no to someone: a form that was refused, or a sign-in that was given up, is a person's doing and no fault |
| WARNING | Something unusual, after which PullCue carries on or tries again |
| ERROR | Something is broken, so PullCue could not do what it was asked |

- **A line's message is constant and can be understood by itself.** What differs from one line to the next is in the fields: `outcome` holds one of a few fixed words, and `reason` an explanation.
- **What PullCue's own stop cuts short is no failure.** A [round](#the-round) says so in one INFO line, and any other timer's run in a DEBUG line. `PullCue is shutting down` and `PullCue has stopped` are logged once, however many ports there are.
- **Nothing reads the log.** The metrics and the alerts count for themselves, so the level changes neither.

### The log's fields

A field's name means the same on every line that has it, in the text log and in JSON, so that one filter finds everything about a pull request, a repository or a person. A new line uses these names, and does not give one of them another meaning. No field is a group with fields of its own.

| Field | What it holds |
|---|---|
| `component` | The [part of PullCue](#the-component-of-a-log-line) that wrote the line |
| `installation`, `account` | The ID of an installation of the GitHub App, and the organisation or person whose account it is on |
| `repository`, `repository_id` | The repository's name as `owner/name`, and its ID. A line has the ID alone where the name is not at hand |
| `pr` | The pull request's number |
| `github_user_id`, `github_login` | A person's GitHub account. The line of a webhook has `author_id` and `author`, or `member_id` and `member`, for the account that has that part in it |
| `chat_user`, `user_group`, `channel`, `workspace` | The Slack IDs of a person, a user group, a channel and a workspace |
| `github_delivery` | GitHub's ID of a webhook, which the GitHub App's **Recent Deliveries** shows. A webhook that is sent again keeps it. The lines about a notification have that of the webhook that led to the notification, so one filter finds all that came of a webhook, and at the level `debug` the webhook too. A post made at the end of a wait for labels has that of the webhook that began the wait, and what a [round](#asking-github-what-changed) finds has none, because no webhook led to it |
| `event`, `action` | A webhook's event and its action |
| `delivery` | The way a notification goes to people, which is `slack`. The metrics have it as a label |
| `key` | What a notification tells: its [event key](#records-and-keys), or the event if its entry has none in the queue, as for `changes_requested` and `checks_failed` |
| `to` | Where a notification goes: a channel, or a person's direct messages |
| `alert` | The name of an [alert](#alerts) |
| `outcome`, `reason`, `err` | What came of something, in one fixed word, why, and the error behind it |
| `step`, `fields` | The step of [linking an account](#identity-linking) that a request was at, and the fields at fault in a form that was refused |
| `duration` | How long something took |
| `since` | On the line of a round, the time since which it asked for changes. On another line, since when something has been going on |
| `until`, `retry_at`, `next_in` | The time at which a wait ends, the time of the next try, and how long it is until then |
| `found`, `passes`, `runs`, `failed` | What a [round](#the-round) did, in numbers: the pull requests that GitHub's search gave, the passes it made, the failed workflow runs that PullCue had not known of, and the pull requests at which it failed |
| `left_out`, `crowded_seconds` | What GitHub's search may not have given a round: the pull requests that came without their details, and the seconds in which too many were updated |
| `attempts`, `asked` | How many attempts of GitHub's log PullCue read, and how many webhooks it asked GitHub to send again |
| `attempt_id`, `attempt_status` | Of a webhook that is asked for again: the ID of the attempt that GitHub is to repeat, and how GitHub recorded that attempt |
| `status` | The HTTP status that PullCue answered |

### Startup validation

PullCue checks both apps before it listens, each check limited to 30 seconds. A check is a function in `githubapp` or `slackapp` that returns what it found as a value rather than logging it. Normal startup logs the value, the setup page shows it as a half's state, the status page draws its own each time, and the [check for alerts](#what-a-check-does) makes its own. A half is checked only when all its variables are set and usable. What the checks find never decides [the mode](#which-mode). Where a check below makes PullCue exit, or start with a warning, that is without the setup token. In setup mode the same finding is a reason on the setup page and in the log.

- **GitHub.** PullCue authenticates as the app and reads back its registration. It compares the permissions and events against what this release expects and reports any mismatch on the status page and in logs. This catches hand-edited registrations and permissions that a newer release needs but that have not been granted. A higher level than needed, or an extra permission, is a warning of its own in the log, in setup mode too, on the status page and on [the setup home](#the-state-of-each-half), because whoever got hold of the credentials could use it. PullCue starts and works all the same, and there is no alert. An extra event is not reported. The webhook and callback addresses are not compared, because GitHub's answer does not hold the webhook's. If GitHub refuses the app's credentials, PullCue exits with an error. GitHub refuses them with 401 when the private key is not the app's, and with 404 when the app ID names no app, mistyped or deleted, and the error says which. Any other failure, such as no answer, a server error or a rate limit, is not a refusal: PullCue logs a warning and starts anyway.
- **A public app.** `GET /app` does not say whether an app is public, so PullCue asks for it by its slug without credentials. GitHub answers 404 for a private app and shows a public one, as checked on 2026-12-18 with PullCue's development app and a well-known public app. An app that has been switched from one to the other has not been tried, nor has GitHub Enterprise Server. If the app is public, PullCue logs a warning, in setup mode too, and starts. The status page and [the setup home](#the-state-of-each-half) show the same warning. Any other answer, or none within 3 seconds, is logged as information and is not a warning. GitHub allows 60 calls an hour without credentials from one IP address, and every other program behind the same address uses the same 60. The check for alerts asks each time, every 5 minutes, which is 12 calls an hour. Copies of PullCue share those checks, but while a fact could not be read each copy makes its own, so five copies or more behind one address can then use up the 60. The status page and the setup page use GitHub's answer that the app is private for 15 minutes, the check's answer included, so that views of the page do not use the calls up. An app that was public is asked about each time, so that the warning goes as soon as the app is made private. While the `github-public` alert is open, the status page asks each time too, since another copy of PullCue may have raised it after this copy's answer, which would leave it off the page. When GitHub refuses for its rate limit, answering 429, or 403 with no calls left or a time to try again, its last answer that the app is public stands, and the warning with it. A last answer that the app is private does not stand, so that an old answer never clears an alert that another copy of PullCue raised. PullCue then carries on, but until GitHub allows calls again it cannot tell that the app is public, and the `github-public` alert is neither raised nor cleared. Each process keeps its own answer, and a start asks again. An enterprise-owned app is not checked.
- **GitHub's installations.** While the setup token is set, the check also lists the installations and counts each one's repositories, up to eight at a time, for the setup page. Without the token it reads only the registration, so that a deployment with many installations does not wait for the counts before it listens.
- **Slack.** PullCue calls `auth.test` with the bot token to work out the install model, `bots.info` for the app's ID, and `apps.connections.open` to check the app-level token. If Slack refuses either token, PullCue exits with an error that says what is likely wrong, such as the two tokens swapped. If Slack cannot be reached, it logs a warning and starts anyway. A bot token without a scope this release needs, or two tokens of different Slack Apps, is logged as a warning. The two Slack Apps can be compared only if `bots.info` answers, which it has not done for an org-level install.
- **What the Slack check rests on.** Two of its findings come from Slack behaviour that its documentation does not describe, as [Methods and events](#methods-and-events) says: the bot's scopes, from the `X-OAuth-Scopes` header of `auth.test`, and the app-level token's app, from `auth.test` called with that token. The scopes are compared only when the header is there, and the two apps only when both IDs are known, so a change on Slack's side leaves the check silent, not wrong. Swapped tokens are recognised from Slack's answers: `not_allowed_token_type` for the bot token in the app-level token's place, and an `auth.test` answer with an `app_id` and no user for the reverse.
- **A healthy start** logs, among other lines and in this order, `PullCue is starting, configuration loaded`, `GitHub App checked, it has every permission that PullCue needs`, `Slack App checked, bot token accepted`, `web server is listening` and `Slack socket connected`. It logs no warning, with two exceptions: the status page's address is [not loopback](#the-status-page), or Slack refuses `bots.info` to an [org-level install](#org-level-installs). A test compares the five messages with [verify.md](installation/verify.md#2-read-the-log).

### The component of a log line

A line's `component` names the part of PullCue that wrote it, in the text log and in JSON, so that one filter finds everything that part logged. A running PullCue has one logger, which `main` makes. `app` hands it to each object with the object's component added. Most components are named after their package.

| Component | What logs under it |
|---|---|
| `webhooks` | Receiving webhooks from GitHub |
| `pass` | Deciding what a change of a pull request leads to, and queuing it. The [waits for labels](#the-wait-for-labels) |
| `queue` | Sending what is queued: what came of each notification, a refusal by Slack included, and the tries that failed |
| `notify` | Showing a notification in Slack: an edit or a reaction that Slack refused, and what the message had to leave out |
| `poll` | [Asking GitHub what changed](#asking-github-what-changed): how each round ended, the pull requests that fail, why the rounds of an account wait, what is deleted because it has gone, and an account where the GitHub App may not read workflow runs |
| `catchup` | Reading GitHub's log of webhooks, and asking for one again to [show that GitHub reaches PullCue](#showing-that-github-reaches-pullcue) |
| `rules` | Checks and saves of a channel rule that failed, announcements in its channel that could not be sent, and pings removed. What people do to rules is under `slackui` |
| `settings` | Checks and saves of a subscription that failed. What people choose is under `slackui` |
| `linking` | Each step of linking an account, and links that PullCue removes |
| `slackui` | The commands, the forms and the Home tab in Slack, with what people saved, changed and deleted there |
| `socket` | The connection to Slack and the requests that arrive on it |
| `peopleleft` | [The daily check for people who have left](#the-daily-check-for-people-who-have-left) |
| `uninstall` | Removing the GitHub App from accounts that do not own it |
| `alerts` | [Alerts](#alerts) |
| `signin` | Signing in to the status page |
| `store` | Opening the data store, calls to it, the check of its format and the sweep of expired records |
| `setup` | The setup page |
| `http` | What Go's HTTP server logs, such as a failed TLS handshake |

- **The lines that `app` itself writes about starting and stopping have no component:** what the configuration and the startup checks gave, the addresses PullCue listens on, and the shutdown. The other parts' lines from that time have theirs, such as `socket` for `Slack socket connected`. What stops PullCue is logged by `main`, and has none either.
- **A timer's failure** has the component whose work failed, and not one for the timers.
- **`copy-store`** writes for a person, and its lines have no component.

## Setup mode

Setup mode serves the setup page, where the GitHub App and the Slack App are created, or the tokens of a Slack App made by hand are checked. What the person installing sees is in [installation/](installation/index.md), and the reasons behind it are in [install-design.md](install-design.md).

### Which mode

The setup token alone decides the mode when PullCue starts:

- **A setup token.** PullCue runs in setup mode, whatever else is configured, a complete and working configuration included.
- **No setup token.** PullCue runs normally. Every variable must be set and usable, and GitHub and Slack must accept the credentials. Otherwise PullCue names the variables, or says what was refused, and exits. A service that cannot be reached has refused nothing, and a registration that lacks a permission or event is not a refusal either: PullCue then starts and warns.
- **Not set** means absent, set to nothing, or a `_FILE` that names an empty file.
- **The base URL** is needed in both modes. Without it, PullCue names `PULLCUE_BASE_URL` and exits.

So leaving setup mode is removing the token and restarting, and a deployment that works goes back to the setup page by setting one.

In setup mode PullCue logs `PullCue is in setup mode` with the setup page's address, each half's state and the reason, `PULLCUE_SETUP_TOKEN is set`, whether the data store is `open` or `not open`, and a warning for each reason a half is wrong.

### What setup mode serves

Setup mode serves the paths [HTTP paths](#http-paths) gives it and nothing else. It opens [the data store](#the-data-store-in-setup-mode), writes one record to it, [the setup progress](#the-setup-progress), starts no socket and runs none of normal mode's timers. Its one timer drops [the credentials it holds](#the-manifest-flow).

- **Webhooks are answered 503,** so that GitHub records a failure. After a normal start of a store that has been used before, the first [round](#asking-github-what-changed) finds what changed meanwhile, as after any stop. Before the first normal start of a new install there is nothing to find, and PullCue asks only for the webhooks that installing the GitHub App sent, as **First start** says [there](#showing-that-github-reaches-pullcue).
- **`/github/connect`** answers a page saying PullCue is being set up, with 503.
- **`/github/installed`** redirects to `/setup/github/installed`, which says where the app created in this run is installed. The redirect carries no parameter on.
- **`/status` is not served,** and its port is not opened. Much of what it shows comes from the records in the store, which may not be open, and from the socket, which setup mode does not start.
- **`/healthz` answers 200,** as in normal mode. Setup mode is a state someone asked for, not a fault.
- **The pages' assets.** `/setup/assets/` serves the PullCue icon, which every setup page shows beside its title, except a screen that ends a half, which shows a happy face there instead, the favicon, which every setup page links, `setup.js`, the one script, which every setup page loads, `github-icon.png`, the image to upload as the GitHub App's logo, `slack-icon.png`, the Slack App's icon, for adding it by hand, and two screenshots of the Slack App's settings, the App-Level Tokens section and the Install App page, which `/setup/slack/manual` shows. The icons and the screenshots come from the repository's `assets/` folder and the script from the setup package, both built into the binary, and only the names on a fixed list are served: any other answers 404. They need no sign-in, since the sign-in form uses them and none is a secret, and are sent with their content type, `X-Content-Type-Options: nosniff`, a content security policy of `default-src 'none'; frame-ancestors 'none'`, `Cache-Control: no-cache` and an `ETag` made from the content. So a browser asks each time whether its copy is still the one served, and gets a 304 without the content if it is: a page of a new version of PullCue never runs the old version's script. Normal mode serves no path under `/setup`, so its `/github/installed` page uses none of them.
- **One copy.** The setup pages keep their state in memory, below, so they assume they are the only copy.

### The data store in setup mode

PullCue opens the store that `PULLCUE_STORE_URL` names with the same call in both modes: in setup mode after the startup checks, and otherwise before them. Without the setup token, a store that cannot be opened stops PullCue. In setup mode PullCue logs `the data store could not be opened, and setup goes on without it`, with the store's name and the reason, and carries on.

- **The setup home has a section for it,** "Data store", below the two cards. It says "Working" and names the store: the file by its absolute path, the Firestore database and its project, the Postgres database with its server and user, or memory. For a file it adds that the file has to be on a disk that is kept when PullCue is restarted or upgraded. Or it says "Cannot be opened", with the same reason as the log. In each case it links to the install page's section on changing to another store.
- **It is tried again each time the home is drawn** while it is not open, after the checks of the halves and within the 15 seconds they share. It is tried too when "I have saved it" is clicked on a page from before a restart, so that the click is not lost. If the time runs out, the home gives the reason of the try before. PullCue logs `the data store is open now` when a later try succeeds.
- **One try at a time.** Two pages drawn at once wait for the same try, because a second open of a bbolt file in one process fails. A page stops waiting when its time runs out, and the start after 30 seconds. The try goes on, since getting a token from Google cannot be interrupted, and the store is open if it succeeds. In setup mode each request for a token is limited to 10 seconds, so that a token service that does not answer is given as the reason.
- **Opening it has the effects it has in normal mode.** The file is created if there is none, and locked until PullCue stops. With Firestore, one document is written and deleted. With Postgres, the table is created if there is none and PullCue may create it.

### The setup progress

The setup page keeps what was done on it in the data store, in the one record `setup/progress`, so that a restart does not lose it. [Records and keys](#records-and-keys) lists what it holds. It holds facts, such as that a GitHub App was created and when, and never a secret: no credential, token, code or state, and no text that GitHub or Slack sent other than a name. A failure is kept as a fact too, without its reason. A test in `records` fixes the fields the record may have, and one in `app` goes through both halves and searches the store after every step for each secret it knows.

| When | What changes |
|---|---|
| GitHub hands back a new app | The GitHub App is replaced by the new one, and a sign of one that could not be checked is forgotten. The one before it becomes the newest of the earlier apps, unless GitHub has said that it knows no such app. Five are kept. If the record cannot be read at that time, this is done once it can be |
| GitHub says it knows no such app, to a call made as an earlier one | That one is marked as deleted |
| "I have saved it", for the block of an app created here, also on a page from before a restart | That app's secrets are marked as saved |
| An install check of the new GitHub App reaches GitHub | The accounts it is installed on, and the time of the check. If GitHub knows no such app, only that it was deleted, until a later check finds it |
| A signed-in browser reaches `/setup/github/installed` with no app created in this run | The time, as a sign of an app that PullCue cannot check |
| "I have saved it", at the end of `/setup/github/manual` | The same |
| Slack creates a Slack App | The Slack App is replaced by the new one, and a check by hand is forgotten |
| The Slack App is installed | When, where its bot connects, and whether the check of its tokens passed, found a problem or could not be made. A check by hand is forgotten |
| A check of two tokens typed in by hand passes | The check by hand is replaced |
| "I have saved it", for the block of that check | The check's secrets are marked as saved, if the page was of the same Slack App |

- **Each change writes the whole record,** with no version check, since setup mode runs as one copy. Writes are made one at a time, each with the latest picture.
- **A page waits for the write before it answers,** but for no more than 3 seconds, so that a store that stops answering does not hold setup up. The write goes on without the page, and is given up after 10 seconds, or later if it waits for a token from Google.
- **It is read when the store opens,** at the start or at a later try, and PullCue logs `read the setup progress that is kept in the data store`, with whether it holds anything of each half, as `github_kept` and `slack_kept`. Where this run has already changed something, what this run did stands, and the record gives the rest. The result is saved.
- **A failure is a warning,** `setup progress could not be read` or `setup progress could not be saved`, with the reason, and setup carries on from memory. The next change, or the next drawing of the home, tries again. PullCue does not write the record before it has read what is there. A record it cannot decode counts as none.
- **It lasts 30 days** after it was last written. Setup mode does not run the sweep, so it treats a record past that as none, and the sweep deletes it once PullCue runs normally. A normal start does not read it.

### The state of each half

The setup home, `/setup`, has a card for each half, GitHub and Slack, then the section on [the data store](#the-data-store-in-setup-mode), and no form of its own. Above the cards, a banner says that the server is in setup mode, and to remove or empty the setup token and restart PullCue when everything is ready. It is there whatever the halves' states are, and names neither. Each card leads to its half's first screen, `/setup/github` or `/setup/slack`. A half's variables and their check give it one of three states, which the log names too:

- **Not set up:** none of its variables is set.
- **Wrong,** with reasons: some variables are missing, and the reason names them; a variable is set but unusable; the service refused the credentials; the registration lacks what this release needs; or the service could not be reached. A check that could not reach the service, or that found the GitHub App public, could not tell, or found more permissions than needed, is made again: both halves' each time the home is drawn, and the GitHub half's each time `/setup/github` is drawn, for its notice that a GitHub App already exists, and each time `/setup/github/help` is drawn, for its link to the app's settings. All the calls to GitHub and Slack made while one of these pages is drawn, the check of an app created in this run included, share one limit of 15 seconds.
- **Working.** For GitHub: the app ID and private key are accepted, the registration has the permissions and events this release needs, and the installations are listed with their repository counts. An app installed nowhere is still working, with a line saying so. For Slack: `auth.test` accepts the bot token, `apps.connections.open` accepts the app-level token, and the checks of the scopes and of the two apps find nothing wrong.

The states are worked out from the checks made at startup. The GitHub half also has two states of its own run, from an app created from `/setup/github` since PullCue started:

- **In progress:** the app is not yet both saved, with "I have saved it", and installed. The card names the app, says what is left, and has the button **Continue**.
- **Finished here:** the app was saved and an install check found it installed at least once. The card says "Created and installed", and that what is left is to add the GitHub App's secrets to PullCue and restart it. The install check needs the app's key, which goes after the hour, so an app saved within the hour and not seen installed by then says "Created", and that what is left is to install it if that is not done, add its secrets to PullCue and restart.

An app whose block was never saved says, once the hour has passed, that the hour to save it has passed.

**An app deleted on GitHub.** While PullCue holds the key of the app created in this run, it can tell that the app was deleted: GitHub answers 404 to `GET /app` or `GET /app/installations`. The GitHub card is then drawn as if no app had been created in this run. With nothing stored it is the Not set up card, and its line is "PullCue example-org was deleted on GitHub. Create a new GitHub App here." Since PullCue still holds the deleted app, installing another one registered by hand does not change that, so the card also says to add that one's secrets to PullCue and restart it. "I have saved it" at the end of registering by hand does change it, as below. This is only a mark on the app. GitHub may not know an app it has only just created, so a 404 discards neither the app, its block nor its key, `/setup/github/secrets` still shows an unsaved block, and the next check that succeeds clears the mark. Any other failure, such as a 401, a 5xx or no connection, neither sets nor clears it. Once the key has gone after the hour, the last mark stays.

**A public GitHub App.** While a GitHub App is public, the setup home shows a red warning above everything else: that the app has no need to be public and should be private, and how to make it so, with a button to the app's settings on GitHub. It warns of the app created in this run, unless it was deleted on GitHub, and of the one the variables name. The first is asked about each time the home is drawn, though GitHub's answer that it is private is used for 15 minutes, as [at startup](#startup-validation). The second is asked about until GitHub says it is private. So the warning goes once the app is private. If GitHub cannot be reached, or does not say whether the app is public, its last answer stands. If it refuses the app's credentials, there is no warning. The warning of an app created in this run goes with its key, after the hour, when PullCue stops asking about the app. The check at the next start asks again.

**More permissions than needed.** When the app the variables name has more permissions than this release needs, the GitHub card says which, and how to take them away, whether the half is working or not, unless the card is about an app created in this run. The app is asked about each time the home is drawn, until they are gone. An app created in this run has exactly the permissions PullCue asked for, so its card has no such notice.

**Installed on another account.** When the app created in this run, or the one the variables name, is installed on an account that does not own it, its card and the screen `/setup/github/installed` say which account owns the app and which have it installed, ten at most by name, and that PullCue serves only the one that owns it. They give three ways out: to delete the app, correct `PULLCUE_GITHUB_OWNER`, restart and create the app again, to install it on its owner's account and make it private, or, for several organisations of an enterprise, to create one that the enterprise owns, with a link to `/setup/github/manual?kind=enterprise`. PullCue uninstalls nothing in setup mode, because the person may have meant any of them. Once it runs normally, it [does](#uninstalling-from-other-accounts). The card also says so when `PULLCUE_GITHUB_OWNER` names another account than the one that owns the variables' app, as it can for an app registered by hand.

**An earlier GitHub App.** PullCue cannot delete an app, since GitHub has no call for it. So the setup home and the new app's `/setup/github/secrets` name each earlier app in [the setup progress](#the-setup-progress) that is not marked as deleted, with the day it was created and a link to its settings, except the one the stored variables name. While PullCue holds an earlier app's key, for an hour after the app was created, it asks `GET /app` as that app each time one of the two is drawn. If GitHub knows the app, the notice says that it still exists and to delete it. After the hour, or if GitHub does not answer, it says that PullCue cannot check whether it still exists. If GitHub answers 404, the notice goes.

**An app PullCue cannot check.** PullCue sees nothing of an app registered by hand. It has two signs of one, and keeps the time of the last. The first is "I have saved it" at the end of `/setup/github/manual`. The second is `/setup/github/installed`, where GitHub sends the browser after an install, shown to a signed-in browser while PullCue holds no app created in this run. That happens for an app created before a restart too. The redirect from `/github/installed`, which anyone can open, sets nothing. With nothing stored, and no app created in this run or in [the setup progress](#the-setup-progress) but one deleted on GitHub, the GitHub card then says "Created, not checked", and that what is left is to install the GitHub App and save its secrets if that is not done, then add the secrets to PullCue and restart it. With such an app that was not deleted, the card is the one of that app, with one more line that says so. It is not one of the half's states: the log and the checks still have it as not set up. Creating an app on the setup page clears it, and stored variables, working or wrong, decide the card instead.

The Slack half has these states of its own run, from a Slack App created from `/setup/slack` since PullCue started, and the last from a check:

- **In progress:** the Slack App is created, and not yet both installed and saved, with "I have saved it". The card names it, says where the bot connects once a check of its tokens has passed, or in a line that they did not pass or that Slack could not be reached to check them, and what is left: to install it, to save its secrets, or that the hour to do either has passed. It has the button **Continue**.
- **Finished here:** the Slack App is installed, the check of its tokens passed, and its block was saved. The card says "Created and installed", and that what is left is to delete the configuration token on Slack if that is not done, then add the Slack App's secrets to PullCue and restart it.
- **Installed, not checked:** the same, but Slack could not be reached to check the tokens. The card links to `/setup/slack/manual`, which can check them.
- **Installed, check not passed:** the same, but the check found a problem. The card gives the reasons.
- **Checked:** a check of two tokens on `/setup/slack/manual` passed. The card says "Checked", where the bot connects, that its secrets were marked as saved once they are, and that what is left is to add the Slack App's secrets to PullCue and restart it. When PullCue also holds a Slack App created in this run, deleting the configuration token comes first, as above.

Of a Slack App created here and a check, the later one decides the card: creating a Slack App, and installing one, forgets an earlier check, and a later check is shown in the Slack App's place. What PullCue holds of the Slack App is not changed by a check.

An app created in this run, unless it was deleted on GitHub, decides the GitHub card, and a Slack App created or a check that passed in this run the Slack card, whatever the variables' state. If they are wrong, their reasons follow, under "What PullCue has now is wrong:".

**After a restart.** While none of a half's variables is set, and nothing was done for it in this run, its card says what [the setup progress](#the-setup-progress) holds: that someone did the half, when, and what is left, so that nobody does it again while the block is on its way. Such a card never says "Working" and never has the green tick, because PullCue has no credentials to check the app with. Each day is in UTC. As in a run, the later of a Slack App and a check by hand decides the card.

| What was done | The card |
|---|---|
| A GitHub App created and its secrets marked as saved | Grey, "Created here on 18 December 2026". Where it was installed when PullCue last checked, or that PullCue did not see it installed, with a link to install it |
| A GitHub App created, its secrets never marked as saved | Amber, "Created, secrets not saved", with a link to what to do on [the help screen](#the-help-screen) |
| A GitHub App that GitHub then said it does not know | Not set up, as for one deleted in this run, unless there is a later sign of an app PullCue cannot check |
| A sign of an app PullCue cannot check | Grey, "Created, not checked", as in a run. Beside a GitHub App created before the restart and not deleted, it is one more line on that card |
| A Slack App installed and its secrets marked as saved | Grey, "Created and installed on 18 December 2026" if the check of its tokens passed. Otherwise "Installed, check not passed" or "Installed, not checked", with a link to `/setup/slack/manual` |
| A Slack App installed, its secrets never marked as saved | Amber, "Installed, secrets not saved" |
| A Slack App created and not installed | Amber, "In progress" |
| A check of two tokens on `/setup/slack/manual` passed | Grey, "Checked on 18 December 2026", and whether the secrets were marked as saved |

**The secrets of another app.** When the variables decide a card and their check says that they belong to another app than the one in the setup progress, the card has one more line. It names the one created here, with a link, and says to replace the secrets with its block or to delete it. PullCue has the GitHub App's ID from the variables, so the line is there whether GitHub accepted the credentials, refused them or knows no such app, as when the app in use was deleted to make way for the new one. Slack names the app only when it accepts the tokens. There is no such line when the service did not answer, or when the GitHub App created here was deleted.

What each card shows:

| State | The card |
|---|---|
| Not set up | An empty circle, a line, which says so if the GitHub App created here was deleted on GitHub, and the button **Set up the GitHub App** or **Set up the Slack App** |
| Created or installed and not checked, or check not passed, or done before a restart | A grey disc with a tick, the app's name, a line, or the reasons the check did not pass, what is left, with a link to the install guide's page on adding the secrets, and the small link **Start again** |
| In progress, or secrets not saved | An amber dot, the app's name, its installations or where the Slack bot connects, or a line on a check that did not pass, what is left, and **Continue**, or **Start again** after a restart |
| Finished here, or checked | A tick, the app's name and its installations or where the Slack bot connects, that the secrets of a check were marked as saved, then what is left, with a link to the install guide's page on adding the secrets, and the small link **Start again** |
| Working | A tick, and what the check found: the app's name and its installations, and that the client secret and the webhook secret are proven later, by the first account link and the first webhook; or where the Slack bot connects. Then **Start again** |
| Wrong | A cross, the reasons, and the button **Start again** |

An installation is written "Installed on https://github.com/example-org with 12 repositories available.", the account's page on GitHub as a link. **Start again** leads to the half's first screen. **Continue** leads to `/setup/github/secrets` until the block is saved, and to `/setup/github/install` after. For Slack it leads to `/setup/slack/install` until the Slack App is installed, and to `/setup/slack/secrets` after. An app's name, and the Slack bot's, are shown as a pill, and the app's links to the app on GitHub, or to its settings on Slack.

### Signing in

- **The form** takes the setup token, which is compared with the configured one as SHA-256 hashes, in constant time. A wrong token gets the form again with a line saying so, and 401.
- **The cookie,** `pullcue_setup`, is an expiry time and an HMAC-SHA256 of it under the setup token. It is `HttpOnly`, `SameSite=Lax`, has the path `/setup`, is `Secure` when the base URL is HTTPS, and lasts 12 hours. Nothing is kept on the server, so a restart signs nobody out, and a new setup token signs everybody out.
- **Every POST** must carry an `Origin` header equal to the base URL's origin, with the host in lower case and no default port, as browsers send it. Otherwise it is answered 403 and does nothing, and the log line names the `Origin` received.
- **Every page** is sent with `Cache-Control: no-store`, `Referrer-Policy: same-origin` (the same in a meta element), `X-Content-Type-Options: nosniff` and the content security policy `default-src 'none'; style-src 'unsafe-inline'; script-src 'self'; img-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'`: the stylesheet, inlined into each page, the script and images from PullCue's own address and no inline script, and forms posting to the same origin. The page that carries the button to create the GitHub App also allows that form's address on GitHub in `form-action`. The page that leads to installing the app also allows GitHub's web origin in `img-src`, for the icon GitHub generated for the app, which the browser loads from there. The `/github/installed` page of normal mode, which loads no script and shows no image, has the same policy without `script-src` and `img-src`. The referrer policy is `same-origin`, not `no-referrer`, because under `no-referrer` a browser sends `Origin: null` with every form's POST, even to its own origin, and the check above would refuse them all; `same-origin` still sends no referrer to GitHub, Slack or anywhere else, with a link or with the request for that icon.

### The manifest flow

The GitHub half's first screen, `/setup/github`, has a button that creates the GitHub App from a manifest.

1. **The owner's account.** GitHub's form has one address for an organisation, `<web>/organizations/<owner>/settings/apps/new`, and another for a personal account, `<web>/settings/apps/new`. `PULLCUE_GITHUB_OWNER` does not say which, so PullCue asks GitHub with `GET /users/{owner}`. That call is unauthenticated, and GitHub allows few of those, so the first answer is kept for the life of the process: the owner changes only with a restart, and an account never changes type. A failure is not kept, so the next drawing of the page asks again, and meanwhile a line stands in place of the button. `/setup/github/help` makes the same call, if there is no answer yet, when it links to the settings of an app in [the setup progress](#the-setup-progress).
2. **The form.** `/setup/github` offers a choice by how many organisations PullCue will watch. For one, or a personal account, it has the button of this flow. For several in an enterprise, it leads to [registering by hand](#registering-by-hand). Each drawing of the screen makes a fresh random state, kept in memory for an hour. The button is a form whose action is GitHub's address with the state in its query string, and whose one hidden field is the manifest.
3. **The manifest** names the app `PullCue <owner>`, with the homepage `https://pullcue.dev/`, the description "Tells you in Slack when a pull request needs your attention.", the same as the Slack App's, the webhook and callback addresses from the base URL, `redirect_url` the base URL followed by `/setup/github/created`, `setup_url` the base URL followed by `/github/installed`, `public` false, an active webhook, and the permissions and events of `githubapp.Spec`. A manifest cannot give the app a logo.
4. **The return.** GitHub sends the browser to `/setup/github/created` with a code and the state. PullCue takes the state out of memory first, so it works once, and refuses an unknown, used or expired one with a page and 400, without calling GitHub. It then exchanges the code. This needs no sign-in: the state, which only the signed-in page gave out, is enough, and a sign-in lost on the way must not waste the code, which GitHub takes once. It then compares the new app's owner with the account from step 1, by ID, because GitHub's form for a personal account creates the app under whichever account is signed in. If they differ, PullCue drops the credentials and answers with a page and 409 that names both accounts and says to delete the app and create it again as the right one. Otherwise it redirects to `/setup/github/secrets`, which does need the sign-in to show the block. A failed exchange gets a page with 502 that says to delete the half-made app, if any, and click the button again. An answer that names no owner is a failure too. So is one without a webhook secret, since PullCue could not check webhooks, and its page links to the app to delete.
5. **The block.** `/setup/github/secrets` shows the five values as a block, with Copy and Download buttons, and a form with a tick box and the button "I have saved it". The tick box is `required`, so a browser does not send the form until it is ticked, with no script; the handler does not read it, since the box guards against a slip and is not a check. The form names the app, and for any but the one held, as from a tab left open on an app since replaced, the handler drops nothing and redirects back to `/setup/github/secrets`, where the new app's block may still be unsaved. The screen shows the block until the button is pressed, or for one hour after the app was created, whichever comes first. After that it says which of the two happened, with a button on to installing once the block is saved. For the app held, "I have saved it" redirects to `/setup/github/install`. When PullCue restarted while the page was open, the button marks the app in [the setup progress](#the-setup-progress) as saved, if it is the form's, and redirects to the setup home.
6. **Installing.** `/setup/github/install` links to the app's install page, `<web>/apps/<slug>/installations/new`, in the same tab, since GitHub sends the person back. Before it, an optional step offers `/setup/assets/github-icon.png` to download and links to the app's settings, where it is uploaded and the badge background colour is set, both by hand. GitHub shows an app's logo small, inside a circle of that colour, which is white until it is set. So this image is the PullCue icon cropped closer, and the colour is that of its square, `#1F1B2D`. The screen shows the icon GitHub generated for the app, from `<web>/identicons/app/app/<slug>`, beside the image to upload. That address keeps serving the generated icon after a logo is uploaded. If that image does not load, its alternative text stands in its place. The setup home makes a check as the new app each time it is drawn, and its card lists the installations the check finds, such as "Installed on https://github.com/example-org with 12 repositories available." GitHub then sends the owner to `/github/installed`, which in setup mode reads no parameter, since anyone can forge the `installation_id` GitHub adds, and redirects to `/setup/github/installed`. The install screen's "Check the installation" leads there too.
7. **Installed.** `/setup/github/installed` reads no parameter either. Each time it is drawn it asks GitHub, as the new app, with `GET /app/installations`, and with `GET /app` if it has not read who owns the app, and then, as each installation that is not suspended and is on the account that owns the app, several at a time, with `GET /installation/repositories?per_page=100`, one call that gives the first 100 repositories and `total_count`. It does not follow the next page. For each installation it shows the line the card shows, the first 10 full names in a box, the rest of those read behind "more..." in a `details` element, and, past 100, how many more there are. Under them it says whether all repositories or selected ones were chosen, and links to the installation's page on GitHub, `<web>/organizations/<org>/settings/installations/<id>` for an organisation and `<web>/settings/installations/<id>` for a personal account, to change the selection. Then what is left, and **Finish**, to the setup home. With no installation it says the GitHub App is not installed yet and leads back to `/setup/github/install`. If the app is installed on an account that does not own it, the screen says so, as [the setup home does](#the-state-of-each-half), and that the GitHub App must be private, with a link to the install guide's troubleshooting page. When GitHub cannot be reached it gives the reason and a link that reloads the page. For an app [deleted on GitHub](#the-state-of-each-half) it says so, as the card does, with a link to `/setup/github` and no **Finish**. With no app held, as for an app registered by hand or after a restart, or once the app's key has gone after the hour, it asks GitHub nothing, shows no face, and says that the setup home will show what the GitHub App sees once PullCue has its secrets and has restarted. With no app held it also says, for someone registering an app by hand, to go back to the steps if its secrets are not saved, and keeps that an installation was made, which [the setup home's card](#the-state-of-each-half) then says. What it finds is kept for the setup home's card, as the home's own check is.
8. **No app held.** With no app created in this run, as after a restart, `/setup/github/secrets` and `/setup/github/install` say so and link to `/setup/github` and to [the help screen](#the-help-screen).
9. **A GitHub App already exists.** When an app was created in this run and not deleted on GitHub since, which `/setup/github` checks first as the setup home does, or the stored variables name one that GitHub has not said is unknown, or with none of them set, or with one that GitHub does not know, the setup progress has another that was not deleted, or the home's card says "Created, not checked", `/setup/github` puts a notice above the choice: delete the app first, or there will be two. It names the app when PullCue knows it, and links to its settings when PullCue knows its slug and its owner's kind: `<web>/organizations/<owner>/settings/apps/<slug>` for an organisation, `<web>/settings/apps/<slug>` for a personal account, and `<web>/enterprises/<enterprise>/settings/apps/<slug>` for an enterprise. For an app in the setup progress, the kind is that of the account `PULLCUE_GITHUB_OWNER` names, if it is the app's owner. Otherwise it gives the way there by hand. The button still works.

What is held, and for how long:

- **The five values** are held in memory only, from the exchange until "I have saved it" or one hour, whichever comes first.
- **After that,** only the app ID and the private key remain, inside the client that makes the install check, until one hour after the app was created. Then no credential remains.
- **The app's name, slug, owner and address,** whether its block was saved, what its last install check found, and whether GitHub last said it knows no such app, are kept until PullCue restarts, so that the setup home can show the half finished however long it takes to add the secrets to PullCue. None of them is a secret.
- **That there is a sign of an app PullCue cannot check** is kept in [the setup progress](#the-setup-progress), until an app is created from the page or the record expires.
- **A second app** created from the page replaces the first. Of the first, only the client that asks GitHub whether it still exists stays, until an hour after that app was created, and what [the setup progress](#the-setup-progress) holds of it. A failed exchange keeps what was held.
- **A timer drops them when the hour is over,** whether or not a page is drawn. Every drawing checks the hour too.
- **A restart loses everything held in memory,** states included. What was done is also in [the setup progress](#the-setup-progress), without any credential, and the card shows it while no GitHub variable is set. An owner who had not saved the block deletes the app and creates it again.

### Creating the Slack App

The Slack half's first screen, `/setup/slack`, creates the Slack App through Slack's API, with a configuration token that the person generates on Slack and pastes. Such a token belongs to one person and one workspace, lasts 12 hours, and can create, change and delete that person's Slack Apps there. A token of any workspace of an Enterprise Grid organisation can create a Slack App for the whole organisation. A Slack App that exists already goes [by hand](#the-slack-check).

1. **The form** posts the configuration token to `/setup/slack/create`, with the choice of one workspace or an organisation. Slack sends a browser back only to an HTTPS address, so without an HTTPS base URL a line stands in place of the form, and the link to the way by hand remains.
2. **Creating.** PullCue refuses an empty token, and one that starts `xoxe-`, `xoxb-`, `xapp-` or `xoxp-`, without a call. Otherwise it calls `apps.manifest.create`, with the token in the `Authorization` header, `generate_app_token` true, and the manifest of `slackapp.Spec` with one redirect address, the base URL followed by `/setup/slack/installed`. For an organisation, the manifest has `org_deploy_enabled` true, and nothing else differs. Slack's answer holds the Slack App's ID, its client ID and secret, an app-level token and the address of its install page, which must be on `https://slack.com`. The signing secret and the verification token in it are not read. PullCue then sends its icon, a file built into the binary, with `apps.icon.set` and the same token, since a manifest cannot name one. It waits 10 seconds at most. If that fails, a log line says why, setup goes on, and the last screen says how to add the icon by hand. Last, it redirects to `/setup/slack/install`. A failure to create the Slack App is answered with the form again, the choice kept and the box empty, under a sentence that says why. When the call may have reached Slack before it failed, the sentence says that a Slack App may exist all the same.
3. **Two clicks at once** make one Slack App: the second waits for the first, and has its outcome. The calls that create and install do not stop when the browser does, and each is limited to 15 seconds, the check of the tokens included.
4. **Installing.** `/setup/slack/install` links to Slack's install page, in the same tab, with the redirect address and a state. Each drawing makes a fresh random state, kept in memory for an hour. GitHub's states and Slack's are kept apart, so that neither passes for the other. For an organisation, the screen says what to choose on Slack's page.
5. **The return.** Slack sends the browser to `/setup/slack/installed` with a code and the state. Unlike [GitHub's](#the-manifest-flow), this return needs the sign-in, since a lost code costs one more click: a signed-out browser gets the sign-in form, and the state stays good. PullCue takes the state out of memory, so it works once, and refuses an unknown, used or expired one with 400. A return after the Slack App is installed, as a second click on the button gives, leads to `/setup/slack/secrets`. Otherwise it exchanges the code for the bot token with `oauth.v2.access`. If the Slack App was made for an organisation and `is_enterprise_install` in the answer is not true, the person picked a workspace on Slack's page: the bot token is dropped, and a page says so and leads back to `/setup/slack/install`. When the install is the right one, PullCue checks both tokens as [the Slack check](#the-slack-check) does, and redirects to `/setup/slack/secrets`, with no referrer, since the address holds the code. Cancelling on Slack, another error from Slack and a failed exchange, with 502, each get a page that leads back to `/setup/slack/install`.
6. **The block.** `/setup/slack/secrets` shows where the bot connects, the two tokens as a block, what is left, deleting the configuration token first, that `/pullcue` does not answer until setup mode is over, and a form with a tick box and "I have saved it", as the GitHub App's does. That posts to `/setup/slack/saved`, which drops both tokens and redirects back, to the same screen saying the secrets were saved. The form names the Slack App, so that a tab left open on one since replaced drops nothing, and with none installed nothing changes either. A page from before a restart works as the GitHub App's does. If the check of the tokens did not pass, the screen gives the reasons above the block and still shows it, and keeps them once the block is saved. If Slack could not be reached for the check, it says that the tokens were not checked, and links to the way by hand, which can check them.
7. **A Slack App already exists.** When Slack created one but its answer lacked what the install needs, until a later creation succeeds, or when one was created in this run, a check of two tokens passed in this run, the setup progress has either, or any Slack variable is set, `/setup/slack` shows a notice above the form: delete it first, or there will be two with the same command. It links to the settings of one whose ID is known, `https://api.slack.com/apps/<app ID>`, the unfinished one first, and otherwise to Slack's list. The setup progress counts only while no Slack variable is set. The form still works.

What is held, and for how long:

- **The configuration token** is held for the two calls that use it. It is in no field, answer, address or log line, and the form never has it filled in.
- **The client ID and secret** are held until the bot token arrives, or for one hour after the Slack App was created.
- **The app-level token and the bot token** are held until "I have saved it", or for one hour after the install. Until the install, the app-level token goes with the client secret. The hour starts again at the install, so that a slow approval does not shorten the time to save.
- **The Slack App's ID and workspace,** whether it was made for an organisation, whether it was installed and saved, where its bot connects and why a check of its tokens did not pass, are kept until PullCue restarts. None of them is a secret.
- **A second Slack App** created from the page replaces the first, whose states are dropped. A failed creation keeps what was held. PullCue never deletes a Slack App.
- **A timer drops the secrets when their hour is over,** as for the GitHub App. A restart loses everything held in memory, but not [the setup progress](#the-setup-progress). The person then finishes by hand with the Slack App that exists, or deletes it and starts again.

### The blocks

- **GitHub's** is five lines, in this order: `PULLCUE_GITHUB_APP_ID`, `PULLCUE_GITHUB_CLIENT_ID`, `PULLCUE_GITHUB_CLIENT_SECRET`, `PULLCUE_GITHUB_PRIVATE_KEY` and `PULLCUE_GITHUB_WEBHOOK_SECRET`. The private key is the PEM GitHub gave, base64-encoded on one line.
- **Slack's** is two lines, `PULLCUE_SLACK_BOT_TOKEN` and `PULLCUE_SLACK_APP_TOKEN`.
- **Each line** is `KEY=value` and ends with a line feed, so a block can be appended to `secrets.env` as it is.
- **Download** is a link to a `data:` address with a `download` attribute naming `pullcue-github-secrets.env` or `pullcue-slack-secrets.env`, styled as a button. No path of PullCue's serves a secret, and it needs no script. Safari on an iPhone does not save a file from a `data:` address, so the script puts a `blob:` address with the same bytes in its place. That address ends with the page, and the script ends it sooner when it empties the page. The names hold no app's name, so that the install guide's commands work as written.
- **Copy** copies the block to the clipboard. It is the one part of a block that needs the script, so without the script, or where the browser offers no clipboard, which needs HTTPS or `localhost`, it is not shown.
- **Only three responses carry a secret:** `/setup/github/secrets` and `/setup/slack/secrets` while they show a block, and the answer to a Slack check that passes. No credential reaches a log line, an error message, a URL or a cookie, and neither the code nor a state is logged.
- **The script.** The setup pages load one script, `setup.js`, from `/setup/assets/`, and hold no script of their own, in an element or an attribute. It finds what to do from attributes. An element marked `data-needs-script` is drawn `hidden`, and the script shows it. A button with `data-copy` copies the text of the element it names, and reads "Copied" for two seconds. A button with `data-show` switches the box it names between hidden and shown text. A browser may keep a page as it was left, in spite of `no-store`, and show it again on **Back**. So a box with `data-clear`, as the boxes for the setup token and the Slack tokens have, is emptied when the browser leaves the page, and a page whose form has `data-reload`, as each with "I have saved it", is emptied too, and loaded again when the browser brings it back. For the block of an app created here, it then shows the block only if PullCue still holds it, and nothing until PullCue answers. The block of two tokens checked by hand is the answer to a form and PullCue does not hold it. The browser asks first whether to send the form again, and if the person agrees, PullCue checks the tokens again and shows their block as that of a new check. Without the script, **Back** may show a saved block again. A button with `data-make-secret` makes a random secret, shows it in the element it names and puts it in the box `data-fill` names. A link with `data-generate` downloads the GitHub block made in the browser, on the screen for registering the app by hand. A download link to a `data:` address gets a `blob:` address. The script sends nothing anywhere. A page does its job without it, and then lacks only what it would show, and **Download** in Safari on an iPhone.
- **No offer to save a password.** Every box that hides what is typed has `autocomplete="one-time-code"`. Chrome ignores `off` there, and offers to save the setup token or a Slack token as the site's password. It does not offer to save a one-time code. Its key icon in the address bar still lets a person save one by hand.

### Registering by hand

`/setup/github` links to `/setup/github/manual`, one screen that leads through registering the app by hand, going back and forth between it and GitHub. It has two links there: a button for several organisations in an enterprise, with `kind=enterprise`, and a line for when the private key must never pass through a service. PullCue holds nothing for an app registered this way.

- **The owner.** A small form asks PullCue for the screen again with `kind`, "organization" or "enterprise", and `name`. They are all that any request from the screen carries: "I have saved it" at its end sends nothing with it. With neither, the screen is for the organisation named by `PULLCUE_GITHUB_OWNER`. With an enterprise and no `name`, as from the button, the box is empty and the screen asks for the enterprise's name, since no variable holds it, and shows no steps until it has one. For an enterprise the screen's title is "Create the GitHub App for an enterprise".
- **The enterprise's name** is checked on github.com, each time the screen is drawn with one. PullCue opens the address of the enterprise's registration form as someone who is not signed in to GitHub. GitHub answers 404 if there is no such enterprise, and with a redirect to a sign-in if there is one. This was found by trying it on github.com on 2026-12-28, with three enterprises, one of them a new trial, and five names that nobody has. GitHub does not document it. So a 404 gives a line under the box that says to check the name, and the steps are there all the same. Any other answer, or none within 5 seconds, says nothing. How GitHub Enterprise Server answers has not been tried, so PullCue does not ask there.
- **The link** goes to GitHub's registration form, filled in by URL parameters: `<web>/organizations/<name>/settings/apps/new` or `<web>/enterprises/<name>/settings/apps/new`. A pure function builds it from `githubapp.Spec`, with the same name, homepage, description, webhook and callback addresses, setup URL, permissions and events as the manifest, the webhook active, and no authorisation requested during installation. `public` is false for an organisation and left out for an enterprise, where it does not apply. The setup URL, the base URL followed by `/github/installed`, sends the person to PullCue after installing, as for an app created from the manifest. The webhook secret is the one field left empty, since GitHub takes none from the URL, and a notice above the link says that it must be set. A name or kind that cannot be used gives a line saying so in place of the first two steps.
- **The steps** follow: generate the webhook secret, register the app, collect the credentials, and install it.
- **The webhook secret** is made in the browser too, by a button: 32 bytes from `crypto.getRandomValues`, as 64 characters of 0-9 and a-f. `setup.js` shows it beside a Copy button and puts it in the generator's box. The button goes once it is clicked, so one page makes one secret. Nothing keeps the secret when the page is loaded again, as **Update** does, and the screen says so. So the button is there only once the screen has an owner to open GitHub's form for. Without the script, the command `openssl rand -hex 32` stands there.
- **The block** is made in the browser, on the "Generate env file" tab, by `setup.js`. It reads five boxes, whose IDs are the variables' names: the App ID, the Client ID, the client secret, the private key as a file chooser, and the webhook secret. It trims the typed values, reads the chosen `.pem` file with `FileReader` as a `data:` address and takes its base64, and writes the five lines in the order and format of the server's block. Each box shows a tick or a warning as it is filled: the App ID is digits, the Client ID starts `Iv`, the client secret is 40 characters, the file starts with a PEM header for a private key, and the webhook secret is 64 characters of 0-9 and a-f, as the screen makes it. The warnings never block. Once all five are filled, the **Download** link is a `blob:` address that saves `pullcue-github-secrets.env`. The script ends that address when a box changes. The boxes are in no form and have no name, so nothing typed is sent anywhere. The tab, and the tabs themselves, need the script, so without it the screen shows only "I'll write it myself": the five lines with a placeholder for each value, and the commands that encode the key.

### The help screen

`/setup/github/help` answers what can go wrong with the GitHub App. Each screen of the GitHub half but the last links to it, and so does the page for a return from GitHub that failed. The page for an app under the wrong account does not, because the help screen would name the app held before, if there is one, as the app to delete.

- **Six questions,** each a `details` element, which opens in place with no script. The first element of each answer has an ID, such as `not-saved`, so a link that names it opens that question: a browser opens a closed `details` element that holds the target of the address. `/setup/github/secrets` links to `#not-saved` once the hour has passed without the block being saved.
- **The values the app must have** are a table built from the base URL and `githubapp.Spec`: the homepage, callback, setup and webhook addresses, as the manifest gives them, and the permissions and events by the names GitHub's pages use, the permissions grouped by kind and level.
- **The app's settings on GitHub** are linked when PullCue knows the app, as on `/setup/github`: the one created in this run, unless it was deleted on GitHub, or the one the stored variables name, or the one in [the setup progress](#the-setup-progress). The screen checks the first two the same way.
- **This install's address** is the base URL, for the question of GitHub not sending the person back.
- It holds no secret, and no form.

### The Slack check

`/setup/slack/manual`, which `/setup/slack` links to, leads through creating the Slack App by hand and collecting its two tokens, in the order Slack shows them: create it, make the app-level token, then install it and copy the bot token. It says where each token is in the Slack App's settings, with a screenshot in a `details` element that starts closed, and has a form with two password fields, for the app-level token and the bot token, each with a **Show** button that needs the script. It posts to `/setup/slack/check`.

- **The links that create the Slack App** are `https://api.slack.com/apps?new_app=1&manifest_json=<manifest>`, Slack's creation page with the manifest filled in, percent-encoded. `slackapp.Spec` builds them, and a test compares the install page's links with them. There are two: one for a workspace install, and one for an Enterprise Grid organisation, whose manifest has `org_deploy_enabled` true. That is the only difference between them. The form is the same for both, since the check asks Slack which kind of install a token has.

- **A box warns of a wrong prefix,** with CSS alone. Each box has a placeholder and a `pattern`: `xoxb-` or `xoxe.` for the bot token, since a rotated token starts `xoxe.`, and `xapp-` for the app-level token, either after spaces, which the server trims. Its warning shows under `:not(:placeholder-shown):invalid`. The form is `novalidate`, so a warning never stops it, and the server's check answers as for any other token. An empty box is caught by the server.
- **Swapped tokens are caught before any call.** A bot token starting `xapp-`, or an app-level token starting `xoxb-`, is refused with the sentence about swapped tokens and not sent to Slack. Only the exact swap is caught this way, since a rotated token starts `xoxe.`.
- **Each token is then checked** as at startup. A bot token whose `auth.test` answer names no bot, such as a user token, is refused too, since PullCue would post as that person.
- **A check that does not pass** is answered with `/setup/slack/manual`'s screen again, its boxes empty, under a notice that gives the reasons, one to a line, the app-level token's first. No token, and no part of one, is written back.
- **A check that passes** is answered with the last screen of the way by hand: the workspace, or the organisation for an org-level install, and the bot the bot token connects as, that the app-level token works too, and the two-line block with its Copy and Download buttons, under a notice that the page is the only place the block is shown. Then what is left, add the secrets to PullCue and restart it, and for an org-level install add the Slack App to workspaces, that `/pullcue` does not answer until setup mode is over, and a form with a tick box and "I have saved it", as the other blocks have. It posts to `/setup/slack/manual/saved`, with the Slack App's ID. PullCue holds neither token by then, so the button only marks the check as saved, and leads to the setup home. With no check, or one of another Slack App, it changes nothing and still leads there. The screen has no address of its own, so reloading it sends the form again.
- **No token is kept.** The tokens are used for the calls and dropped when the response is written. One log line gives each token's outcome and no value.
- **What is kept** of a check that passes is where the bot connects: the workspace's or organisation's name, which of the two it is, and the bot's name, for the setup home's Slack card. A later check that passes replaces it, and one that does not pass leaves it. It is also in [the setup progress](#the-setup-progress), with the Slack App's ID and the time, so the card shows it after a restart too.

## The status page

`/status` is served in normal mode, with no sign-in, on a port of its own, the local port. The main port serves it too only when the customer says how it is protected there: by something in front of PullCue, or by a sign-in with GitHub.

| `PULLCUE_STATUS_BEHIND_PROXY` | `PULLCUE_STATUS_GITHUB_TEAM` | `/status` on the main port | `/status` on the local port |
|---|---|---|---|
| Not set, or `false` | Not set | 404, and `/status/signin` too | The page |
| `true` | Not set | The page. `/status/signin` is 404 | The page |
| Not set, or `false` | Set | The page with a session, and the sign-in page without | The page |
| `true` | Set | PullCue does not start | |

- **The local port** is `PULLCUE_STATUS_LISTEN_ADDR`, by default `127.0.0.1:8081`, so only the same machine or pod can reach it. It serves `GET /status` and nothing else, and always over plain HTTP, whatever the main port serves.
- **It opens after the main port and closes with it.** If it cannot be opened, PullCue exits with an error that names the variable. After `web server is listening`, PullCue logs `status page is being served`, with the local port's address as `addr`, and `main_port` as `not served`, `behind a proxy` or `sign in with GitHub`.
- **An address that is not loopback** is allowed, because Docker cannot publish a port that listens on the container's loopback. PullCue logs a warning, since anyone who can reach the port can read the page.
- **Behind a proxy,** PullCue checks nothing: it asks for no sign-in, sets no cookie and reads no header that the proxy adds.
- **With neither variable set,** the main port has no such route, and `/status` answers 404 as any unknown path does. PullCue makes no call to GitHub for the sign-in.

The page itself:

- **It is drawn from live reads each time,** with no cache. The facts are read at the same time, each with its own limit of 5 seconds, and a fact that could not be read is shown as such, with the reason, without hiding the others.
- **It is three tables,** GitHub, Slack and PullCue, under one line that says everything is working, or how many rows have a problem, with a link to each. A row's lines are drawn in order, a problem in red, and what is written between backticks as code.
- **GitHub App:** the registration's name and owner, and its differences from what this release needs, from the same check as at startup. More permissions than this release needs are a problem of the row too, with how to take them away. Each is named as GitHub's pages name it, or from its key in GitHub's API if PullCue does not know the name. If the app is public, the row says so as a problem, with how to make it private. If that could not be checked, a line says so.
- **Installed on:** each installation, as GitHub's host and the account, with its repository count, or a problem if it is suspended or has none. None at all is a problem. So are those on other accounts than the owner's, until PullCue has [uninstalled itself](#uninstalling-from-other-accounts) from them: the first 10 accounts are named, with how many more there are, and their repositories are not counted.
- **Webhooks:** a summary of the first page of GitHub's delivery log, its 100 most recent attempts. Each webhook is counted once, by its GUID, and counts as accepted if any of its attempts was. Webhooks from installations PullCue ignores are in the log too, and count. The newest attempt is shown with its event and action. If it was not accepted, it is a problem, with GitHub's summary of the answer and what the status code suggests. It is no problem if setup mode refused it: it was answered 503 before PullCue's first start, which the catch-up record holds, and PullCue has accepted none. The row then says so, and whether PullCue asks for it again. With none accepted, or none sent, the row says so as a problem. Otherwise the ping is not singled out.
- **Missed webhooks:** when the last finished [round](#asking-github-what-changed) ended, and with several accounts, that of the account whose round ended the longest ago. A line follows for each account that GitHub's limits hold up, with the time until which they do, on the copy that knows of it, for each that is suspended, and for each whose first round has not finished. It is a problem when no round of an account has finished for 75 minutes (proposed): an account that uses up its calls to GitHub waits for the rest of the hour and then for its next round, which is no fault. The row also says how many PRs of an account PullCue fails at, which is a problem once the first has failed for 75 minutes, and how many notifications this copy has sent because of what a round found. Each 75 minutes counts from its time in the store, from the end of a suspension or from when this copy started, whichever is the latest. It is a problem too if this copy has not been able to list the installations for 75 minutes since it started.
- **Slack App:** whether the install is to a workspace, to a workspace of a Grid organisation or org-level, the workspace and the bot, from `auth.test` and `bots.info` with the bot token, and the check's problems. For an org-level install, the workspaces from `auth.teams.list`, and a problem if there are none. The app-level token is not checked here, since this copy's socket already shows it.
- **Connection to Slack:** whether this copy's socket is connected, and since when. It is a problem while it is not. The socket reports to the page when it connects and when it loses the connection.
- **Notifications:** how many entries of the queue are waiting, for how many people and channels, and how long the oldest has waited, all as this copy's last reading of the queue found it. Whether late entries are held, and until when at the latest. If this copy's tries have failed since Slack last took a message, it is a problem, with the time since when, Slack's last answer and what `auth.test` says. How many notifications this copy has had refused and has seen expire since it started, if there are any. A queue that this copy has not read for more than a minute, or not since it started, is a problem too.
- **Alerts:** whether [alerts](#alerts) are off, or the channel or user they go to. For a channel, `conversations.info` gives its name and whether the bot is in it, and it is a problem if it is not. For a user, `users.info` gives their user name, shown before the ID, and it is a problem if their account has been deactivated or Slack does not know them. If this copy's last attempt to post an alert, or to join their channel, failed, a problem says when and why, until a later one succeeds. The page does not list the alerts that are open.
- **Version:** this copy's version, and when it started.
- **This page:** who can open it, on the local port and at `/status` under `PULLCUE_BASE_URL`. For a local port whose address is not loopback, the row says that anyone who can reach it can open the page. That is not counted as a problem, since Docker needs such an address. The address is shown as configured, and whether it is loopback comes from the address PullCue listens on. The row is the same on both ports. With `PULLCUE_STATUS_GITHUB_TEAM` set, it says who can sign in: the team, or the accounts of the installations PullCue serves. The installations are those the page has just read. A team is looked up with one more call, after the other facts, with the same limit of 5 seconds. It is a problem if the app is not installed on the team's organisation, if GitHub shows PullCue no such team, if there is no installation, or if this could not be read.
- **A note under the tables** says what is this copy's own, since every replica has its own socket and keeps these in memory: the connection, the version, how its sends go, how many notifications its rounds led to and whether its last alert could be posted. It does not list the limits of GitHub that hold up an account, which only the copy that met them can give.

### Signing in

With `PULLCUE_STATUS_GITHUB_TEAM` set, the main port shows the page to people who sign in with GitHub and may see it.

1. `GET /status` without a session is answered 401 with the sign-in page, whose one link goes to `/status/signin`. The page sets no cookie.
2. `GET /status/signin` makes a random value, puts it in a cookie, and redirects to GitHub's authorisation page with a signed `state` that holds the same value and expires in 10 minutes.
3. GitHub redirects the browser to `/github/connect` with a code and the `state`.
4. PullCue checks that GitHub sent no error, that the state has not expired, and that its value is the cookie's, so that nobody can be signed in by a link another person made. If there have been too many sign-ins in the last minute, it stops there. Otherwise it exchanges the code for the account, as linking does, and discards the user's token. It refuses a bot, and asks GitHub whether the account may see the page.
5. On success it sets the session's cookie, clears the other one, and redirects to `/status`. The way back is always `/status`, so there is no address for anyone to forge.

The two cookies:

| Cookie | Holds | Path | Lasts |
|---|---|---|---|
| `pullcue_status_state` | The random value | `/github/connect` | 10 minutes |
| `pullcue_status` | A [signed value](#signed-values) with the GitHub user ID and login | `/status` | 12 hours |

Both are `HttpOnly` and `SameSite=Lax`, and `Secure` when the base URL is HTTPS.

- **The path is shared with linking,** because it is the app's one callback address. The sign-in takes the requests whose `state` is one of its own, expired or not. Linking takes every other request, and every request when the sign-in is off.
- **Who may see the page** is asked as the installations PullCue serves. For a team, that is whether the account is a member of the team, asked on the installation whose account is the team's organisation, compared without case. For `*`, it is whether the account is a member of any organisation with an installation, or is itself the personal account with one, compared by ID. The first yes is enough. If there is none and a call failed, PullCue does not know, and lets nobody in.
- **Sign-ins are limited,** because anyone can call `/github/connect` over and over, with a `state` from `/status/signin` and a made-up code, and PullCue asks GitHub about each code. No GitHub account is needed for that. A copy of PullCue exchanges at most 30 codes a minute, counted from the first. A `state` can be used again until it expires, and each use counts. While the limit is reached, nobody can sign in through that copy, so whoever can reach the page can keep others from signing in. The local port is not limited.
- **GitHub's answers are used for 5 minutes.** A copy keeps in memory the list of installations, and for each GitHub user ID whether that account may see the page. The answers are dropped when the list is read again, which is once it is 5 minutes old, so no answer is used for longer than that. Someone who has been refused and is then added to the team may be refused for up to 5 minutes more, someone who has signed in and is then taken out may sign in again for as long, and an installation made after a sign-in may take as long to count. A failed call is not kept.
- **It is asked at sign-in only.** Someone who leaves the team, or whom a change of `PULLCUE_STATUS_GITHUB_TEAM` leaves out, can see the page until their session ends. There is no way to sign out sooner, other than a new client secret, which signs everyone out.
- **No sign-in is stored,** in memory or in the store. Any replica can serve any step, and a restart signs nobody out.
- **Every failure has a page,** and none of them names the team or the organisation. A denied sign-in, an expired or foreign state and a bot are answered 400, an account that may not see the page 403, too many sign-ins 429, and a failed call to GitHub 502. The last two say that the local port needs no sign-in.
- **The base URL must have no path.** The cookies and the pages' links use the paths above as they are, so the sign-in does not work below another path.
- **The log** has one line for each callback, `signed in to the status page` or `sign-in to the status page not completed` with the `reason`, and with the GitHub login once it is known. It never holds the code, the user's token, a cookie or a signed value.

The page is sent with `Cache-Control: no-store`, `Referrer-Policy: no-referrer`, `X-Content-Type-Options: nosniff` and the content security policy `default-src 'none'; style-src 'unsafe-inline'; form-action 'none'; base-uri 'none'; frame-ancestors 'none'`. It loads no script and no image, and no form may post from it.

`/healthz` answers 200 while PullCue is serving, in both modes, and checks nothing else.

## The legal line

The setup pages, the status page and the App Home tab in Slack end with one line: "PullCue © 2026 Nick Clifford. Free to share and change under the AGPL version 3, without warranty." The name links to pullcue.dev and the licence to `LICENSE` on GitHub. The text is in `legal`.

- **What it is for.** It is what the AGPL calls Appropriate Legal Notices: a copyright notice, the lack of warranty, and the right to pass PullCue on under the licence, with a way to read it. Section 5(d) of the AGPL makes a modified version show such notices only in the interfaces where the original does.
- **What a modified version keeps.** The [additional terms](../COPYRIGHT) say that it keeps the copyright notice and the name in it, and marks itself as different, for which "Based on PullCue" is enough.
- **Where it is not shown.** Messages, the forms and the window that `/pullcue` opens do not have it, and neither do the pages for linking an account and signing in.

## Alerts

From the facts behind the status page, PullCue judges what is wrong with the deployment that whoever runs it should be told of. A check posts an alert for each in one channel, or sends it to one user as a DM, and edits the alert when its problem is over: see [What a check does](#what-a-check-does). `PULLCUE_ALERTS_TO` names the channel or the user. While it is unset, alerts are off: nothing is checked, stored or sent. Each kind of problem has a key and a level: an error stops PullCue working for everyone, or makes it unsafe, and a warning stops part of it, or soon will.

| Key | Level | Present when | Not known when | Must last |
|---|---|---|---|---|
| `github-public` | Error | The GitHub App is public | The registration, or whether the app is public, could not be read | Nothing |
| `github-credentials` | Error | GitHub refuses the app ID or the private key | The registration could not be read for another reason | 7 minutes 30 seconds |
| `github-registration` | Warning | The registration lacks a permission or an event this release needs | The registration could not be read | 7 minutes 30 seconds |
| `github-installations` | Error | PullCue serves no installation | The installations could not be read | 7 minutes 30 seconds |
| `github-suspended` | Warning | An installation PullCue serves is suspended | The installations could not be read | 7 minutes 30 seconds |
| `github-ignored` | Warning | An installation is on another account than the owner's, and PullCue has not [uninstalled itself](#uninstalling-from-other-accounts) from it. The time it must last is longer than the 5 minutes between two tries | The installations could not be read | 7 minutes 30 seconds |
| `webhooks` | Error | Webhooks are failing, and sending one again has not put it right | The delivery log could not be read, or webhooks are failing and none of them has been sent again yet, or setup mode refused the newest, or none is failing and the first page of the log has no accepted one | 17 minutes 30 seconds |
| `slack-install` | Warning | The bot token lacks a scope | Slack could not be asked, or refused the bot token | 7 minutes 30 seconds |
| `slack-workspaces` | Error | An org-level install has been added to no workspace | The install or its workspaces could not be read | 7 minutes 30 seconds |
| `catchup` | Warning | No round of an account has finished for 75 minutes, a PR has failed for 75 minutes, or this copy has not been able to list the installations for that long. The time counts as on the status page. The alert has a line for each of these problems, up to 10, and then says how many more there are | The records of rounds could not be read. Or nothing of this is found, but this copy started less than 75 minutes ago, and either it has not listed the installations yet or one of the times in the store is more than 75 minutes ago | Its own time |
| `socket` | Error | A copy's Slack socket has had no connection for 10 minutes (proposed), counted from its start if it never had one | Never | Its own time |

- **Not known is not absent.** A problem that the facts do not settle is neither new nor over.
- **Must last** is how long a problem has to be there before it is worth telling (proposed). A public app is told of at once. Those with their own time are already timed by the facts. Failing webhooks must last longer than the 15 minutes between two requests to GitHub to send the newest one again, so that it has been sent once more by then.
- **Failing webhooks** are those on the first page of the delivery log that were never accepted, with nothing accepted since they were first sent. Each is counted once, by its GUID. One whose earliest attempt on the page is a redelivery was first sent before the page begins, so anything accepted on the page leaves it out. A webhook that PullCue can never handle is therefore no problem while others are accepted, however often it is sent again. A `ping`, an event PullCue does not use and a webhook answered 400 are left out, accepted or not.
- **Sending one again has not put it right** when one of the failing webhooks was sent again and failed again, which GitHub marks on each attempt. On a deployment so busy that the attempts sent again have left the first page, it is enough that nothing on that page was accepted and the log goes on after it.
- **Webhooks missed while PullCue was stopped** are not told of before one has been sent again. Until then, it is not known whether there is a problem. If they fill the first page, the problem is there at once, but it ends as soon as the one that PullCue [asks for](#showing-that-github-reaches-pullcue) at startup is accepted, well within the time it must last. While the newest failure is one that setup mode refused, judged as on the status page, it is not known either.
- **Only an accepted webhook ends the problem.** On a quiet deployment GitHub's log drops its last attempt after 3 days. The log then has no failure, but nothing was put right, so the alert stays open. An accepted `ping` does not end it. There is one exception: a webhook answered 400 is not counted as failing, so if the failures turn into 400s while one accepted earlier is still on the page, the alert ends too soon.
- **A copy that has just started cannot judge `catchup`** while it has not listed the installations or a time in the store is too long ago, until 75 minutes have gone by. The rounds may have been failing since before it started, so a restart does not end that alert. PullCue may also have been stopped, so a restart does not raise one at once.
- **A suspended installation** does not count for `catchup`. It has an alert of its own.
- **`socket` is each copy's own.** The others are the deployment's.
- **What an alert says** is what the status page says, where the page has it, from the same functions, so that the two cannot disagree.
- **What is left out:** an empty delivery log, a webhook that failed once, an installation with no repositories, a GitHub App with more permissions than this release needs, and anything that only could not be read.

### What a check does

A check runs at startup and then every 5 minutes (proposed).

1. **Joins the channel,** unless this copy of PullCue has seen the bot in it. If Slack cannot say whether it is in, PullCue goes on as if it is. A user as the destination needs none of this. The check at startup then logs `alerts are on and go to this channel`, or `this person`, with the channel's ID and whether PullCue is in it, or the user's ID and their user name if Slack gives it.
2. **Sends the first message,** which says that alerts will come here, unless the destination has had it.
3. **Reads the problems.** This copy's own, `socket`, needs no call. The others are the deployment's. A check on the timer leaves those alone if another check on a timer read them less than half an interval ago and learned all there was to learn. A copy's first check never counts, since it does not tell of a problem that has to last: a copy that keeps crashing would otherwise silence the others.
4. **Reads the alert records,** with one List, and compares the two.

A failure in the first two steps does not stop the rest. If the records cannot be read, nothing is sent, since PullCue cannot know what it sent before.

The deployment's problems are judged from the facts the [status page](#the-status-page) shows, read in the same way, each within 5 seconds. Three things only the page shows are left out: the number of repositories, which takes a call for each installation, where alerts go, and who can sign in to see the page, which can take a call for the team. A check makes the same few calls in every deployment, and one more for every 100 installations, or workspaces of an org-level install, after the first 100. A check has learned all there was to learn when no problem is left unknown because a fact could not be read or because the copy has only just started. It does not matter here if the log was read and `webhooks` is still not known, since every copy sees the same log.

What happens to each kind of problem:

| Record | The problem is there | The problem is gone |
|---|---|---|
| None | A record is made, with the time. One that need not last is told of at once | Nothing |
| Not told of yet | It is told of once it has lasted, but not by the check at startup unless it need not last. If it was first seen before PullCue was stopped, its time starts again | The record is emptied |
| Told of | Nothing. An open alert is not edited, even if what it says would change | The time is written. After 7 minutes 30 seconds (proposed) the alert is resolved. If the problem is back before that, the time is removed |
| Claimed, with no message, for under a minute | Nothing. A copy is sending it | Nothing |
| Claimed, with no message, for longer | Nothing. It may have been sent | The record is emptied |

- **After a start.** A problem that has to last is not told of by a copy's first check, because it may be from before the start, and GitHub has not yet been asked to send the newest webhook again. After a stop, when no copy had checked for 15 minutes (proposed), a problem seen before it also has to last again from when it is next found, since it may have been put right meanwhile. The alert-check record holds when the stop ended, so every copy knows. The restart of one copy among several is no stop, so a copy that keeps crashing does not keep the others from telling.
- **An alert** starts with 🚨 for an error or ⚠️ for a warning, the level in bold, and the title. After an empty line it says what is wrong and what to do, on a line for each point. In small print below are the priority, which is the level, the server, which says which PullCue posted it, and the status, which is "Open". The small print sets one alert apart from the next. It mentions nobody.
- **Telling** claims the message by writing the record with its version, sends it, and then writes the message's reference. If Slack reports a failure, the claim is given up and the next check tries again. If PullCue is killed between the claim and the sending, that alert is lost until the problem ends and comes back, a rare loss that is accepted, because an alert is claimed before it is sent. If it is killed before the reference is written, the alert is never edited.
- **Resolving** first writes into the record the status that the alert will end with: when, and how long after the message was claimed. It then edits the message, whose first line becomes ✅ and "Resolved", with the level left only in the small print, and empties the record. Every later try, by any copy, writes that same status. If the problem comes back in between, the edit is finished first, and the problem is then a new one. Otherwise a message could say that a problem is over while it is open, and nobody would be told again.
- **An edit that fails** is tried at the next check, unless trying again cannot help, as when someone deleted the message. The record is then emptied.
- **A shutdown does not cut a message off.** Claiming and sending may take 15 seconds, and writing down the result 5 more, whatever Slack does (both proposed). Together that is less than the 30 seconds Kubernetes gives a pod to stop. The first message works the same way. No other alert is begun.
- **`socket` belongs to the copy that made the record.** That copy writes the time into it at each check. Another copy leaves the record alone until that time is 15 minutes old (proposed). The owner has then stopped, its problem counts as gone, and the resolved alert says that the copy has stopped. Two copies without a connection therefore make one alert. If the first gets its connection back, the other makes its own.

## Metrics

With `PULLCUE_METRICS_LISTEN_ADDR` set, PullCue serves `GET /metrics` in Prometheus's text format on that address, over plain HTTP, and nothing else there. No other port serves it. The metrics and what their labels can hold are in [installation/metrics.md](installation/metrics.md#the-metrics), and a test compares that table with the code.

- **The port** opens after the others and closes with them. If it cannot be opened, or stops, so does PullCue. Setup mode serves it too, with the version and the metrics of Go and the process alone, so that a scrape does not fail during an install.
- **It is a port of its own** because the main port may be routed whole from the internet, and the status page's listens on loopback, where Prometheus cannot reach it.
- **A scrape reads memory only,** and the process's own numbers from `/proc`. It makes no call to GitHub, Slack or the store.
- **PullCue counts whether or not the port is open.** The packages that do the work are each given a function to report to, and know nothing of Prometheus.
- **No label names a repository, a person, a channel or a pull request.** A test holds the list of labels, and fails when one is added.
- **The names are fixed.** An operation's name is written in the code beside its call. An event's is taken from a webhook only once its signature has been checked and PullCue is known to use the event. Slack's method is the last part of the address called.
- **The counts start at 0.** When PullCue starts, `metrics.StartCounts` makes a series for each name and outcome that a count can have, about 250 in all. Prometheus looks at how much a number grew, and would miss the first failure of each kind if its count began at 1. `internal/metrics/counts.go` has the list. A test reads the code of the packages that report, and fails if a name or an outcome is in one and not in the other. It does not see which of them can go together, except for the store, which has a test of its own. The gauges and the histograms are not started: a gauge that nobody has set would say something untrue, and the histograms would be more than 2,000 series.
- **GitHub's calls** are each counted once for every request, so a list of three pages counts three. An answer to a query that has errors in it is not `ok`, although its status is 200.
- **Slack's calls** are counted in the HTTP client that the Slack library is given. It reads the answer whole, because Slack says in the body whether a call worked.
- **A rate limit** is taken from the headers of each answer to an installation, for the limits `core` and `graphql`. It is served until the time GitHub gives for the count to start again. The number would be wrong after that, and an installation that has gone leaves none behind. Calls made as the app itself have a limit of their own, which is not served.
- **The time of the last round** is when the last finished round ended of the account whose round ended the longest ago, whichever copy made it. Suspended accounts do not count. Every copy sets it each time it has gone through the installations.
- **What only the rounds found** is counted by the notifications that were sent with no webhook behind them. Their number says how much would have been missed without the rounds.
- **Notifications** are counted when they leave the queue, each once. One that is tried again is not counted until then.
- **The client** is Prometheus's own for Go. It adds about 2 MB to the binary.

## Timers

These are the only things that run without an event:

| What | How often |
|---|---|
| [Asking GitHub what changed](#asking-github-what-changed) in each account, and once a day, what has gone | At startup, unless a round began less than 4 minutes before, then every 5 minutes |
| Reading GitHub's delivery log, to [show that GitHub reaches PullCue](#showing-that-github-reaches-pullcue) | At startup, then every 15 minutes (proposed) |
| Reading [the queue](#the-queue) | At startup, then every 15 seconds (proposed) |
| Looking for [waits for labels](#the-wait-for-labels) that have ended | At startup, then every 10 seconds |
| The [check for alerts](#what-a-check-does), unless alerts are off | At startup, then every 5 minutes (proposed) |
| Looking for [installations on other accounts](#uninstalling-from-other-accounts) | At startup, then every 5 minutes |
| The sweep of expired records | At startup, then once a day |
| Looking whether each half of the [daily check for people who have left](#the-daily-check-for-people-who-have-left) is due | At startup, then every hour. Each half runs once a day |
| The check of [the store's format](#the-stores-format) | At startup, then once a minute |
| Renewing an installation token | When a call finds the cached token close to its one-hour expiry |
| Reconnecting the Slack websocket | When Slack closes it, or has sent no ping for more than 30 seconds. See [Connection](#connection) |

## Open questions

- **Repository permission check on internal repositories.** For a user who is not a collaborator, the check answers `read` on a public repository and `none` on a private one. On an internal repository of an enterprise it answered as GitHub gives access: on 2026-12-28 a member of one organisation of the enterprise could subscribe to an internal repository of another, and not to a private one. For someone outside the enterprise it answered `none` there on 2026-12-30, asked as an owner of the organisation. The [checks for people who have left](#internal-repositories) rely on that. Not tested: the same question asked as the installation.
- **Renamed managed users of an enterprise.** GitHub documents that it answers 404 for a managed user's ID unless the app has access to their organisation. So someone who is only in an organisation without PullCue, and whose login changes, may look like a deleted account, and lose their link and settings at the next daily check. Not tested.
- **Pinging.** The mention in a message that asks for another review notifies the person, as seen on 2026-12-20. On 2026-12-28 a form was saved with its menu of user groups untouched, and kept the group it started on, and a person was chosen and cleared again. To confirm: that the mention in a post's own line notifies too, and that Slack opens the form for a rule whose person has left the workspace, which matters until PullCue has [removed the ping](#when-links-are-removed), and on Grid for someone who has left that workspace alone.
- **The menu of user groups.** On 2026-12-28 a group was chosen in Slack, in the menu as it was before it became a row, and the post mentioned it. To confirm: what the menu shows when no group matches, and that Slack opens a form whose menu starts on a group that is not among the options. Slack's documentation says that the option it starts on should match one of them exactly, and a group that has been disabled, or whose name is not known, matches none.
- **Links to the App Home tab.** Slack accepts a message with the `slack://app` link and keeps it as a link, but nobody has clicked one yet, in the desktop app, the mobile apps or Slack in a browser, which the documentation does not list.
- **The subscription form drawn again.** Slack accepts the form's views, but no person has yet ticked one of its boxes in Slack. To confirm: that the press arrives as a `block_actions` payload with the view's state, and that the fields appear and disappear with what was typed in the others kept.
- **Confirming Unsubscribe.** Slack's confirmation dialog on the tab's Unsubscribe button follows the documentation, and Slack accepts the tab, but no person has yet pressed it in Slack.
- **The setup pages in a browser.** A GitHub App was created in a browser with an earlier form of the setup page. That run confirmed that a browser posts the manifest under the page's content security policy, that GitHub's conversion answer held a webhook secret, that a browser saves a `data:` Download link as a file, and that `<web>/apps/<slug>/installations/new` is the app's install page. Chromium 156 offers to save the setup token, the configuration token and the two Slack tokens when their boxes have `autocomplete="off"`, and does not with `one-time-code`, also after **Show**. This was seen in its window, against the stand-ins for GitHub and Slack. With the screens as they now are, a person created a Slack App for a Grid organisation in a browser, installed it on the real Slack and got the block. `dev/browser/test.sh` drives the screens in Chromium against stand-ins for GitHub and Slack. To confirm: the post of the manifest after GitHub redirects it to its sign-in page, which CSP's rules allow; whether Firefox and Safari offer to save what is typed in the hidden boxes; creating and installing a Slack App for one workspace on the real Slack from these pages, what Slack sends back on Cancel and in a workspace where an admin approves each app; and the labels of GitHub's and Slack's pages that the screens quote.
- **Member-left event.** A real `member_removed` was received on 2026-12-28, when someone was removed on the organisation's People page, and PullCue kept their link because they were still in another organisation. GitHub sent no webhook when the same person lost their place in that other organisation by being taken out of an enterprise team. Its delivery log had none two minutes later, and [the daily check](#the-daily-check-for-people-who-have-left) removed the link and the settings. Whether GitHub ever sends one in that case is not known.
- **Slack Enterprise Grid.** In a Grid sandbox, the setup page created the Slack App with a workspace's configuration token, set its icon, installed it for the organisation and had both tokens accepted. PullCue then started normally. In one workspace, a person used `/pullcue`, linked two GitHub accounts, subscribed to repositories on the App Home tab and added channel notifications, and got direct messages, channel posts and replies in threads. The status page named the one workspace that had the Slack App. A second workspace has not been tried with PullCue running. Five things to confirm:
  - That a person sees the same link and settings in every workspace, and that a channel notification works in a second one.
  - That a user's DM conversation with an org-level app is a single conversation across the organisation, as DMs between people are.
  - Whether an org-level app can DM a user who is in none of the workspaces it has been added to.
  - What Slack sends when a user is removed from one workspace but stays active in the organisation.
  - How to read the app's ID with an org-level token, since `bots.info` refused the enterprise ID as `team_id` in the sandbox, and which workspace a link to the App Home tab could name. Today an org-level install sends "App Home" as text.
- **Workspace that joins a Grid organisation.** Users who existed before the migration get new organisation-wide IDs, so stored Slack users would need rekeying. Slack offers `migration.exchange` and the `grid_migration_finished` event for this. Not designed yet.
- **SAML lookup permission.** For suggested links, we believe Members: read is enough to read SAML identities. Not confirmed.
- **The rounds at a customer's size.** On 2026-12-30 one copy of PullCue ran without webhooks against a public repository of an organisation. Every change was told once, and after a stop of 37 minutes the author and the channel each got one list. A round in which something changed took less than 2 seconds. Not tried: several accounts or copies, a repository that joins, and as many PRs in a day as a large organisation has.
- **GitHub's search.** A change showed in it after 2 to 17 seconds when that was measured. GitHub promises no time, and it has not been watched while GitHub was in trouble. Not tried either: GitHub Enterprise Server, whether it gives the counts of failed checks included, and the search as an installation on a person's account that has PRs.
- **The requests about workflow runs.** On 2026-12-30 GitHub refused none of 1,500 made in 110 seconds, and answers of 304 did not count against the hourly allowance. A repository with hundreds of merges a day has not been tried.
- **A suspended installation.** PullCue knows by the text of GitHub's answer that an installation is suspended. The rounds have been tried with that answer only from a stand-in for GitHub.
- **The queue's timings.** Every number in [The queue](#the-queue) is a proposal, and none was measured against Slack. Nor was the cost of reading the queue every 15 seconds on Firestore, beyond counting the reads on the emulator: 5,761 a day for each copy while the queue is empty.
- **What Slack answers in an incident.** If it answers `internal_error` or `fatal_error` to many requests while it is in trouble, the notifications that get them are lost. The log and the status page's count of refused notifications would show it.
- **The times in GitHub's payloads.** Whether each field that [Late notifications](#late-notifications) reads holds the time of its event, for every action PullCue handles, has not been checked against real deliveries.
- **A chat platform other than Slack.** The operations in [The chat platform](#the-chat-platform) were drawn from what Slack does and have not been checked against any other platform. One gap is known: a platform that cannot do the `thread_channel` or `emoji` mode has no way to say so. That is left until a second platform needs it.
- **IAM login on Cloud SQL.** On 2027-01-01 PullCue signed in to Cloud SQL with a Google token, in setup mode and with `copy-store`: from a VM and from GKE, on Postgres 15 and 18, by private address, by public address and by DNS name, and through the Cloud SQL Auth Proxy. A credentials file has not been tried, and neither has a whole PullCue, with GitHub and Slack, on a Cloud SQL database.
- **Embedded store library.** bbolt is used. It has not been compared in depth with the alternatives.
- **Retention period.** 30 days after a PR closes is a proposal. It may need to be configurable.

## References

- [Generating a user access token for a GitHub App](https://docs.github.com/en/apps/creating-github-apps/authenticating-with-a-github-app/generating-a-user-access-token-for-a-github-app)
- [REST API endpoints for collaborators](https://docs.github.com/en/rest/collaborators/collaborators)
- [Permissions required for GitHub Apps](https://docs.github.com/en/rest/authentication/permissions-required-for-github-apps)
- [Handling failed webhook deliveries](https://docs.github.com/en/webhooks/using-webhooks/handling-failed-webhook-deliveries)
- [Automatically redelivering failed deliveries for a GitHub App webhook](https://docs.github.com/en/webhooks/using-webhooks/automatically-redelivering-failed-deliveries-for-a-github-app-webhook)
- [REST API endpoints for GitHub App webhooks](https://docs.github.com/en/rest/apps/webhooks)
- [Slack modals](https://docs.slack.dev/surfaces/modals/)
- [Handling user interaction in Slack apps](https://docs.slack.dev/interactivity/handling-user-interaction)
- [Developing Slack apps for Enterprise orgs](https://docs.slack.dev/enterprise/developing-for-enterprise-orgs/)
- [bbolt](https://github.com/etcd-io/bbolt)
- [pgx](https://github.com/jackc/pgx)
- [Cloud SQL: IAM authentication](https://cloud.google.com/sql/docs/postgres/iam-authentication)
- [GitHub changelog: SAMLIdentity GraphQL object supports read scope](https://github.blog/changelog/2023-03-30-samlidentity-graphql-object-now-supports-read-scope)
