# AGENTS.md

Guidance for AI coding agents working in this repository.

## Project

Pull Cue is a Go service. A fuller description will be added later. Until then, design notes live in [docs/](docs/):

- [docs/design.md](docs/design.md): the app from the outside: hosting, GitHub and Slack apps, configuration (proposed)
- [docs/features.md](docs/features.md): what it does for users: account linking and notifications (proposed)
- [docs/implementation.md](docs/implementation.md): how it works inside: events, API calls, storage, timers (proposed)
- [docs/install.md](docs/install.md): intended install process (proposed)

Keep each document to its subject. A webhook event, an API call or a storage key belongs in implementation.md, not in design.md or features.md.

Nothing in those documents is built yet. Treat them as the current intent, not as a description of existing code.

## Development environment

- Development happens in the dev container defined in [.devcontainer/devcontainer.json](.devcontainer/devcontainer.json) (Go 1.27, GitHub CLI).
- Secrets (`GITHUB_TOKEN`, `SLACK_*`) come from the host environment. Never write them to files or commit them.
- Port 8080 is forwarded for the HTTP server that receives webhooks and events.

## Conventions

- Standard Go tooling: `gofmt`, `go vet`, `go test ./...`. Lint with `golangci-lint`.
- Keep changes small and focused. Don't add dependencies without a clear reason.
- Update the docs in [docs/](docs/) when a change affects the design or install process.
- Naming: write "Pull Cue" when talking about the product. Use "PullCue" where the name should be one word, such as the Slack and GitHub app names. Use "pullcue" only for the command, the binary, paths, URLs and variables.
- Do not refer to the project's author by name in code, docs, commit messages, or PRs. Call them "the developer", as in "in discussion with the developer" or "Approved: developer". The one exception is a required `Co-Authored-By` trailer on commits and PRs.

## Do not commit

- `/local/` and `.devcontainer/*.local.*`: these are personal, machine-specific files (already in `.gitignore`).
- Credentials, tokens, or `.env` files.
