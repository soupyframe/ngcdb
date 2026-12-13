#!/bin/sh
# SPDX-License-Identifier: AGPL-3.0-only
#
# Seeds a running ngcdb with the example's hosts and config contexts:
#   NGCDB_URL=http://localhost:8080 NGCDB_TOKEN=... ./seed.sh
# Safe to re-run: existing CIs are left alone and contexts are upserts.
set -eu
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
: "${NGCDB_URL:=http://localhost:8080}"
: "${NGCDB_TOKEN:?set NGCDB_TOKEN}"
NGCDB_URL=${NGCDB_URL%/}
export NGCDB_URL NGCDB_TOKEN
ctl() { (cd "$repo" && go run ./cmd/ngcdbctl "$@"); }

api() { # METHOD PATH [BODY]
  curl -fsS -X "$1" -H "Authorization: Bearer $NGCDB_TOKEN" -H 'Content-Type: application/json' \
    ${3:+--data "$3"} "$NGCDB_URL$2"
}

# ci TYPE NAME JSON-BODY: create the CI unless one of that type and name exists; print its id.
ci() {
  id=$(api GET "/api/v1/cis?type=$1&name=$2" | sed -n 's/^ *"id": "\([0-9a-f-]*\)",*$/\1/p' | head -n 1)
  if [ -z "$id" ]; then
    id=$(api POST /api/v1/cis "$3" | sed -n 's/^  "id": "\([0-9a-f-]*\)",*$/\1/p')
    echo "created $1 $2" >&2
  fi
  echo "$id"
}

# edge TYPE FROM-ID TO-ID ATTRS-JSON: create an intended relationship unless it exists.
edge() {
  code=$(curl -sS -o /dev/null -w '%{http_code}' -X POST -H "Authorization: Bearer $NGCDB_TOKEN"     -H 'Content-Type: application/json'     --data "{\"type\":\"$1\",\"from_ci\":\"$2\",\"to_ci\":\"$3\",\"kind\":\"intended\",\"attributes\":$4}"     "$NGCDB_URL/api/v1/relationships")
  case $code in
    201) echo "created $1 edge" >&2 ;;
    409) ;; # already there
    *) echo "edge $1 $2 -> $3: HTTP $code" >&2; exit 1 ;;
  esac
}

ctl schema apply schema-packs/infra

app01=$(ci vm app01 '{"type":"vm","name":"app01","owner":"web-team","tags":["pci"],
  "intended":{"environment":"prod","role":["web"],"fqdn":"app01.example.local","vcpus":2,"memory_mb":4096}}')
app02=$(ci vm app02 '{"type":"vm","name":"app02","owner":"web-team",
  "intended":{"environment":"prod","role":["web"],"fqdn":"app02.example.local"}}')
db01=$(ci vm db01 '{"type":"vm","name":"db01","owner":"dba",
  "intended":{"environment":"prod","role":["db"],"fqdn":"db01.example.local"},
  "observed":{"ip_addresses":["192.0.2.21"]}}')
ci vm dev01 '{"type":"vm","name":"dev01","intended":{"environment":"dev","role":["web"],"fqdn":"dev01.example.local"}}' >/dev/null
ci server hv-01 '{"type":"server","name":"hv-01","intended":{"environment":"dev","role":["hypervisor"],"fqdn":"hv-01.example.local"}}' >/dev/null

# Certificates are not inventory hosts; certificates.yml reads them with the ngcdb.cmdb.cis lookup.
# Where each is served is a secured_by edge from the host, with the port on the edge.
www=$(ci certificate www.example.com '{"type":"certificate","name":"www.example.com","owner":"web-team",
  "intended":{"domains":["www.example.com","example.com"],"challenge":"http-01","environment":"prod"}}')
dbcert=$(ci certificate db.example.local '{"type":"certificate","name":"db.example.local","owner":"dba",
  "intended":{"domains":["db.example.local"],"challenge":"dns-01","environment":"prod"}}')
edge secured_by "$app01" "$www" '{"port":443}'
edge secured_by "$app02" "$www" '{"port":443}'
edge secured_by "$db01" "$dbcert" '{"port":5432}'

# Applications and a service: not inventory hosts, but impact follows them.
# The shop runs on app01 and app02 and needs the database on db01.
shopweb=$(ci application shop-web '{"type":"application","name":"shop-web","owner":"web-team",
  "intended":{"product":"nginx","environment":"prod","url":"https://www.example.com/","listen_ports":[443]}}')
shopdb=$(ci application shop-db '{"type":"application","name":"shop-db","owner":"dba",
  "intended":{"product":"postgresql","environment":"prod","listen_ports":[5432]}}')
shop=$(ci service shop '{"type":"service","name":"shop","owner":"web-team",
  "intended":{"environment":"prod","criticality":"high","support_hours":"24x7","url":"https://www.example.com/"}}')
edge deployed_on "$shopweb" "$app01" '{}'
edge deployed_on "$shopweb" "$app02" '{}'
edge deployed_on "$shopdb" "$db01" '{}'
edge depends_on "$shopweb" "$shopdb" '{"port":5432}'
edge depends_on "$shop" "$shopweb" '{}'

# Installed packages, as the ngcdb.cmdb.facts role would send them; packages.yml queries them.
ctl ingest -source example-packages "$here/packages.ingest.yaml"

ctl context apply "$here/contexts"

# A per-host override: what used to be host_vars/app01.yml.
api PUT /api/v1/config-contexts/host-app01 "{\"scope_kind\":\"instance\",\"scope_value\":\"$app01\",
  \"description\":\"Per-host overrides for app01\",\"data\":{\"nginx\":{\"worker_processes\":8}}}" >/dev/null
echo "config_context host-app01: applied"
