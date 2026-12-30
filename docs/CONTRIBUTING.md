# Contributing to PullCue

## Before you start

Report a bug as an [issue](https://github.com/pullcue/pullcue/issues).

For anything larger than a small fix, describe it in a
[discussion](https://github.com/pullcue/pullcue/discussions) first, so that you
don't spend time on a change that won't be accepted.

Report security problems as the [security policy](SECURITY.md) says, not in an
issue, a discussion or a pull request.

## Accept the contributor agreement

PullCue can accept your contribution only after you accept the
[PullCue Contributor Licence Agreement](CLA.md). Read it first. You keep the
ownership of your work, and you allow PullCue to license it under other terms as
well as the AGPL, including commercial ones.

To accept it, post this comment on your first pull request, from the GitHub
account that opened it:

> I have read the PullCue Contributor Licence Agreement, version 1.0, and I accept it.

The comment records your GitHub account, the version and the date. It covers your
later contributions too, until the agreement has a new version.

If you contribute on behalf of an employer or another organisation, someone
authorised to act for it must accept the agreement. Name the organisation in the
comment, and say that you are authorised to accept for it.

## Make the change

[AGENTS.md](../AGENTS.md) has the project's principles and conventions, for people
as well as for AI agents. The parts about worktrees, the development apps and
testing against GitHub and Slack are for the maintainers' own setup.

Before you open a pull request, run:

```sh
gofmt -l .
go vet ./...
golangci-lint run
go test ./...
```

`gofmt` should print nothing. CI runs these and a few more checks.

## Licence

PullCue Core is licensed under [AGPL-3.0-only](../LICENSE), with
[additional terms](../COPYRIGHT) under section 7 of that licence. PullCue's
logos and other artwork are [licensed separately](../TRADEMARKS.md).
