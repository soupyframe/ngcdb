#!/bin/sh
# SPDX-License-Identifier: AGPL-3.0-only
#
# Restores a dump made by deploy/backup.sh into the compose deployment next
# to this script, replacing the whole database:
#   deploy/restore.sh [-y] FILE
# It stops the server, recreates the database, restores the dump and starts
# the server again (which then applies any newer migrations). This is also
# how an upgrade is rolled back: set NGCDB_IMAGE back to the old version in
# .env, then restore the before-<version> dump (docs/deploy.md).
set -eu
here=$(cd "$(dirname "$0")" && pwd)
yes=""
if [ "${1:-}" = "-y" ]; then yes=1; shift; fi
file=${1:?usage: $0 [-y] FILE}
[ -f "$file" ] || { echo "no such file: $file" >&2; exit 1; }
# --project-directory, not -f: -f skips docker-compose.override.yml, and
# the server would come back without the proxy settings kept there.
dc() { docker compose --project-directory "$here" "$@"; }
dc exec -T postgres pg_restore --list < "$file" > /dev/null
if [ -z "$yes" ]; then
  printf 'Replace the ngcdb database with %s? [y/N] ' "$file"
  read -r answer
  [ "$answer" = y ] || [ "$answer" = Y ] || { echo "not restored"; exit 1; }
fi
dc stop server
dc exec -T postgres dropdb -U ngcdb --if-exists --force ngcdb
dc exec -T postgres createdb -U ngcdb ngcdb
dc exec -T postgres pg_restore -U ngcdb -d ngcdb --no-owner --exit-on-error < "$file"
dc up -d --no-build server
echo "restored $file"
