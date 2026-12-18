#!/bin/sh
# Runs before the package's files are removed, on removal and on upgrade.
# On removal it stops and disables the service. On upgrade it does nothing,
# and the new package's postinstall restarts the service.
set -e

# The deb package passes "remove" on removal, the rpm package 0.
case "$1" in
remove | 0) ;;
*) exit 0 ;;
esac

if [ -d /run/systemd/system ]; then
	systemctl stop pullcue.service || true
fi

if command -v systemctl >/dev/null 2>&1; then
	systemctl disable pullcue.service || true
fi
