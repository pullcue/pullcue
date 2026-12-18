#!/bin/sh
# Runs after the package's files are in place, on install and on upgrade.
# The install neither enables nor starts the service. An upgrade restarts
# it if it was running. Without a running systemd, as in a container, it
# does nothing.
set -e

if [ -d /run/systemd/system ]; then
	systemctl daemon-reload
	systemctl try-restart pullcue.service
fi
