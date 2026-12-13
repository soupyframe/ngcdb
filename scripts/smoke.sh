#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
#
# Smoke test against a running server (for example the docker-compose stack):
# apply the certificate type from YAML, create a certificate CI, set its
# intended domains, challenge and deploy targets, then query it by attribute
# and read back the values and the history.
#
#   NGCDB_URL=http://localhost:8080 NGCDB_TOKEN=... scripts/smoke.sh
#
# Needs curl and go (to run ngcdbctl from source); jq is used if present.
set -euo pipefail

: "${NGCDB_URL:=http://localhost:8080}"
: "${NGCDB_TOKEN:?set NGCDB_TOKEN}"
export NGCDB_URL NGCDB_TOKEN
cd "$(dirname "$0")/.."

pretty() { if command -v jq >/dev/null; then jq "$@"; else cat; fi; }
api() {
  local method=$1 path=$2 body=${3:-}
  curl -fsS -X "$method" -H "Authorization: Bearer $NGCDB_TOKEN" \
    ${body:+-H 'Content-Type: application/json' --data "$body"} "$NGCDB_URL$path"
}

echo "== 1. schema apply (certificate type from YAML)"
go run ./cmd/ngcdbctl schema apply schema-packs/infra/certificate.yaml schema-packs/infra/definitions.yaml
go run ./cmd/ngcdbctl schema diff schema-packs/infra/certificate.yaml schema-packs/infra/definitions.yaml

echo "== 2. create a certificate CI"
name="smoke-$(date +%s).example.com"
id=$(api POST /api/v1/cis "{\"type\":\"certificate\",\"name\":\"$name\"}" | sed -n 's/^  "id": "\(.*\)",$/\1/p')
echo "id=$id"

echo "== 3. intended values (gitops)"
api PUT "/api/v1/cis/$id/attributes/domains" \
  "{\"kind\":\"intended\",\"source\":\"gitops\",\"value\":[\"$name\",\"alt.example.com\"]}" >/dev/null
api POST "/api/v1/cis/$id/attributes" \
  "{\"kind\":\"intended\",\"source\":\"gitops\",\"values\":{\"challenge\":\"dns-01\",\"environment\":\"prod\"}}" >/dev/null

echo "== 4. read back, and query by attribute"
api GET "/api/v1/cis/$id" | pretty '{name, attributes}'
api GET "/api/v1/cis?type=certificate&filter=domains:contains:$name" | pretty '[.[] | {id, name}]'

echo "== 5. history"
api GET "/api/v1/cis/$id/history" | pretty '[.[] | {at, actor, source, op, diff: [.diff[] | {field, kind, source, new}]}]'
