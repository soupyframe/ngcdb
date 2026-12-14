# ngcdb

ngcdb (Next Gen Configuration Database) is an API-first CMDB where
**the schema is data**: new CI types and fields arrive as YAML / JSON Schema
at runtime, with no code change or redeploy. Every attribute and
relationship records whether it is **intended** (declared) or **observed**
(discovered) and where it came from, so drift is built in.

<p align="center">
  <img src="docs/images/ui-tour.gif" alt="A tour of the web UI: a VM's page with drift and a known error, the What if impact graph as one and then both hypervisors fail, a prefix's address map, compliance policies and the audit log" width="900">
</p>

Status: the core, discovery from Proxmox VE, Azure, a host agent and Ansible,
the Ansible inventory, IPAM, package inventory and a web UI work. It is built
for an estate of about 1,000 hosts; [docs/limits.md](docs/limits.md) says what
has been measured, where it slows down, what it doesn't do yet and what is out
of scope. [CONTRIBUTING.md](CONTRIBUTING.md) holds the
contributor conventions and [docs/](docs/) the design as built. Deciding whether something should be a CI type, an
attribute, a relationship, a role, a tag or a config context? Follow the
[modelling guide](docs/modelling.md).

## How it works

![Collectors push snapshots to ngcdb's ingest, which matches, reconciles and stores them; the web UI, the Ansible inventory, the CLI, a monitoring system and AI assistants read from it](docs/images/anim-ingest.gif)

<table>
<tr>
<td width="50%"><img src="docs/images/anim-impact.gif" alt="Impact: one hypervisor fails, one VM of a redundant pair goes down and the application and service are degraded; the second hypervisor fails and they are down"></td>
<td width="50%"><img src="docs/images/anim-drift.gif" alt="Drift: the agent reports 2 vCPUs where 4 are intended, and the field turns to drift"></td>
</tr>
<tr>
<td><img src="docs/images/anim-ipam.gif" alt="IPAM: a /24's address map fills in by use, a network sweep finds unknown addresses, and the next free address is allocated"></td>
<td><img src="docs/images/anim-compliance.gif" alt="Compliance: a policy is built filter by filter and the number of failing CIs drops as it is refined"></td>
</tr>
</table>

<details>
<summary>Screenshots of the web UI</summary>

A VM's page: what needs attention (drift, a known error, a planned change), its facts and what it can break.

![A VM's page in the web UI](docs/images/ui-ci-page.png)

What if both hypervisors fail: every CI affected, which services go down and whom to tell.

![The What if impact graph in the web UI](docs/images/ui-impact.png)

A prefix's address map, coloured by records, CI addresses, sweep sightings and ranges.

![A prefix's address map in the web UI](docs/images/ui-ipam-map.png)

Compliance policies, evaluated on request, with the failing CIs and why.

![The compliance page in the web UI](docs/images/ui-compliance.png)

The screenshots use example data (`example.local`, RFC 5737 addresses).

</details>

## What's in it

| Part | What it does |
|---|---|
| **Server** (`cmd/ngcdb`) | REST API on PostgreSQL: CI types and relationship types as JSON Schema, CIs with intended and observed values from several sources, drift, an append-only change log (the audit log), bearer tokens and optional sign-in through Microsoft Entra ID or another OpenID Connect provider (roles reader, editor, admin). Runs its migrations at start. Reports on itself at `/metrics` (Prometheus text) and, when configured, over OpenTelemetry (OTLP/gRPC, for example to a Zabbix 8 proxy's APM). Tokens are managed in the web UI (Tokens, with an `admin` token) or with `ngcdb token create\|list\|revoke`: `read` and `write` for people and collectors, and narrow `ingest` tokens for hosts, issued one per host by an `enrol` token. |
| **Ingest** (`POST /api/ingest/{source}`) | How collectors report what they see: identity rules match items to CIs, snapshots mark unreported CIs stale, every run is recorded. An edge can name its target by IP address and port (the endpoint listening there); one that finds nothing is listed on the run as an unknown dependency. The wire contract is the public Go package [`ingest`](ingest/README.md) and a JSON Schema. |
| **Proxmox VE collector** ([`cmd/collect-proxmox`](cmd/collect-proxmox/README.md)) | Nodes, VMs, `vm runs_on server`, and backups (through Proxmox Backup Server storages). |
| **Azure collector** ([`cmd/collect-azure`](cmd/collect-azure/README.md)) | VMs, App Service, AKS, storage, SQL and Cosmos DB, Logic Apps, API Management, Service Bus and Event Grid, with the dependencies their configuration names, read with a Reader service principal; optionally the tenant's app registrations and their credentials' expiry. VNets and subnets go to IPAM as read-only prefixes. |
| **Host agent** ([`cmd/ngcdb-agent`](cmd/ngcdb-agent/README.md)) | Runs on every host: its identity, facts, installed packages, listening ports and outbound connections every 10 minutes, with a per-host token from enrolment that can write nothing else. Linux and Windows; **Add a host** in the web UI gives the install commands. |
| **CLI** (`cmd/ngcdbctl`) | Applies YAML from Git: `schema` and `context` with `apply`, `diff` and `export`; `policy` and `ipam` import and export compliance policies, VLANs, prefixes and ranges (ngcdb holds them) and `policy report` prints failing CIs; `ingest` turns a JSON or YAML file into an ingest run, so a script can be a collector; `enrol` trades an enrolment token for a host's token. |
| **MCP server** ([`cmd/ngcdb-mcp`](cmd/ngcdb-mcp/README.md)) | Gives an assistant (Claude Code, Claude Desktop, any MCP client) tools over the API: types, CI search, counts and detail, impact by name or address, paths, the changes near a CI, compliance, packages, IPAM, edge drift and the audit log; with a `write` token also creating and updating CIs and relating them (intended values, source `mcp`). Served by the server at `/mcp` (streamable HTTP), or over stdio with this binary. |
| **Ansible collection** ([`ngcdb.cmdb`](ansible/README.md)) | An inventory plugin (groups and hostvars from CIs and config contexts, no `host_vars`), lookups for CIs and installed packages, a `facts` role that reports host facts and packages, and an `agent` role that installs the host agent. |
| **Config contexts** | Ansible variables scoped by environment, site, role, any attribute, tag or one CI, merged with per-value provenance. |
| **IPAM** | VLANs, prefixes and address records, with addresses in CI attributes counted as used, next-free allocation and `GET /api/resolve?ip=`. |
| **Packages** | Each host's installed packages, searchable by name and rpm/dpkg version range. |
| **Compliance** | Policies as data (selector and require filters over attributes), evaluated on request. |
| **Impact and dependencies** | What a failure or change affects, following each relationship type's impact rule (full, degraded, or redundant: a cluster or an application on several hosts is down only when every member is), with a per-edge override for a single point of failure; shortest paths; the recent changes around a CI, for an alert; observed connections rolled up to host, application and service dependencies and compared with the declared ones (edge drift). |
| **Web UI** ([`ui/`](ui/README.md)) | Served at `/`: an explorer over everything above, with editing for CIs, relationships, config contexts, compliance policies and IPAM (VLANs, prefixes, address records), token management, adding hosts and an audit log of every change. |

ngcdb is not a monitoring system (no polling, up/down state or alerts), a
DCIM (no racks, cables or interfaces) or an ITSM workflow; see
[docs/limits.md](docs/limits.md#out-of-scope).

CI types change through reviewed YAML ([`schema-packs/infra`](schema-packs/infra)
is a starter pack), never through the UI.

## Quick start

To install a release, use its compose bundle and image:
[docs/deploy.md](docs/deploy.md). From a checkout, building the image:

```sh
cp deploy/.env.example deploy/.env      # set POSTGRES_PASSWORD and NGCDB_BOOTSTRAP_TOKEN
docker compose -f deploy/docker-compose.yml -f deploy/docker-compose.build.yml up -d --build

export NGCDB_URL=http://localhost:8080 NGCDB_TOKEN=<your bootstrap token>
go run ./cmd/ngcdbctl schema apply schema-packs/infra
scripts/smoke.sh
```

Then open <http://localhost:8080> and sign in with the token. Because the
compose file sets `NGCDB_SCHEMA_DIR`, the **Types** page can also apply the
schema packs instead of `ngcdbctl schema apply`: **Check for updates**, then
**Apply**. To apply YAML edits without rebuilding the image, uncomment the
`schema-packs` volume in `deploy/docker-compose.build.yml`.

Give each person and each collector its own token, on the Tokens page (the
bootstrap token is an admin) or on the server:

```sh
docker compose -f deploy/docker-compose.yml exec server ngcdb token create -name alice
```

To put the agent on a host, use **Add a host** on the overview: it makes an
enrolment token and shows the commands to paste on the host, which fetch the
agent from this server. A host's own token can only send its own ingest
snapshot. The same by hand, with an enrolment token that each host's install
script trades for that host's token:

```sh
docker compose -f deploy/docker-compose.yml exec server   ngcdb token create -name agent-enrol -scopes enrol -source agent -types vm,server,endpoint,container,management_controller -expires 24h
NGCDB_TOKEN=<enrolment token> ngcdbctl enrol app01.example.local   # prints app01's token once
```

VLANs, prefixes (with name, gateway and owner) and ranges (DHCP pools and
reserved blocks) live in ngcdb itself: edit them on the web UI's IPAM pages,
which also show how full each prefix is and find free child subnets ("a free
/26 in this /16"), or import a starter set with `ngcdbctl ipam apply`
(examples in [examples/ipam](examples/ipam)). Compliance policies live in ngcdb too:
write them on the web UI's Compliance page (with a live preview, history and
restore), or load a starter set such as [examples/policies](examples/policies)
and edit it there:

```sh
go run ./cmd/ngcdbctl policy apply examples/policies
go run ./cmd/ngcdbctl policy report      # failing CIs; -exit-code for a scheduled job
go run ./cmd/ngcdbctl ipam diff examples/ipam
```

[examples/ansible](examples/ansible) is a playbook and inventory that run with
no `host_vars`.

## Development

Go 1.26 and, for the integration tests, Docker:

```sh
gofmt -l .                              # must print nothing
go vet ./... && go vet -tags=integration ./...
go test ./...                           # unit tests, no Docker
go test -tags=integration ./...         # PostgreSQL in testcontainers
```

See [CONTRIBUTING.md](CONTRIBUTING.md) before opening a pull request, and
[SECURITY.md](SECURITY.md) to report a vulnerability.

## Licence

AGPL-3.0-only; see [LICENSE](LICENSE) and [NOTICE](NOTICE). The
[`ingest`](ingest/) and [`impact`](impact/) packages, which collectors and
monitoring integrations import, are Apache-2.0, so code in other
repositories can use them under any licence. Contributions need a signed
[CLA](CLA.md); see [CONTRIBUTING.md](CONTRIBUTING.md).
