# ngcdb

ngcdb (Next Gen Configuration Database) is an open source CMDB that records,
for every attribute and relationship, whether people **declared** it or a
collector **observed** it, and which source said so. Drift, trust between
sources and the audit trail come from that, not from add-ons.

<p align="center">
  <img src="docs/images/ui-tour.gif" alt="A tour of the web UI: a VM's page with drift and a known error, the What if impact graph as one and then both hypervisors fail, a prefix's address map, compliance policies and the audit log" width="900">
</p>

## What's different

- **Intended and observed values, side by side.** A VM declared with 4 vCPUs
  and observed with 2 shows as drift. Each field sets how it is compared (as
  a set, as a version, "covers at least") and which source to trust first.
- **Drift on dependencies too.** Connections seen on hosts roll up to
  application and service dependencies, and are compared with the declared
  ones. If the web shop talks to a database nobody declared, it is listed
  with the evidence, to declare or dismiss.
- **Impact that understands redundancy.** When one hypervisor of a pair
  fails, an application with a VM on each is degraded; when both fail, it is
  down. Ask "what if" in the web UI, or have a monitoring system ask when an
  alert opens: there is a [Zabbix example](examples/zabbix), and the answer's
  [contract and Go types](impact/README.md) are Apache-2.0.
- **One narrow token per host.** A host's agent can send only its own
  snapshot, so a compromised `app01` can't rewrite what `db01` reported.

## Does it fit?

**Fits:** an estate of up to about 1,000 hosts, on-premises or in Azure, where
you want to know what depends on what, what has drifted, and what an alert
affects.

**Doesn't fit yet:** much larger estates, or ones that need a ready-made
VMware, AWS, GCP, Kubernetes or network device collector. The
[ingest contract](ingest/README.md) is open, so you can write your own.

**Won't fit:** ngcdb is not a monitoring system (no polling, up/down state or
alerts), a DCIM (no racks, cables or interfaces) or an ITSM workflow.

[docs/limits.md](docs/limits.md) has the measurements, where it slows down and
the known gaps.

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

## How it compares

Each of these is the better choice for some jobs, and several can run
alongside ngcdb.

| Tool | What it does better | Where ngcdb differs |
|---|---|---|
| **[NetBox](https://github.com/netbox-community/netbox), [Nautobot](https://github.com/nautobot/nautobot)** | DCIM, deeper IPAM and network modelling, a large plugin ecosystem, and branching through plugins. | They are built around the intended state of the network; comparing it with reality is done by add-ons (NetBox Assurance, which is commercial, or Nautobot's Golden Config for device configuration). ngcdb keeps both values side by side on a field, and centres on hosts, applications and what depends on them. |
| **[Infrahub](https://github.com/opsmill/infrahub)** | Git-like branches of data and schema, with review before merge, and generating configuration from the data. | Infrahub is schema-driven too, and records a source and owner for each value. ngcdb has no data branches; it keeps what several sources observed next to what was declared, and compares them. |
| **[iTop](https://github.com/Combodo/iTop)** | ITSM: tickets, change workflow, SLAs and a service catalogue around the CMDB. | iTop's impact analysis handles redundancy too. ngcdb adds intended and observed values per field, dependencies from observed connections, and an impact API made for alerts. Its change requests and known errors are only records. |
| **ServiceNow** | Breadth: discovery, service mapping and ITSM on one platform, at a far larger scale. | It ranks sources, can keep each one's values and maps services from traffic as well. ngcdb is a small, self-hosted open source server with PostgreSQL behind it, and treats what people declared as its own kind of value, not one more source. |

Last checked in December 2026. Something wrong or out of date? Please open an
issue.

## What's in it

| Part | What it does |
|---|---|
| **Server** (`cmd/ngcdb`, [deploying](docs/deploy.md)) | The REST API and web UI on PostgreSQL, with an append-only change log, scoped tokens and OpenID Connect sign-in. |
| **Web UI** ([`ui/`](ui/README.md)) | Explore and edit everything below, see impact as a graph, and read the audit log. |
| **Ingest** ([`ingest`](ingest/README.md)) | The open contract collectors use to report what they see. |
| **Host agent** ([`cmd/ngcdb-agent`](cmd/ngcdb-agent/README.md)) | Reports a Linux or Windows host's facts, packages, services, ports and connections. |
| **Proxmox VE collector** ([`cmd/collect-proxmox`](cmd/collect-proxmox/README.md)) | Nodes, VMs, where they run, and their backups. |
| **Azure collector** ([`cmd/collect-azure`](cmd/collect-azure/README.md)) | VMs and platform services, the dependencies their configuration names, and subnets. |
| **Ansible collection** ([`ngcdb.cmdb`](ansible/README.md)) | Inventory without `host_vars`, lookups, and roles that report facts and install the agent. |
| **Config contexts** | Ansible variables scoped by environment, site, role, attribute, tag or CI, merged with provenance. |
| **Impact and dependencies** ([`impact`](impact/README.md)) | What a failure affects, shortest paths, recent changes near a CI, and undeclared dependencies. |
| **IPAM** ([examples](examples/ipam)) | VLANs, prefixes, ranges and addresses, next-free allocation, and a network sweep. |
| **Packages** | What is installed on each host, searchable by version range. |
| **Compliance** ([examples](examples/policies)) | Policies as data, with the CIs that fail and why. |
| **CLI** (`cmd/ngcdbctl`) | Applies, diffs and exports YAML, and sends ingest runs from a file. |
| **MCP server** ([`cmd/ngcdb-mcp`](cmd/ngcdb-mcp/README.md)) | Lets an AI assistant query ngcdb and, with a write token, add and relate CIs. |

**The schema is data.** New CI types and fields are YAML / JSON Schema,
reviewed in Git and applied at runtime, with no code change or redeploy.
[`schema-packs/infra`](schema-packs/infra) is a starter pack, and the
[modelling guide](docs/modelling.md) helps decide whether something should be
a CI type, an attribute, a relationship or a tag.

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
