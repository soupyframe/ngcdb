#!/bin/sh
# SPDX-License-Identifier: AGPL-3.0-only
#
# The release benchmark: seeds a server (in a Postgres test container)
# through its API with 1,000 hosts, 400,000 package installs and 20,000
# addresses, then times the inventory, impact at depth 10 and unchanged
# agent runs (alone and at once), and fails if a target is missed. Needs Docker; takes some
# minutes. Run it before each release and put its table in the notes.
#   scripts/bench.sh            # 1,000 hosts
#   scripts/bench.sh 10000      # every count scaled to 10,000 hosts
set -eu
cd "$(dirname "$0")/.."
if [ $# -gt 0 ]; then
	NGCDB_BENCH_HOSTS=$1
	export NGCDB_BENCH_HOSTS
fi
NGCDB_BENCH=1 go test -tags=integration -count=1 -run '^TestScale$' -timeout 180m -v ./internal/bench
