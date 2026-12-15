# Scale and known limits

What ngcdb has been measured at, where it is known to slow down, and what
it deliberately doesn't do yet. Read this before deciding whether ngcdb
fits an estate, and again before relying on one of the features below.

## Measured

ngcdb is built for an estate of about 1,000 hosts. The release benchmark,
[`scripts/bench.sh`](../scripts/bench.sh), seeds a server through its API
with 1,000 hosts, 400,000 package installs and 20,000 addresses. It then
times the paths that must stay fast, and fails if a target is missed. It
runs before every release ([releasing.md](releasing.md)).

| Path | Target | 1,000 hosts | 10,000 hosts |
|---|---|---|---|
| Ansible inventory (`GET /api/inventory`), p95 | < 5 s | 147 ms | 738 ms |
| Impact at depth 10 (`GET /api/impact`), p95 | < 500 ms | 17 ms | 19 ms |
| An agent run that changes nothing, p95 | < 5 s | 98 ms | 136 ms |
| Agent runs a second, 8 at once | every host once per 10 minutes | 69 (needs 1.7) | 34 (needs 16.7) |
| Impact by name, p95 | | 42 ms | 315 ms |
| Edge drift of one CI, p95 | | 27 ms | 294 ms |
| An agent run that changes nothing, for a host half the others connect to, p95 | | 2 s (500 peers) | 19 s (5,000 peers) |

Measured in December 2026 on a 12-thread laptop that ran the server, the
database and the agents. `scripts/bench.sh 10000` scales every count to
10,000 hosts (4 million package installs, 200,000 addresses; about 20
minutes), or to any number, so you can try an estate's own size.

10,000 hosts meet every target, but read that with care. The benchmark's
hosts have one outbound connection each; real ones have more, and each
makes a run slower (see busy hosts, below). Its database is new, without
months of history, and doesn't wait for writes to reach the disk.

A scalability review timed larger estates on a laptop, seeded with up to
50,000 hosts. Use these figures to see how things grow, not as promises:

| What | Size | Time |
|---|---|---|
| An agent run that changes nothing | 1,000 hosts | 74 ms |
| The same | 50,000 hosts | 262 ms |
| Finding a CI by name (impact `name=`, failure reports) | 50,000 hosts | 430 ms |
| An agent run that changes nothing, for a host with 5,000 inbound peers | | 17 s |
| Roll-ups (edge drift) for one CI | 600,000 edges | 4.1 s |
| An audit log page | 5 million rows | 10 ms |
| An audit log search for an actor who changed nothing | 5 million rows | 1.7 s |

## Where it slows down

Known, with the fix planned:

- **Busy hosts:** ingest writes edge by edge. A host that thousands of
  peers connect to (a database, a proxy) makes each agent run slow, even
  when nothing changed. Planned: bulk upserts that skip unchanged edges.
- **Finding a CI by name:** there is no index on lower-cased names or
  identity values yet. Planned: an index and a lookup table.
- **Roll-ups for one CI:** these load every edge, not only the ones within
  reach. Planned: load only what is reachable.
- **Large CI lists:** `GET /api/cis` pages by offset and computes
  effective values and drift when asked. Past about 50,000 CIs of one
  type, those should be stored on write, with keyset paging.
- **`change_log` growth:** it is one table. Rows that only record what a
  collector observed expire after a year
  (`NGCDB_OBSERVED_CHANGE_RETENTION`, [deploy.md](deploy.md)). Monthly
  partitioning is planned.

Limits that hold today:

- An ingest request is one database transaction. The server allows a
  request 2 minutes and 32 MiB of body (8 MiB for a host token), and each
  SQL statement 60 seconds by default. A collector with more to send should
  split it into scopes: one snapshot per cluster or subscription, as the
  Proxmox and Azure collectors do.
- One server, one PostgreSQL. Parts are ready for two replicas (schema
  caches are checked against the database, the failure storm guard counts
  in it) and parts are not (rate limits are kept per process); running
  two is neither tested nor documented yet.

## Known limits of the model

- **Edge drift can't always tell which application made a connection.**
  The agent names the process behind each outbound connection, and
  roll-ups give the connection to the applications on the host named like
  it or listing it.
  That leaves three gaps. Applications that share a process name on one host
  (`java`, `python3`, `w3wp`) still all get the connection, if they list
  it. A connection only the listening side reports, or whose process the
  agent couldn't read, is taken to be from every application on the host,
  and marked as a guess. And connections are read when the agent runs, every
  10 minutes, so short ones are often missed, as are those of containers
  with their own network. Dismissals (Not a dependency) remember the answer.
- **No point-in-time view.** `change_log` records every change with a
  field-level diff, and a CI's History section and `GET /api/audit-log` show
  them. There is no "this CI as it was on a date" query yet. Once the
  observed-change retention purges a row, that observed value can no
  longer be rebuilt; people's edits are kept forever.
- **Stale CIs are never retired automatically.** A CI that its collectors
  stop reporting goes `stale`, and a person retires it. A stale or retired
  CI that is observed again goes back to `active`.
- **Collectors:** Proxmox VE, Azure, the host agent (Linux and Windows,
  with Docker/Podman containers and IPMI), and Ansible facts. There is no
  VMware, AWS, GCP, Kubernetes or network device (SNMP, LLDP) collector.
  The ingest contract is public ([ingest/README.md](../ingest/README.md))
  and Apache-2.0, so one can live in any repository, and
  `ngcdbctl ingest` turns a JSON or YAML file into a run, so a script can
  be a collector.

## Out of scope

These are choices, not gaps:

- **Monitoring:** ngcdb does no health polling and keeps no up/down state
  or alerts. A monitoring system asks it for impact and may report what it
  sees down, which is held only so impact answers are right.
- **DCIM:** there are no racks, cables, power or interface models. Model a
  rack or a switch port as a CI type if you need one; NetBox or Nautobot
  do DCIM properly.
- **An ITSM workflow:** change requests and known errors are records,
  with no CAB, change classes or priority matrix.
- **Schema changes on branches:** types are YAML reviewed in Git, then
  applied. Git is the branch.
