# Changelog

What each release changed, newest first. A release is a tag `vX.Y.Z`: its
image is `ghcr.io/soupyframe/ngcdb:X.Y.Z` and its binaries are on the
GitHub release, whose notes are the release's section here
([docs/deploy.md](docs/deploy.md), "What a release is").

**Upgrading.** The server applies its database migrations when it starts,
so an upgrade is a new image ([docs/deploy.md](docs/deploy.md), "Upgrade").
**Back up first** when the releases you skip list a migration: an older
version can't read a migrated database, so going back means restoring the
backup. A release that changes the schema pack says *apply the schema
pack*: apply it on the Types page, or with `ngcdbctl schema apply
schema-packs/infra`, after the upgrade; until then the old types stay in
force.

**What is promised.** From 1.0, the API (`/api/v1`), the ingest and impact
contracts, the `x-ngcdb-*` schema keywords, the command-line flags and the
settings only grow until 2.0. Anything removed is deprecated first, for at
least one minor release, and listed here under **Deprecated**
([docs/api-contract.md](docs/api-contract.md)). Before 1.0, a release
could still change them; this file says so where one did.

Versions before 0.2.0 were released before the repository was published.
Their tags, binaries and images are not available; they are listed for
the upgrade notes and the record.

## Unreleased

## 1.1.0 (2026-12-30)

Hosts that are removed or rebuilt no longer mislead the inventory, a
failed restore leaves the live database as it was, collectors get tokens
that can only send their data, and administrators can shut a person out at
once.

- **`pool_max_conns` in `DATABASE_URL` works.** The deploy guide says to
  set it there for a larger connection pool, but the server then stopped at
  start with `unrecognized configuration parameter "pool_max_conns"`.
- **The request log says who and from where.** Each `http` line now has
  the person or token that asked (`actor`), the address the connection
  came from (`remote`) and, behind a proxy, the client's address
  (`forwarded_for`), refused requests included
  ([docs/deploy.md](docs/deploy.md), "Who asked what"). If you export logs
  over OpenTelemetry, they carry this too.
- **The VM list shows IP addresses, role and OS**, not the SMBIOS UUID and
  MAC address. A type now chooses its list's columns with
  `x-ngcdb-columns` at the top level of its schema
  ([docs/schema-keywords.md](docs/schema-keywords.md)); types without it
  keep theirs, and so does a list whose columns you changed yourself. A
  drift count shows under the status when the list has no Drift column.
  Apply the schema pack to get the VM columns; if you keep your own `vm`
  type, add the line to it.
- **Shut someone out at once.** Administrators get a People page: who has
  signed in, what their session lets them do, and two actions, signing
  them out everywhere and disabling them. Until now a person who left
  kept their open session for up to eight hours unless someone edited
  the database. The same on the server: `ngcdb user list`, `disable`,
  `enable` and `sign-out`; over the API: `/api/v1/users` (experimental).
  API tokens aren't tied to a person: revoke those separately.
- **Tokens for collectors.** A new token scope, `collect`, sends one
  collector's data for every cluster or subscription, and Azure's
  subnets, and nothing else. The docs told you to give collectors a read and write
  token, which can also change config contexts and intended values, so the
  variables Ansible gets for every host. Those tokens keep working; to
  replace one, make a collector token (Collector on the Tokens page, or
  `ngcdb token create -name NAME -scopes collect -source proxmox,proxmox-backup`), put it
  in the collector's env file, restart the collector and revoke the old.
- **Migration 30** adds the new scope to API tokens.
- **A rebuilt host is the one in the inventory.** A host rebuilt under its
  old name is a new CI, and until the old one went stale `GET
  /api/inventory` gave Ansible the old one, with its old address. It now
  gives the new one from the first snapshot that has it. Two machines that
  share a name keep the one they had. The inventory's warnings name the CIs
  concerned, by ID.
- **A removed host goes stale even if it ran the agent.** The agent goes
  with its host and never sends a snapshot without it, which kept the CI
  `active`, and in the Ansible inventory, for good. A source now stops
  counting once it has not reported the CI for 36 hours
  (`NGCDB_SOURCE_QUIET_AFTER`; `0` for the old behaviour). After the
  upgrade, expect hosts removed long ago to go stale on their collector's
  next run. If a collector runs less than once a day, set it longer than
  that interval first.
- **`restore.sh` no longer touches the live database until the dump has
  restored.** It used to drop the database first, so a damaged dump left
  the server down with nothing to go back to. It now restores into a second
  database while the server runs, swaps them when that has worked, and
  keeps the replaced one until you drop it (`restore.sh -u NAME` puts it
  back). It needs disk space for both.
- **`backup.sh` reads the whole dump back**, not just its table of
  contents, so a cut-off dump fails the backup. It also removes only old
  dumps with its own label: the nightly run used to delete
  `before-<version>` dumps, the way back from an upgrade, after 14 days.
  Delete those yourself. Take both scripts from the release bundle.
- Dependencies: the image is built with Go 1.27; pgx 5.14.0 and web minor
  updates.

Upgrade: migration 30; apply the schema pack. Take `backup.sh` and
`restore.sh` from the new bundle. Collectors' read and write tokens keep
working; replace them with `collect` ones.

## 1.0.0 (2026-12-18)

The first stable release: from here the API (`/api/v1`), the ingest and
impact contracts, the `x-ngcdb-*` schema keywords, the command-line flags
and the settings only grow until 2.0 (see the top of this file). It is
1.0.0-rc.2 with nothing changed but this file.

- **Migration 29** adds a table of the addresses in CIs' attributes, filled
  from the values already stored. Agent runs, address lookups and prefix
  usage read it instead of going through every CI.
- Ingest writes an item's relationships together instead of one by one.
- Together these make an unchanged agent run about four times as fast with
  1,000 hosts (110 ms, was 435 ms, for a host with 30 connections), and ten
  times for a server 430 hosts connect to (0.2 s, was 2.1 s). With 10,000
  hosts a laptop takes in 42 agent runs a second, where 16.7 are needed.
- A source's relationships that it no longer reports are all deleted. Only
  the first 5,000 of a CI were looked at before.
- The release benchmark runs at 10,000 hosts (it failed past about 3,000,
  for want of valid addresses). Its hosts have as many connections as real
  ones, and it also times agents reporting at once, shared servers, impact
  by name and edge drift; [docs/limits.md](docs/limits.md) has the results.
- **Security:** a host's ingest token could write any CI of its types by
  sending that CI's identity, and so rewrite another host's observed
  values, packages and relationships. A run with an ingest token now fails
  an item that matches a CI another host's active token reports. Revoke
  the old token when a host is renamed; its next snapshot then takes the
  CI over.
- Every SQL statement is cancelled after 60 seconds, unless
  `DATABASE_URL` sets `statement_timeout`. The deploy guide says how large
  the connection pool is and how to change both.
- Two items in one ingest request that match the same CI no longer take
  turns writing it: the second fails.
- Undeclared dependencies follow the process that connects. A host's
  connection now counts only for the applications on it named like that
  process or listing it in `processes` or `services`, not for every
  application there. Where no process was reported every one is still
  proposed, marked as a guess. A declared dependency can show as not seen
  until its application lists the process; the page lists the connections
  no component claims. Roll-up rules gain `match` (docs/schema-keywords.md).
- A release benchmark (`scripts/bench.sh`): 1,000 hosts, 400,000 package
  installs and 20,000 addresses seeded through the API, with targets for
  the inventory, impact and an unchanged agent run.
- Images are signed (keyless, Sigstore) and carry build provenance and an
  SBOM; `SHA256SUMS` is signed too. [docs/deploy.md](docs/deploy.md) says
  how to check them.
- Dependencies: Go and web minor updates; klauspost/compress 1.20.2 (used
  by the integration tests only).

Upgrade: migration 29; apply the schema pack.

## 0.2.0 (2026-12-13)

The first public release. Licence AGPL-3.0-only (the `ingest` and `impact`
packages Apache-2.0); contributions under a CLA.

- Per-token limits: 1,200 requests a minute per token or signed-in person,
  30 a minute and 8 MiB a request for a host's token, then 429 with
  `Retry-After` (`NGCDB_RATE_LIMIT`, `NGCDB_HOST_RATE_LIMIT`,
  `NGCDB_HOST_MAX_BODY`). `ngcdbctl` waits and retries.
- Retention: ingest runs are kept 14 days (`NGCDB_INGEST_RUN_RETENTION`),
  the newest run of each collector and scope always. Change-log rows that
  only record what a collector observed are kept 365 days
  (`NGCDB_OBSERVED_CHANGE_RETENTION`); everything people changed is kept
  forever.
- Go 1.26.12 and golang.org/x/net 0.64.0 for GO-2026-7051.
- Examples and fixtures use documentation names and addresses only.

Upgrade: migration 28 (change-log retention).

## 0.1.55 (2026-12-10)

- A host's agent version is recorded from its User-Agent (`agent_version`
  on `server` and `vm`, `x-ngcdb-client-version`), old agents included, so
  hosts on an old agent are a filter or a policy.

Upgrade: apply the schema pack.

## 0.1.54 (2026-12-10)

- Traces hold a span only for SQL statements of 5 ms or more, or that
  failed, with a count of all of them on the request.

## 0.1.53 (2026-12-10)

- The server reports its own metrics, traces and logs: `GET /metrics`
  (Prometheus text, unauthenticated) and OpenTelemetry over OTLP/gRPC
  (`OTEL_*` variables).

## 0.1.52 (2026-12-10)

- `collect-trajectory` removed; the host agent covers what it collected.
- Dependabot updates and vulnerability scanning (govulncheck, npm audit,
  Grype) in CI.

Upgrade: apply the schema pack.

## 0.1.51 (2026-12-09)

- MCP: `count_cis`; `find_cis` says when its answer was cut short.
- MCP writes for a token with the write scope: `create_ci` (planned by
  default), `update_ci` and `relate_cis`, intended values only, logged
  with source `mcp`.

## 0.1.49 (2026-12-09)

- `ngcdb serve` offers the MCP tools at `/mcp` (streamable HTTP, bearer
  token).
- `collect-proxmox`: backup jobs, verified backups and datastore space.

Upgrade: apply the schema pack.

## 0.1.48 (2026-12-08)

- Zabbix: a repeated action step refreshes a held failure; the resync
  script is optional.
- The Ansible agent role downloads with `NGCDB_TOKEN`.
- UI: a CI's ports fold on its Relationships tab; long names wrap.

## 0.1.47 (2026-12-08)

- Edge drift: a relationship type's `declared_by` names sources whose
  observed edges count as declared.
- Ansible: `ansible_host` falls back to the observed FQDN; the agent role
  can re-enrol a host for a server rebuilt at the same URL.

Upgrade: migration 27; apply the schema pack.

## 0.1.46 (2026-12-07)

- Fixes from a deployment rehearsal: the restore override, a VM's FQDN,
  re-enrolment, and bridge addresses left out of a host's IPs.

## 0.1.45 (2026-12-04)

- `collect-azure`: Service Bus namespaces, queues and topics; Event Grid
  topics and their subscriptions.

Upgrade: apply the schema pack.

## 0.1.44 (2026-12-04)

- Undeclared dependencies: a page to review edge drift, declare or
  dismiss each pair.
- `collect-azure`: Logic Apps, API connections and API Management.

Upgrade: apply the schema pack.

## 0.1.43 (2026-12-03)

- Policies: `require_any` groups (either of several filters), several CI
  types per policy, package name suggestions in the editor.

Upgrade: migration 26.

## 0.1.42 (2026-12-03)

- `ngcdb-agent`: any hypervisor guest is a `vm`, so a cloud VM is not also
  a `server`.

## 0.1.41 (2026-12-03)

- `collect-azure`: SQL servers and managed instances, Cosmos DB, their
  databases; with `-entra`, app registrations as `service_principal` CIs.
- IPAM: prefixes another system masters (`PUT /api/managed-prefixes/
  {source}`), read-only here; `collect-azure` sends VNets and subnets.

Upgrade: migration 25; apply the schema pack.

## 0.1.40 (2026-12-03)

- The API is `/api/v1`, with `/api` as a permanent alias. Upgrade the
  server before its clients.
- Policies have a severity.
- The Ansible agent role downloads the agent from the server.
- UI: the CIs menu groups types (`x-ngcdb-menu-group`).

Upgrade: migration 24; apply the schema pack.

## 0.1.39 (2026-12-02)

- `x-ngcdb-compare: version` compares version strings.
- The `management_controller` type and `manages`; `ngcdb-agent` reads a
  server's controller with `ipmitool`.

Upgrade: apply the schema pack.

## 0.1.38 (2026-12-01)

- CI list: columns, sorting, CSV export and bulk edit (`PATCH /api/cis`).

## 0.1.37 (2026-12-01)

- IPAM: a prefix's address map; allocate the address picked on it.

## 0.1.36 (2026-12-01)

- Change requests: a record of work on production, its lifecycle, the
  CIs it touches (a whole component with its parts) and overlaps.

Upgrade: migrations 22 and 23.

## 0.1.35 (2026-12-01)

- IPAM: address ranges, a prefix's name, owner and gateway, how full each
  prefix is, and free child subnets.

Upgrade: migration 21.

## 0.1.34 (2026-11-30)

- Collectors run as compose services, behind profiles, with `-every`.
- Proposals tell same-named components apart by environment.

Upgrade: apply the schema pack.

## 0.1.33 (2026-11-30)

- `collect-azure`: VMs, App Service, AKS and storage through Resource
  Graph, one snapshot per subscription.
- IPAM: Unknown addresses (seen, not recorded) and Unseen records
  (recorded, not seen for 30 days).

Upgrade: apply the schema pack.

## 0.1.32 (2026-11-29)

- Network sweep: `ngcdb-agent` pings and reads ARP for prefixes flagged
  to scan; an address ever seen is never handed out.
- Filters on when a source last reported a CI (`seen.<source>`), so agent
  coverage is a policy.

Upgrade: migration 20.

## 0.1.31 (2026-11-29)

- Proposals: dismiss by pattern, several at once.

## 0.1.30 (2026-11-28)

- Placement proposals: the services hosts report that no application
  claims, with dismissals; the agent keeps placements people declared.

Upgrade: migration 19; apply the schema pack. Agents from before this
release resend without the new fields.

## 0.1.29 (2026-11-28)

- Known errors: problems, their workaround and the CIs they affect.
- `ngcdb-mcp`: read-only MCP tools over stdio.
- `ngcdb-agent`: Docker and Podman containers; GPUs, and Proxmox
  passthrough.
- A planned CI goes active when it is first observed.

Upgrade: migration 18; apply the schema pack.

## 0.1.28 (2026-11-25)

- Install with compose and the release image (the deploy playbook is
  gone).
- UI: sign in through the provider; add a host with an enrolment token;
  the audit log.

## 0.1.27 (2026-11-24)

- Sign-in through OpenID Connect, with roles from the ID token.
- Impact of a service or port failing on one host.

Upgrade: migrations 16 and 17; apply the schema pack.

## 0.1.26 (2026-11-23)

- Tokens managed in the UI and the API, with an `admin` scope.

Upgrade: migration 15. Tokens made before it are not admins.

## 0.1.23 to 0.1.25 (2026-11-21)

- Ports are left out of impact answers unless asked for.
- Failure reports have a storm guard.
- The CI page's Impact tab shows What if's answer.

## 0.1.13 to 0.1.22 (2026-11-20 to 2026-11-21)

- The UI moves to React: every page and the shell.
- What if…: the impact of chosen CIs failing.
- Set a dependency's impact mode from the CI page.
- Create, edit and delete VLANs and prefixes.

Upgrade: apply the schema pack (0.1.15, 0.1.17, 0.1.19).

## 0.1.12 (2026-11-20)

- The impact contract (`impact/`) and a Zabbix webhook.
- Reported failures: what a monitoring system sees down counts in impact
  answers.

Upgrade: migration 14; apply the schema pack.

## 0.1.6 to 0.1.11 (2026-11-18 to 2026-11-19)

- `ngcdb-agent` reports systemd services and Windows Installer products,
  with ports, product and version.
- Components get versions from packages; package policies.
- Ansible: `ansible_host` from the IP address.

Upgrade: apply the schema pack.

## 0.1.4 and 0.1.5 (2026-11-18)

Copies of 0.1.3; don't deploy them.

## 0.1.1 to 0.1.3 (2026-11-16 to 2026-11-18)

- The Ansible agent role installs, enrols and upgrades `ngcdb-agent`.
- The guided policy editor with a live preview.
- Create applications from a host's services.

Upgrade: apply the schema pack (0.1.3).

## 0.1.0 (2026-11-14)

The first release: the CI store with JSON Schema types, intended and
observed values, drift and an append-only change log; the open ingest
contract; config contexts and the Ansible inventory; packages; IPAM;
compliance policies; impact and paths; `ngcdb-agent` for Linux and
Windows; the web UI.

Upgrade: migrations 1 to 13.
