#!/bin/sh
# SPDX-License-Identifier: AGPL-3.0-only
#
# Restores a dump made by deploy/backup.sh into the compose deployment next
# to this script, replacing the whole database:
#   deploy/restore.sh [-y] FILE
# It restores into a second database while the server keeps running, and
# only when that has worked stops the server, swaps the two and starts it
# again (which then applies any newer migrations). A damaged dump changes
# nothing. The database it replaced is kept, under the name printed at the
# end, until you drop it; to put it back:
#   deploy/restore.sh [-y] -u NAME
# This is also how an upgrade is rolled back: set NGCDB_IMAGE back to the
# old version in .env, then restore the before-<version> dump
# (docs/deploy.md).
set -eu
here=$(cd "$(dirname "$0")" && pwd)
usage() { echo "usage: $0 [-y] FILE | $0 [-y] -u NAME" >&2; exit 2; }
yes="" undo=""
while getopts yu: o; do
  case $o in
    y) yes=1 ;;
    u) undo=$OPTARG ;;
    *) usage ;;
  esac
done
shift $((OPTIND - 1))
if [ -n "$undo" ]; then
  [ $# -eq 0 ] || usage
  case $undo in *[!a-z0-9_]*) usage ;; ngcdb_replaced_*) ;; *) usage ;; esac
else
  [ $# -eq 1 ] || usage
  file=$1
  [ -f "$file" ] || { echo "no such file: $file" >&2; exit 1; }
fi

# --project-directory, not -f: -f skips docker-compose.override.yml, and
# the server would come back without the proxy settings kept there.
dc() { docker compose --project-directory "$here" "$@"; }
# sql DATABASE QUERY prints the bare result.
sql() { dc exec -T postgres psql -U ngcdb -d "$1" -v ON_ERROR_STOP=1 -qAtc "$2" < /dev/null; }
exists() { [ "$(sql postgres "SELECT count(*) FROM pg_database WHERE datname = '$1'")" = 1 ]; }

filled=""  # the database this run fills, dropped unless it goes live
stopped="" # set while the server is down because of this run
swapped=""
finish() {
  status=$?
  trap - EXIT
  [ -z "$filled" ] || dc exec -T postgres dropdb -U ngcdb --if-exists --force "$filled" < /dev/null || true
  [ -z "$stopped" ] || dc up -d --no-build server || true
  if [ "$status" != 0 ] && [ -z "$swapped" ]; then echo "not restored: the database is as it was" >&2; fi
  exit "$status"
}
trap finish EXIT
trap 'exit 1' HUP INT TERM

if [ -n "$undo" ]; then
  exists "$undo" || { echo "no database $undo" >&2; exit 1; }
  what=$undo
else
  dc exec -T postgres pg_restore --list < "$file" > /dev/null
  what=$file
fi
live=""
if exists ngcdb; then live=1; fi
if [ -z "$yes" ]; then
  printf 'Replace the ngcdb database with %s? [y/N] ' "$what"
  read -r answer
  [ "$answer" = y ] || [ "$answer" = Y ] || exit 1
fi

if [ -n "$undo" ]; then
  new=$undo
else
  # Both databases are on the disk for a while, and PostgreSQL stops if it
  # fills up.
  if [ -n "$live" ]; then
    need=$(sql postgres "SELECT pg_database_size('ngcdb') / 1024")
    free=$(dc exec -T postgres sh -c 'df -Pk "$PGDATA"' < /dev/null | awk 'NR == 2 { print $4 }')
    if [ "$free" -lt "$need" ]; then
      echo "the live database takes $((need / 1024)) MiB and the disk has $((free / 1024)) MiB free: make room for a second one (docs/deploy.md, \"Backups and restore\")" >&2
      exit 1
    fi
  fi
  new=ngcdb_restoring
  if exists "$new"; then
    echo "a database $new exists: another restore is running, or one was killed. If none is, drop it:" >&2
    echo "  docker compose exec postgres dropdb -U ngcdb $new" >&2
    exit 1
  fi
  dc exec -T postgres createdb -U ngcdb "$new" < /dev/null
  filled=$new
  dc exec -T postgres pg_restore -U ngcdb -d "$new" --no-owner --exit-on-error < "$file"
  # Every ngcdb database has one row here; another program's has no table.
  if [ "$(sql "$new" 'SELECT count(*) FROM schema_migrations WHERE NOT dirty')" != 1 ]; then
    echo "$file is not a dump of a working ngcdb database" >&2
    exit 1
  fi
fi

stopped=1
dc stop server
kept=ngcdb_replaced_$(date -u +%Y%m%d_%H%M%S)
# One transaction: either both names change or neither does. Anyone still
# connected (psql, a dump) is cut off, as a database in use can't be renamed.
dc exec -T postgres psql -U ngcdb -d postgres -v ON_ERROR_STOP=1 -q --single-transaction > /dev/null <<SQL
SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname IN ('ngcdb', '$new');
${live:+ALTER DATABASE ngcdb RENAME TO $kept;}
ALTER DATABASE $new RENAME TO ngcdb;
SQL
swapped=1 filled=""
dc up -d --no-build server
stopped=""
echo "restored $what"
if [ -n "$live" ]; then
  echo "The database it replaced is kept as $kept. To put it back:"
  echo "  $0 -u $kept"
  echo "Once the restored one is right, free its space:"
  echo "  docker compose exec postgres dropdb -U ngcdb $kept"
fi
others=$(sql postgres "SELECT datname || ' (' || pg_size_pretty(pg_database_size(datname)) || ')' FROM pg_database WHERE datname ~ '^ngcdb_replaced_' AND datname <> '$kept' ORDER BY 1")
[ -z "$others" ] || printf 'Also kept from earlier restores:\n%s\n' "$others"
