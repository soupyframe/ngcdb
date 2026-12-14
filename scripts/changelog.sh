#!/bin/sh
# SPDX-License-Identifier: AGPL-3.0-only
#
# Prints a version's section of CHANGELOG.md, without its heading: the
# notes of its GitHub release. Fails if the version has none, so a release
# can't go out undocumented. A pre-release (v1.0.0-rc.1) uses its
# version's section, or Unreleased while that has none.
#   scripts/changelog.sh v1.0.0
set -eu
cd "$(dirname "$0")/.."
version=${1:?usage: scripts/changelog.sh VERSION (for example v1.0.0)}
version=${version#v}
base=${version%%-*}
section() {
	awk -v want="$1" '
		/^## / { if (on) exit; split($0, h, " "); on = (h[2] == want); next }
		on { print }
	' CHANGELOG.md | sed -e '/./,$!d'
}
notes=$(section "$base")
if [ -z "$notes" ] && [ "$base" != "$version" ]; then
	notes=$(section Unreleased)
fi
if [ -z "$notes" ]; then
	echo "CHANGELOG.md has no section \"## $base\"" >&2
	exit 1
fi
printf '%s\n' "$notes"
