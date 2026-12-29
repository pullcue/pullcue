#!/bin/sh
# Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
# SPDX-License-Identifier: AGPL-3.0-only
#
# Runs after the package's files are in place, on install and on upgrade.
# The install neither enables nor starts the service. An upgrade restarts
# it if it was running. Without a running systemd, as in a container, it
# does nothing.
set -e

if [ -d /run/systemd/system ]; then
	systemctl daemon-reload
	systemctl try-restart pullcue.service
fi
