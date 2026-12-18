#!/bin/sh
# Runs before the package's files are unpacked, on install and on upgrade.
# Creates the group and the user the service runs as, if they are missing.
set -e

if ! getent group pullcue >/dev/null; then
	groupadd --system pullcue
fi

if ! getent passwd pullcue >/dev/null; then
	useradd --system --gid pullcue --home-dir /var/lib/pullcue \
		--no-create-home --shell /usr/sbin/nologin --comment PullCue pullcue
fi
