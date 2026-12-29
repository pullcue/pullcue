#!/bin/sh
# Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
# SPDX-License-Identifier: AGPL-3.0-only
#
# Runs a pinned Chromium in a throwaway Docker container, driven over its
# standard input and output with Chrome's DevTools protocol. The browser
# tests start it. To run them, use dev/browser/test.sh.
#
#   dev/browser/chromium.sh pull                  get the image if it is missing
#   dev/browser/chromium.sh <directory> <flag>... run Chromium with the flags
#
# The container is named $PULLCUE_BROWSER_NAME. It sees the directory under
# the same path, for the files the browser downloads and uploads. It ends, and
# is removed, when its standard input closes.
set -eu

# A whole Chromium, pinned by version and by the digest that covers both amd64
# and arm64. The smaller headless builds, such as chromedp/headless-shell,
# never keep a page for the Back button, which the tests are about. Only the
# browser is used, not Selenium.
IMAGE=selenium/standalone-chromium:156.0.8078.149-20261212@sha256:d0e779c70b1a656007100111274aebef9e40075a24bb6c138de2025de092e1b3

if [ "${1:-}" = pull ]; then
	docker image inspect "$IMAGE" >/dev/null 2>&1 || docker pull "$IMAGE"
	exit
fi
dir=$1
shift

# The container shares this machine's network, so that the browser reaches a
# server that listens on 127.0.0.1 only, and nothing has to listen for the
# browser. Chromium's own sandbox does not start in a container, and the only
# pages it opens are the tests'. The shell gives Chromium its two pipes as
# the file descriptors it wants them on, 3 and 4.
exec docker run --rm -i --name "${PULLCUE_BROWSER_NAME:-pullcue-browser}" \
	--network host --shm-size 256m --user "$(id -u):$(id -g)" -e HOME=/tmp -v "$dir:$dir" \
	--entrypoint /bin/sh "$IMAGE" -c 'exec chromium "$@" 3<&0 4>&1 </dev/null >&2' sh \
	--headless --no-sandbox --no-first-run --remote-debugging-pipe --user-data-dir=/tmp/profile "$@"
