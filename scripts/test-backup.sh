#!/bin/sh
# SPDX-License-Identifier: AGPL-3.0-only
#
# Tests deploy/backup.sh and deploy/restore.sh in a throwaway compose
# project (PostgreSQL, and a stand-in for the server), removed at the end:
#   scripts/test-backup.sh
# Needs Docker. It never touches a real deployment: the scripts are copied
# to a temporary directory with a compose file and project name of its own.
set -eu
repo=$(cd "$(dirname "$0")/.." && pwd)
dir=$(mktemp -d)
export COMPOSE_PROJECT_NAME="ngcdb-backup-test-$$"
unset COMPOSE_FILE COMPOSE_PROFILES
dc() { docker compose --project-directory "$dir" "$@"; }
trap 'dc down -v --timeout 1 > /dev/null 2>&1 || true; rm -rf "$dir"' EXIT
trap 'exit 1' HUP INT TERM

cp "$repo/deploy/backup.sh" "$repo/deploy/restore.sh" "$dir"
image=$(sed -n 's/^ *image: \(postgres:.*\)$/\1/p' "$repo/deploy/docker-compose.yml")
cat > "$dir/docker-compose.yml" <<YAML
services:
  postgres:
    image: $image
    environment: {POSTGRES_DB: ngcdb, POSTGRES_USER: ngcdb, POSTGRES_PASSWORD: test}
    tmpfs: [/var/lib/postgresql/data]
    healthcheck: {test: ["CMD-SHELL", "pg_isready -h 127.0.0.1 -U ngcdb -d ngcdb"], interval: 1s, retries: 60}
  server:
    image: $image
    command: [sleep, infinity]
    init: true
YAML

# A docker that damages what passes through it, to order.
mkdir "$dir/shim"
real=$(command -v docker)
cat > "$dir/shim/docker" <<SH
#!/bin/sh
case "\$FAKE:\$*" in
  cut-dump:*pg_dump*) "$real" "\$@" | head -c 150000 ;;
  full-disk:*'df -Pk'*) printf 'Filesystem 1024-blocks Used Available\nx 9 9 1\n' ;;
  no-swap:*--single-transaction*) echo 'ERROR: no swap' >&2; exit 1 ;;
  *) exec "$real" "\$@" ;;
esac
SH
chmod +x "$dir/shim/docker"

n=0
ok() { n=$((n + 1)); echo "ok $n - $1"; }
fail() { echo "FAILED: $1" >&2; [ ! -f "$dir/out" ] || sed 's/^/  | /' "$dir/out" >&2; exit 1; }
is() { [ "$2" = "$3" ] || fail "$1: got '$2', want '$3'"; ok "$1"; }
q() { dc exec -T postgres psql -U ngcdb -d "$1" -v ON_ERROR_STOP=1 -qAtc "$2" < /dev/null; }
marker() { q "${1:-ngcdb}" "SELECT v FROM marker"; }
databases() { q postgres "SELECT string_agg(regexp_replace(datname, '[0-9]{8}_[0-9]{6}', 'TIME'), ' ' ORDER BY datname) FROM pg_database WHERE datname LIKE 'ngcdb%'"; }
server() { docker inspect -f '{{.State.Running}} {{.State.StartedAt}}' "$(dc ps -aq server)"; }
# refused LABEL WANT ARGS...: restore.sh fails saying WANT, and neither the
# database nor the server noticed.
refused() {
  label=$1 want=$2 before="$(databases) $(marker) $(server)"
  shift 2
  if "$dir/restore.sh" "$@" > "$dir/out" 2>&1; then fail "$label: it succeeded"; fi
  grep -q "$want" "$dir/out" || fail "$label: no '$want'"
  is "$label" "$(databases) $(marker) $(server)" "$before"
}

dc up -d --wait > /dev/null 2>&1 || fail "the test project did not start"
q ngcdb "CREATE TABLE schema_migrations (version bigint PRIMARY KEY, dirty boolean NOT NULL);
  INSERT INTO schema_migrations VALUES (1, false);
  CREATE TABLE marker (v text); INSERT INTO marker VALUES ('first');
  CREATE TABLE item (id int PRIMARY KEY, v text UNIQUE);
  INSERT INTO item SELECT i, md5(i::text) FROM generate_series(1, 20000) i"

# Backup: keeps what other labels made, and removes only its own old dumps.
mkdir "$dir/backups"
for f in 20260101T000000Z-scheduled 20260101T000000Z-before-1.0.0 20260101T000000Z-not-scheduled; do
  : > "$dir/backups/ngcdb-$f.dump"
  touch -d '20 days ago' "$dir/backups/ngcdb-$f.dump"
done
good=$("$dir/backup.sh")
[ -s "$good" ] || fail "no dump at $good"
is "a scheduled run removes only old scheduled dumps" \
  "$(cd "$dir/backups" && ls | grep 20260101 | tr '\n' ' ')" \
  "ngcdb-20260101T000000Z-before-1.0.0.dump ngcdb-20260101T000000Z-not-scheduled.dump "
if FAKE=cut-dump PATH="$dir/shim:$PATH" "$dir/backup.sh" -l cut > "$dir/out" 2>&1; then fail "a cut-off dump passed as a backup"; fi
is "a cut-off dump fails the backup and leaves no file" "$(ls "$dir/backups" | grep -c cut || true)" 0

# Restore: what can't be restored changes nothing.
q ngcdb "UPDATE marker SET v = 'second'"
size=$(wc -c < "$good")
head -c $((size * 9 / 10)) "$good" > "$dir/cut.dump"
dc exec -T postgres pg_restore --list < "$dir/cut.dump" > /dev/null || fail "the cut-off dump should still list"
refused "a cut-off dump changes nothing" "not restored: the database is as it was" -y "$dir/cut.dump"
echo nonsense > "$dir/text.dump"
refused "a file that is no dump changes nothing" "not restored" -y "$dir/text.dump"
dc exec -T postgres pg_dump -U ngcdb -d ngcdb --format=custom -t marker < /dev/null > "$dir/other.dump"
refused "another program's dump changes nothing" "schema_migrations" -y "$dir/other.dump"
refused "an unknown copy changes nothing" "no database ngcdb_replaced_1" -y -u ngcdb_replaced_1
refused "answering no changes nothing" "Replace the ngcdb database" "$good" < /dev/null
FAKE=full-disk PATH="$dir/shim:$PATH"
export FAKE PATH
refused "too little disk changes nothing" "make room" -y "$good"
FAKE=no-swap
if "$dir/restore.sh" -y "$good" > "$dir/out" 2>&1; then fail "a restore that couldn't swap succeeded"; fi
is "a failed swap leaves the live database" "$(databases) $(marker)" "ngcdb second"
case $(server) in true*) ok "and starts the server again" ;; *) fail "the server is down" ;; esac
unset FAKE

# A good one goes live, even with someone connected, and the old one is kept.
dc exec -T postgres psql -U ngcdb -d ngcdb -c 'SELECT pg_sleep(600)' < /dev/null > /dev/null 2>&1 &
sleep 1
was=$(server)
"$dir/restore.sh" -y "$good" > "$dir/out" 2>&1 || fail "the restore failed"
is "a good dump goes live" "$(marker)" first
is "with its constraints" "$(q ngcdb "SELECT count(*) FROM pg_constraint WHERE conrelid = 'item'::regclass AND contype IN ('p', 'u')")" 2
is "the replaced database is kept" "$(databases)" "ngcdb ngcdb_replaced_TIME"
kept=$(sed -n 's/^The database it replaced is kept as \(.*\)\. To put it back:$/\1/p' "$dir/out")
is "as it was, under the name printed" "$(marker "$kept")" second
case $(server) in "$was") fail "the server was not restarted" ;; true*) ok "the server is back up" ;; *) fail "the server is down" ;; esac

sleep 1 # copies are named by the second
"$dir/restore.sh" -y -u "$kept" > "$dir/out" 2>&1 || fail "putting the copy back failed"
is "a kept copy goes back" "$(marker)" second
is "and what it replaced is kept" "$(databases)" "ngcdb ngcdb_replaced_TIME"

dc stop --timeout 1 server > /dev/null 2>&1
dc exec -T postgres dropdb -U ngcdb --force ngcdb < /dev/null
"$dir/restore.sh" -y "$good" > "$dir/out" 2>&1 || fail "the restore without a live database failed"
is "a lost database is restored" "$(marker)" first
case $(server) in true*) ok "and the server started" ;; *) fail "the server is down" ;; esac
echo "all $n checks passed"
