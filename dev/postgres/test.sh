#!/bin/sh
# Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
# SPDX-License-Identifier: AGPL-3.0-only
#
# Runs the tests that need Postgres, and fails if any of them did not run.
# Without a server those tests skip, so go test ./... alone cannot tell whether
# they passed.
#
# Run it from the repository root: dev/postgres/test.sh [<version>]
# The version is one that dev/postgres/postgres.sh takes, such as 15.20, and the
# newest release unless it is given. It starts Postgres if it is not running,
# and stops it afterwards only if it started it. It fails if a test whose name
# contains "Postgres" was skipped, or if no such test ran.
set -eu

here=$(cd "$(dirname "$0")" && pwd)
postgres=$here/postgres.sh

out=${TMPDIR:-/tmp}/pullcue-postgres-test.$$
started=
cleanup() {
	rm -f "$out"
	if [ -n "$started" ]; then
		"$postgres" stop
	fi
}
trap cleanup EXIT
trap 'exit 2' HUP INT TERM

if [ -z "$(docker ps -q --filter 'name=^pullcue-postgres$')" ]; then
	started=yes
fi
"$postgres" start "${1:-}"

status=0
PULLCUE_TEST_POSTGRES_URL=postgres://postgres:postgres@127.0.0.1:5439/postgres \
	go test -race -count=1 -v -run Postgres ./internal/store ./internal/queue ./internal/records ./internal/app ./cmd/pullcue >"$out" 2>&1 || status=$?
if [ "$status" -ne 0 ]; then
	cat "$out"
	echo "dev/postgres/test.sh: go test failed" >&2
	exit 1
fi

if grep -E -- '--- SKIP: [^ ]*Postgres' "$out" >&2; then
	echo "dev/postgres/test.sh: the tests above were skipped" >&2
	exit 1
fi
if ! grep -E -q -- '--- PASS: [^ ]*Postgres' "$out"; then
	echo "dev/postgres/test.sh: no test with Postgres in its name ran" >&2
	exit 1
fi
