#!/bin/sh
# Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
# SPDX-License-Identifier: AGPL-3.0-only
#
# Runs Google's Firestore emulator in a Docker container named
# pullcue-firestore, listening on 127.0.0.1:8089. The emulator keeps
# everything in memory, so stopping it empties it. It accepts any project
# and database name with no setup.
#
#   dev/firestore/emulator.sh start   start it and wait until it answers;
#                                     starting it while it runs does nothing
#   dev/firestore/emulator.sh stop    remove the container
#
# To point a test or PullCue at it: FIRESTORE_EMULATOR_HOST=127.0.0.1:8089
set -eu

# The Cloud SDK image that includes the emulators, pinned by version.
IMAGE=gcr.io/google.com/cloudsdktool/google-cloud-cli:596.0.0-emulators
NAME=pullcue-firestore
# PullCue's own port is 8080, which is also the emulator's default.
ADDR=127.0.0.1:8089

running() {
	[ -n "$(docker ps -q --filter "name=^$NAME\$")" ]
}

# answers succeeds when the emulator answers its root path with "Ok".
answers() {
	[ "$(curl -s --max-time 2 "http://$ADDR/" 2>/dev/null)" = Ok ]
}

start() {
	if ! running; then
		# A stopped container of the same name would block docker run.
		docker rm -f "$NAME" >/dev/null 2>&1 || true
		docker run -d --name "$NAME" -p "$ADDR:8089" "$IMAGE" \
			gcloud emulators firestore start --host-port=0.0.0.0:8089 >/dev/null
	fi
	i=0
	until answers; do
		i=$((i + 1))
		if [ "$i" -gt 120 ]; then
			echo "dev/firestore/emulator.sh: the emulator did not answer on $ADDR within 60 seconds" >&2
			docker logs --tail 20 "$NAME" >&2 || true
			exit 1
		fi
		if ! running; then
			echo "dev/firestore/emulator.sh: the container stopped" >&2
			docker logs --tail 20 "$NAME" >&2 || true
			exit 1
		fi
		sleep 0.5
	done
}

stop() {
	docker rm -f "$NAME" >/dev/null 2>&1 || true
}

case "${1:-}" in
start) start ;;
stop) stop ;;
*)
	echo "usage: dev/firestore/emulator.sh start|stop" >&2
	exit 2
	;;
esac
