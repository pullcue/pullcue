# AGENTS.md

Guidance for AI coding agents working in this repository.

## Project

Pull Cue watches pull requests on GitHub and tells people in Slack when something needs their attention. It is a self-hosted Go service: one static binary, shipped as a tarball, OS packages and a container image. Each customer runs their own deployment and registers their own GitHub App and Slack App pointing at it. There is no hosted version.

What it does for users:

- **Account linking.** Each user links their GitHub account to their Slack account once: they run `/pullcue connect` in Slack and authorize with GitHub. Links are proven this way, never guessed from email or SSO.
- **Personal notifications.** Slack DMs to a PR's author when the PR has all the reviews it needs, when its checks fail, or when a workflow fails after it merges. Users choose which on the App Home tab.
- **Channel notifications.** Posts to Slack channels, driven by rules that users manage from the channel itself: `/pullcue list` and `/pullcue add` open forms there. A rule names repositories, and usually a GitHub team requested as reviewer, optionally narrowed by labels. Pull Cue posts once per PR per channel, then reports approval, merge and close as a thread reply, a new message or a reaction. There is no admin role: anyone whose linked GitHub account can read a rule's repositories can manage it.

How it runs:

- GitHub sends webhooks to Pull Cue's HTTP server. Slack is reached over Socket Mode, an outbound websocket, so the webhook endpoint is the only thing exposed.
- All configuration is environment variables, from the process environment or from `settings.env` and `secrets.env`. It is read once at startup, so a change means a restart. On first install, a setup mode serves a wizard that registers the GitHub App and generates the Slack App manifest.
- State lives in a key-value store: account links, user settings, channel rules, and a record of each PR and the notifications sent for it. The backends are an embedded bbolt file, the default, and Cloud Firestore.
- When it starts, and after a failure, Pull Cue asks GitHub to redeliver the webhooks it missed (GitHub keeps 3 days) and sends the notifications still due.

Principles to respect in any change:

- **One notification per change of state.** Repeated webhooks, re-run checks, catch-up and several running copies must never send a message twice.
- **One product for every size.** The same binary and variables serve one personal repository on a free Slack workspace and several GitHub organizations on Slack Enterprise Grid. Nothing is configured by size, GitHub installations and Slack workspaces are always lists, and no paid plan is required.
- **Small permissions.** Pull Cue never reads repository contents and never writes app credentials.
- **Slack stays at the edges.** Features send through the neutral `chat` package, and Slack's own screens live in one package that calls the same operations as anything else would. Another chat platform can then be added later. See [docs/layout.md](docs/layout.md#the-chat-platform).
- **The simplest mechanism that works.** Prefer a restart to live reloading, and don't add features nobody asked for.

The details are in [docs/](docs/). Read the one that covers your change:

- [docs/design.md](docs/design.md): the app from the outside: hosting, GitHub and Slack apps, configuration (proposed)
- [docs/features.md](docs/features.md): what it does for users: account linking and notifications (proposed)
- [docs/implementation.md](docs/implementation.md): how it works inside: events, API calls, storage, timers (proposed)
- [docs/install.md](docs/install.md): intended install process (proposed)
- [docs/layout.md](docs/layout.md): how the Go code is organised: packages and their main objects (proposed)

Keep each document to its subject. A webhook event, an API call or a storage key belongs in implementation.md, not in design.md or features.md. A package or an object belongs in layout.md.

Nothing in those documents is built yet. Treat them as the current intent, not as a description of existing code.

## Development environment

- Development happens in the dev container defined in [.devcontainer/devcontainer.json](.devcontainer/devcontainer.json) (Go 1.27, GitHub CLI).
- Secrets (`GITHUB_TOKEN`, `SLACK_*`) come from the host environment. Never write them to files or commit them.
- Port 8080 is forwarded for the HTTP server that receives webhooks and events.

## Conventions

- Standard Go tooling: `gofmt`, `go vet`, `go test ./...`. Lint with `golangci-lint`.
- Work on `main` until further notice. Commit directly to it and do not create a branch for a change, even if your own defaults say to branch first. The developer will say when this changes.
- Keep changes small and focused. Don't add dependencies without a clear reason.
- Update the docs in [docs/](docs/) when a change affects the design or install process.
- Naming: write "Pull Cue" when talking about the product. Use "PullCue" where the name should be one word, such as the Slack and GitHub app names. Use "pullcue" only for the command, the binary, paths, URLs and variables.
- Do not refer to the project's author by name in code, docs, commit messages, or PRs. Call them "the developer", as in "in discussion with the developer" or "Approved: developer". The one exception is a required `Co-Authored-By` trailer on commits and PRs.

## Do not commit

- `/local/` and `.devcontainer/*.local.*`: these are personal, machine-specific files (already in `.gitignore`).
- Credentials, tokens, or `.env` files.
