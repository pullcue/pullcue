#!/bin/sh
# Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
# SPDX-License-Identifier: AGPL-3.0-only
#
# Prints the release notes for a version: its section of CHANGELOG.md,
# without the heading. A pre-release, such as 0.1.0-rc.1, that has no
# section of its own gets what is under Unreleased. Fails if there is
# nothing to print. Run it from the repository root. The release workflow
# does, with the tag's version.
set -eu

version=${1:?usage: dev/release/notes.sh <version>}

# section prints what is between a version's heading and the next one, or
# the links at the end of the file.
section() {
	awk -v heading="## [$1]" '
		/^## / || /^\[[^]]*\]: / { on = 0 }
		on
		index($0, heading) == 1 { on = 1 }
	' CHANGELOG.md | sed '/./,$!d'
}

notes=$(section "$version")
case $version in
*-*) [ -n "$notes" ] || notes=$(section Unreleased) ;;
esac
if [ -z "$notes" ]; then
	echo "CHANGELOG.md has no notes for $version" >&2
	exit 1
fi
printf '%s\n' "$notes"
