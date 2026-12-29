#!/bin/sh
# Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
# SPDX-License-Identifier: AGPL-3.0-only
#
# Runs after the package's files are removed, on removal and on upgrade.
# The user, /etc/pullcue and /var/lib/pullcue with pullcue.db are left for
# the administrator to delete.
set -e

if [ -d /run/systemd/system ]; then
	systemctl daemon-reload
fi
