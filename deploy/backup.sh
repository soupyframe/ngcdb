#!/bin/sh
# SPDX-License-Identifier: AGPL-3.0-only
#
# Dumps the ngcdb database from the compose deployment next to this script
# (pg_dump custom format) and removes dumps older than KEEP days:
#   deploy/backup.sh [-d DIR] [-k KEEP_DAYS] [-l LABEL]
# DIR defaults to ./backups beside this script, KEEP to 14, LABEL to
# "scheduled"; use before-<version> ahead of an upgrade. Prints the file.
# Restore with deploy/restore.sh FILE.
set -eu
here=$(cd "$(dirname "$0")" && pwd)
dir="$here/backups" keep=14 label=scheduled
while getopts d:k:l: o; do
  case $o in
    d) dir=$OPTARG ;;
    k) keep=$OPTARG ;;
    l) label=$OPTARG ;;
    *) echo "usage: $0 [-d DIR] [-k KEEP_DAYS] [-l LABEL]" >&2; exit 2 ;;
  esac
done
case $label in *[!A-Za-z0-9._-]*) echo "label: letters, digits, . _ - only" >&2; exit 2 ;; esac
mkdir -p "$dir"
chmod 700 "$dir"
file="$dir/ngcdb-$(date -u +%Y%m%dT%H%M%SZ)-$label.dump"
umask 077
docker compose --project-directory "$here" exec -T postgres \
  pg_dump -U ngcdb -d ngcdb --format=custom --no-owner > "$file.part"
# A dump that pg_restore can't list is not a backup.
docker compose --project-directory "$here" exec -T postgres pg_restore --list < "$file.part" > /dev/null
mv "$file.part" "$file"
find "$dir" -name 'ngcdb-*.dump' -type f -mtime +"$keep" -exec rm -f {} +
echo "$file"
