# AGENTS.md

Guidance for AI coding agents working in this repository.

## Project

PullCue watches pull requests on GitHub and tells people in Slack when something needs their attention. It is a self-hosted Go service: one static binary, shipped as a tarball, OS packages and a container image. Each customer runs their own deployment and registers their own GitHub App and Slack App pointing at it. There is no hosted version.

What it does for users:

- **Account linking.** Each user links their GitHub account to their Slack account once: they run `/pullcue connect` in Slack and authorise with GitHub. Links are proven this way, never guessed from email or SSO.
- **Personal notifications.** Slack DMs to a PR's author when the PR has all the reviews it needs, when a reviewer requests changes, when its checks fail, or when a workflow fails after it merges. Users choose which, for every repository or for one, on the App Home tab. What they choose belongs to their GitHub account, so someone who links two has two sets.
- **Channel notifications.** They post PRs in Slack channels, and users set them up from the channel itself: `/pullcue list` and `/pullcue add` open forms there. A channel notification names repositories, and usually a GitHub team requested as reviewer, optionally narrowed by labels. PullCue posts once per PR per channel, then reports approval, another review being required, merge and close as a thread reply, a new message or a reaction. There is no admin role: anyone whose linked GitHub account can read its repositories can manage it.

For whoever runs it:

- **Alerts about the deployment.** When something is wrong with PullCue itself, such as failing webhooks, a post in the one Slack channel, or a DM to the one user, that `PULLCUE_ALERTS_TO` names. The post is edited when the problem is over. Off unless the variable is set.

How it runs:

- GitHub sends webhooks to PullCue's HTTP server. Slack is reached over Socket Mode, an outbound websocket, so the webhook endpoint is the only thing exposed.
- All configuration is environment variables, from the process environment or from `settings.env` and `secrets.env`. It is read once at startup, so a change means a restart. While a setup token is set, PullCue is in setup mode, which serves only a setup page. That page creates the GitHub App and the Slack App, or checks the tokens of a Slack App made by hand, and the person installing stores the credentials it shows.
- State lives in a key-value store: account links, user settings, channel notifications, a record of each PR, the queue of what is still to be told, what each person and channel has been told, a record of alerts, and what was done on the setup page, never a secret. The backends are an embedded bbolt file, the default, Cloud Firestore and Postgres.
- A webhook is handled without calling Slack. What is to be told goes into a queue in the store, and a worker sends it from there, trying again for up to 24 hours while Slack takes no messages.
- Every 5 minutes, PullCue asks GitHub which pull requests changed, and sends the notifications that no webhook led to. What matters is what a person has to do at present, so what came and went is not told, and a very rare miss is accepted.

Principles to respect in any change:

- **One notification per change of state.** Repeated webhooks, re-run checks, asking GitHub what changed and several running copies must never send a message twice. A message may be repeated in two cases only: PullCue is killed after Slack took it and before that is recorded, or Slack's answer is lost. PullCue cannot tell then whether it arrived, and a second message is better than none.
- **One product for every size.** The same binary and variables serve one personal repository on a free Slack workspace and several GitHub organisations on Slack Enterprise Grid. Nothing is configured by size, GitHub installations and Slack workspaces are always lists, and no paid plan is required.
- **Small permissions.** PullCue never reads repository contents and never writes app credentials.
- **Slack stays at the edges.** Features send through the neutral `chat` package, and Slack's own screens live in one package that calls the same operations as anything else would. Another chat platform can then be added later. See [docs/layout.md](docs/layout.md#the-chat-platform).
- **The simplest mechanism that works.** Prefer a restart to live reloading, and don't add features nobody asked for.

The details are in [docs/](docs/). Read the one that covers your change:

- [docs/design.md](docs/design.md): the app from the outside: hosting, packaging, GitHub and Slack apps, configuration (built, with exceptions)
- [docs/features.md](docs/features.md): what it does for users: account linking and notifications (built, with exceptions)
- [docs/implementation.md](docs/implementation.md): how it works inside: events, API calls, storage, timers (built, with exceptions)
- [docs/installation/](docs/installation/index.md): the install pages, for the people who install PullCue: each step, every variable and Helm value, the network paths. Tests compare their tables with the code (built, though no release has been published yet)
- [docs/install-design.md](docs/install-design.md): the reasons behind the install process: credentials, the two halves, setup mode, the manifest flow (built)
- [docs/layout.md](docs/layout.md): how the Go code is organised: packages and their main objects (built, with exceptions)
- [docs/diagrams/](docs/diagrams/README.md): six diagrams of how the data flows, for an overview. They are generated (built)

Keep each document to its subject. A webhook event, an API call or a storage key belongs in implementation.md, not in design.md or features.md. A package or an object belongs in layout.md.

Each document's status line says what of it is built. Treat what is not built yet as the current intent, not as a description of existing code.

## Development environment

- Development happens in the dev container defined in [.devcontainer/devcontainer.json](.devcontainer/devcontainer.json) (Go 1.27, GitHub CLI, Tailscale).
- The container also has what the packaging needs: Docker, for building and running the image and for throwaway containers; Helm and kubectl; kind, for a local Kubernetes cluster; and GoReleaser. Delete any container or cluster you create when you are done with it.
- **The package tests.** `.github/workflows/packages.yml` installs the amd64 `.deb` and `.rpm` under systemd and runs `dev/packages/check.sh` on them. It runs when a version tag is pushed, and can be started by hand from the Actions tab. To run the check by hand, use a container that runs systemd as the workflow's Fedora step does, with `--privileged --cgroupns=private --tmpfs /run --tmpfs /tmp`, and packages built for its architecture.
- **The Firestore emulator.** `dev/firestore/emulator.sh start` runs Google's Firestore emulator in a Docker container named `pullcue-firestore`, on `127.0.0.1:8089`, and `stop` removes it. It keeps everything in memory. Tests that need it skip unless `FIRESTORE_EMULATOR_HOST=127.0.0.1:8089` is set. `dev/firestore/test.sh` starts the emulator if needed, runs those tests, and fails if any of them skipped; CI runs it. Do not leave the emulator running when you finish.
- **Postgres for the tests.** `dev/postgres/postgres.sh start` runs Postgres in a Docker container named `pullcue-postgres`, on `127.0.0.1:5439`, and `stop` removes it with everything in it. It runs the newest release unless you name another version, such as `start 15.20`. Tests that need it skip unless `PULLCUE_TEST_POSTGRES_URL=postgres://postgres:postgres@127.0.0.1:5439/postgres` is set. `dev/postgres/test.sh`, which takes a version too, starts Postgres if needed, runs those tests, and fails if any of them skipped. CI runs it on Postgres 15 and on the newest release. Do not leave the container running when you finish.
- **The browser tests.** `dev/browser/test.sh` draws the setup pages in a real Chromium and tests what the other tests cannot see: **Back**, Copy, Download, the script, the content security policy and the width of a phone. Run it after any change to the setup pages, which are `internal/setup` and the `assets` they serve. `go test ./...` skips these tests, and CI does not run them. The browser runs in a throwaway Docker container, which the command removes, and talks only to stand-ins for GitHub and Slack. It does not use port 8080. The first run downloads an image of about 1 GB. Do not install a browser in the dev container.
- **Read `local/AGENTS.md` too, if it exists.** It describes this machine: the tunnel address, ports, accounts and tools. It is not committed, and it takes precedence over this section where they differ. Its full path is `/workspaces/pullcue/local/AGENTS.md`, so it is found from any worktree.

### Worktrees

Several agents can work at once. Each starts in the main checkout, `/workspaces/pullcue`, with `main` checked out, and works in its own git worktree on its own branch. The local `main` is the source of truth; pushing it to GitHub is only a backup. Nothing is edited or committed in the main checkout itself, except fast-forwarding `main` there when work lands.

- **Make your worktree first.** Before you edit any file, check that GitHub's `main` has nothing the local one lacks, then create a worktree and branch off the local `main`, under `.claude/worktrees/`, which git ignores:

  ```sh
  cd /workspaces/pullcue
  git fetch origin main
  git rev-list --count main..origin/main   # must print 0
  git worktree add -b <branch> .claude/worktrees/<name> main
  ```

  If the count is not 0, someone pushed to GitHub from elsewhere: stop and tell the developer, rather than carrying on. Name the branch after the work, or use the one your session was given. From then on, edit, run and commit only in the worktree, by its path, not in `/workspaces/pullcue`.

- **Shared files live only in the main checkout.** `local/`, `settings.env`, `secrets.env` and `pullcue.db` are not in git, so a new worktree does not have them. Before you run PullCue or use a `local/` path, link them into the worktree from its root, so that the paths in this file work there:

  ```sh
  for f in local settings.env secrets.env pullcue.db; do ln -s "/workspaces/pullcue/$f" .; done
  ```

  There is one copy of each, and a change made through a link is a change to it. `local/plans/` is the checkout of a repository of its own, as `local/AGENTS.md` describes.
- **Land work on the local `main`.** When the work is done, rebase the branch onto `main` and fast-forward `main` to it: `git rebase main`, then `git -C /workspaces/pullcue merge --ff-only <branch>`. If the fast-forward is refused, because `main` moved or the main checkout has changes in the same files, rebase again or ask the developer. Do not merge `main` into the branch.
- **Nothing lands while it still needs human testing.** If any part of the work needs a person to try it, such as a sign-in on GitHub or a form in Slack, leave it on its branch until the developer has tested it, even when the tests pass and the review is clean. Say what to test and what they should see. Land it earlier only if the developer says so.
- **Push only when the developer says.** Pushing `main` stays theirs unless they ask.
- **Clean up after landing.** Remove the worktree and delete its branch, as the last step: `git -C /workspaces/pullcue worktree remove --force --force <path>`, then `git -C /workspaces/pullcue branch -d <branch>`. The worktree may be locked by the tool that made it, hence `--force` twice. Removing it deletes the links, not the files they point to.
- **Say when you use something shared.** Worktrees share the machine: ports 8080 and 8081 and the tunnel, `pullcue.db`, the Firestore emulator on `127.0.0.1:8089`, the Postgres container on `127.0.0.1:5439`, the kind cluster, Docker containers and images, and the `pullcue/sandbox` repository and `#pullcue-dev` channel. Only one PullCue can run at a time. Before you start one of these, say so in your thread, and check that no other agent is using it, for example with `docker ps`, `kind get clusters` or `ss -ltnp`. Stop what you started when you finish.

### Configuration and secrets

- The development configuration is in `settings.env` and `secrets.env` at the repository root, in the format [docs/design.md](docs/design.md#secrets-and-configuration) describes. Both are in `.gitignore`. PullCue reads them from its working directory.
- `secrets.env` holds the credentials of the development GitHub App and Slack App. Use them only by running PullCue, or a script that reads the file itself.
- Never print, log or echo a value from `secrets.env`, and never copy one into the conversation, another file, a test fixture, a commit or a PR. To check the file, list its variable names only, for example `sed 's/=.*/=…/' secrets.env`.
- Do not edit either file without asking. If a change needs a new variable, say so.

### Development apps

- **GitHub.** The `pullcue` organisation owns the development GitHub App, `PullCue`. It is installed on `pullcue/pullcue` and `pullcue/sandbox`.
- **Slack.** The development Slack App is in the `pullcue` Slack workspace and uses Socket Mode. Its command is `/pullcue`.
- **Webhooks.** GitHub sends webhooks to `PULLCUE_BASE_URL`, which is a tunnel to port 8080 in the container. Run PullCue on its default `:8080`. It also takes `127.0.0.1:8081`, for its status page. Only the two paths under `/github/` are public. See [HTTP paths](docs/implementation.md#http-paths).

### Testing against GitHub and Slack

- **Test PRs go in `pullcue/sandbox`**, a public repository for that purpose. Open branches, PRs and workflows there freely, and close what you open. Never use `pullcue/pullcue` for test PRs.
- **The sandbox's `main` is protected.** It needs one approving review and the `required` check. Its [README](https://github.com/pullcue/sandbox) lists the files that make a check fail: a required check, an optional one, or a workflow after merge. If your account can bypass the protection, do not, except to clean up, because the protection is what the tests exercise.
- **The `testers` team** in the `pullcue` organisation is for channel notifications that name a team.
- **GitHub does not let an author approve their own PR.** When a test needs a second person, such as an approval, ask the developer.
- **Slack channel `#pullcue-dev`** is for test posts. The bot is a member.
- **Some steps need the developer.** No tool here can run a slash command, submit a Slack form or click through GitHub's authorisation page. At those points, say exactly what to do and what you expect to see.

## Conventions

- Standard Go tooling: `gofmt`, `go vet`, `go test ./...`. Lint with `golangci-lint`.
- Work in a worktree on its own branch, and land it on `main` as [Worktrees](#worktrees) says. Do not commit directly to `main`.
- Every Go, shell, JavaScript, CSS and page template file starts with the two-line licence notice that the others have, before anything but a shebang. A blank line in Go keeps it apart from the package's documentation. Section 7 of the AGPL asks for the notice, because PullCue has [additional terms](COPYRIGHT).
- Keep changes small and focused. Don't add dependencies without a clear reason.
- After adding, removing or updating a dependency, run `dev/licenses/generate.sh` and commit `THIRD_PARTY_LICENSES` with the change. CI fails if the file is out of date or a dependency's licence is not in the script's allowed list.
- Update the docs in [docs/](docs/) when a change affects the design or install process.
- After every major feature change, update [docs/installation/install.md](docs/installation/install.md) in the same piece of work. It is the guide that AI agents read to help people install PullCue, so a fact there that is out of date becomes wrong advice. Check what it says about setup, configuration, the data store, the two apps and the paths, even when the change seems to be elsewhere.
- After every major piece of work, check the diagrams in [docs/diagrams/](docs/diagrams/README.md). The table at the top of that page lists the packages and the sections of the docs that each diagram shows. If the work makes one wrong, edit its file in `dev/diagrams`, run `go run ./dev/diagrams`, look at the result in a browser, and commit both in the same piece of work. Change only the diagrams that are affected, and keep them overviews: a detail that does not alter the picture belongs in implementation.md. Do not edit anything in `docs/diagrams` by hand. A test fails if it differs from what the sources give.
- [docs/nav.json](docs/nav.json) gives the sidebar of the docs folders that pullcue.dev publishes, `docs/installation`, `docs/usage/slack` and `docs/about`: their groups and the order of the pages. The guide for each place PullCue sends notifications has its own folder under `docs/usage`, and `docs/usage/slack` is the only one so far. `docs/about` has the pages for people deciding whether to use PullCue: Security and privacy, and the FAQ. Both repeat facts that no test compares with the code, so read them again when a permission, a scope, what is stored, what PullCue connects to or logs, a limit or a time changes. A page added to, removed from or renamed in any of these folders is changed there too. A test in `installpages` fails when the two differ. `docs/installation/install.md` is not listed, because pullcue.dev publishes it only as markdown. The site publishes every other page as markdown too, at the page's address with `.md` in place of the last slash, so the relative links between the files work for an agent. It also makes a page of [docs/SECURITY.md](docs/SECURITY.md), at `/security/`, and of [docs/SUPPORT.md](docs/SUPPORT.md), at `/support/`, so write both to make sense away from GitHub.
- **Tabs in the install pages.** Where the steps differ by install method, write a list between `<!-- tabs -->` and `<!-- /tabs -->`, whose items start with **Package.**, **Tarball.**, **Container.** or **Kubernetes.** in bold, in that order. An item for several names them all, as in **Package, tarball or container.** GitHub shows the list, and pullcue.dev shows one tab for each item. The [website's README](https://github.com/pullcue/website#tabs) has the details. Its build warns about a mistake in the markup.
- [CHANGELOG.md](CHANGELOG.md) follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/). A change that people who use or run PullCue will notice gets a line under **Unreleased** in the same piece of work, written for them. Say so there if an upgrade needs a new permission or a step by hand.
- Naming: write "PullCue", as one word, for the product and for the Slack and GitHub app names. Use "pullcue" only for the command, the binary, paths, URLs and variables.
- What a user sets up in a channel is a "channel notification" in Slack, on web pages and in the docs, or a "notification" where the channel is clear, and what it sends there is a "post". The code, the data store and the log call it a rule, and so do [docs/implementation.md](docs/implementation.md) and [docs/layout.md](docs/layout.md). Do not show users the word "rule" for it.
- Spelling: prose is British English, with "-ise" endings: "colour", "organisation", "authorise", and "licence" as a noun but "license" as a verb. Prose is the docs, the text users see in Slack and on web pages, log and error messages, and comments. Code keeps its usual American spellings: identifiers, variables, CSS, file names and URLs. So does anything another service names, such as GitHub's `organization` event, its **Authorize** button or its "Badge background color" setting.
- Do not refer to the project's author by name in code, docs, commit messages, or PRs. Call them "the developer", as in "in discussion with the developer" or "Approved: developer". There are two exceptions: a required `Co-Authored-By` trailer on commits and PRs, and the copyright, licence, trademark and security contact notices (`COPYRIGHT`, the Licence section of `README.md`, `docs/CLA.md`, `TRADEMARKS.md`, `docs/SECURITY.md` and the legal line, in `internal/legal` and `docs/implementation.md`), which name the copyright holder.

### Releases

- A release is made only when the developer says so, with the version they choose. Never create or push a tag otherwise.
- First give the version its section in [CHANGELOG.md](CHANGELOG.md): rename **Unreleased** to the version and the date, put a new, empty **Unreleased** above it, and update the links at the end of the file. The section becomes the release's notes, and the workflow fails if there is none. A release candidate needs no section, and uses what is under **Unreleased**.
- To make one, tag the commit on `main` with `v` and the version, such as `v1.0.0`, or `v1.0.0-rc.1` for a release candidate, and push the tag. [.github/workflows/release.yml](.github/workflows/release.yml) does the rest.
- What appears, with the version being the tag without its `v`: a GitHub release with its notes, the tarball, the `.deb` and the `.rpm` for amd64 and arm64 and a checksum file; the image `ghcr.io/pullcue/pullcue:<version>` for both platforms; and the chart `oci://ghcr.io/pullcue/charts/pullcue` at `<version>`, whose image tag defaults to the same version.
- A tag with a pre-release part, such as `-rc.1`, makes a pre-release, and its image is not tagged `latest`. Any other release also tags the image `latest`.
- `goreleaser release --snapshot --clean` builds everything a release would, and publishes nothing.

## Do not commit

- `local/`, the links to the main checkout's files, and `.devcontainer/*.local.*`: these are personal, machine-specific files (already in `.gitignore`).
- Credentials, tokens, or `.env` files.
