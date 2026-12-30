#!/bin/sh
# Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
# SPDX-License-Identifier: AGPL-3.0-only
#
# Runs the tests that need the Firestore emulator, and fails if any of them
# did not run. Without the emulator those tests skip, so go test ./... alone
# cannot tell whether they passed.
#
# Run it from the repository root: dev/firestore/test.sh
# It starts the emulator if it is not running, and stops it afterwards only
# if it started it. It fails if a test whose name contains "Firestore" was
# skipped, or if no such test ran.
set -eu

here=$(cd "$(dirname "$0")" && pwd)
emulator=$here/emulator.sh

started=
if [ -z "$(docker ps -q --filter 'name=^pullcue-firestore$')" ]; then
	"$emulator" start
	started=yes
fi

out=${TMPDIR:-/tmp}/pullcue-firestore-test.$$
cleanup() {
	rm -f "$out"
	if [ -n "$started" ]; then
		"$emulator" stop
	fi
}
trap cleanup EXIT
trap 'exit 2' HUP INT TERM

status=0
FIRESTORE_EMULATOR_HOST=127.0.0.1:8089 \
	go test -race -count=1 -v ./internal/store/... ./cmd/... >"$out" 2>&1 || status=$?
# Of the tests of these packages, only some need the emulator.
FIRESTORE_EMULATOR_HOST=127.0.0.1:8089 \
	go test -race -count=1 -v -run Firestore ./internal/app ./internal/queue ./internal/records >>"$out" 2>&1 || status=$?
if [ "$status" -ne 0 ]; then
	cat "$out"
	echo "dev/firestore/test.sh: go test failed" >&2
	exit 1
fi

if grep -E -- '--- SKIP: [^ ]*Firestore' "$out" >&2; then
	echo "dev/firestore/test.sh: the tests above were skipped" >&2
	exit 1
fi
if ! grep -E -q -- '--- PASS: [^ ]*Firestore' "$out"; then
	echo "dev/firestore/test.sh: no test with Firestore in its name ran" >&2
	exit 1
fi
