#!/bin/sh
# Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
# SPDX-License-Identifier: AGPL-3.0-only
#
# Runs the tests of the setup pages that need a browser, and fails if any of
# them did not run. Without the browser they skip, so go test ./... alone
# cannot tell whether they passed.
#
#   dev/browser/test.sh
#
# It needs Docker, and nothing else. The browser is a pinned Chromium in a
# container, which chromium.sh runs and which is gone when this ends. The
# image stays, for the next time. Nothing uses port 8080, and nothing reaches
# GitHub or Slack. No workflow runs this.
set -eu

here=$(cd "$(dirname "$0")" && pwd)
cd "$here/../.."

PULLCUE_BROWSER=$here/chromium.sh
PULLCUE_BROWSER_NAME=pullcue-browser-$$
export PULLCUE_BROWSER PULLCUE_BROWSER_NAME

# The tests keep their files here too, so that none is left when the tests
# are stopped halfway.
TMPDIR=$(mktemp -d)
export TMPDIR
out=$TMPDIR/out
cleanup() {
	docker rm -f "$PULLCUE_BROWSER_NAME" >/dev/null 2>&1 || true
	rm -rf "$TMPDIR"
}
trap cleanup EXIT
trap 'exit 2' HUP INT TERM

"$PULLCUE_BROWSER" pull

status=0
go test -race -count=1 -v -run '^TestInBrowser$' ./internal/setup >"$out" 2>&1 || status=$?
if [ "$status" -ne 0 ]; then
	cat "$out"
	echo "dev/browser/test.sh: go test failed" >&2
	exit 1
fi

if grep -E -- '--- SKIP: ' "$out" >&2; then
	echo "dev/browser/test.sh: the tests above were skipped" >&2
	exit 1
fi
if ! grep -E -- '--- PASS: TestInBrowser/' "$out"; then
	echo "dev/browser/test.sh: no browser test ran" >&2
	exit 1
fi
