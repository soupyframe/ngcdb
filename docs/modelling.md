# Modelling guide: where does this go?

Use this guide when you have a piece of information to put into ngcdb and you
are not sure whether it is a new CI type, an attribute, a relationship, a role,
a tag or a config context. Work through the flowchart, then check the red flags
at the end. Section 6 covers databases, clusters and floating addresses.

Everything here is data: CI types, attributes and relationship types are YAML
in a schema pack (`schema-packs/`), and config contexts are YAML in Git applied
with `ngcdbctl context apply`. Git is the source of truth for both; an edit
made in the web UI shows up in `ngcdbctl context diff` until it is exported
into Git or reverted. Compliance policies are different:
ngcdb is their source of truth. They are written in the web UI's policy
editor, each keeps its history there, and a deleted one can be restored; a
policy only reports, so it doesn't need review before it goes live the way a
type (what data is accepted) or a context (Ansible variables on real hosts)
does. `ngcdbctl policy export` / `apply` still move them as YAML, as a backup
or a copy for another server. None of it needs a code change.
[schema-keywords.md](schema-keywords.md) lists the `x-ngcdb-*` keywords a
type's schema can use.

## The places information can live

| Place | What it is for | Example |
|---|---|---|
| **CI type** | A kind of *thing* that exists in its own right | `server`, `vm`, `certificate`, `application`, `service` |
| **Attribute** | A fact about one CI | a server's `serial`, a certificate's `domains` |
| **Relationship** | A link between two CIs | `vm runs_on server` |
| **Edge attribute** | A fact about the link, not about either end | the `port` on `vm secured_by certificate` |
| **Role** | What a host is for (a value of the `role` attribute) | `role: [monitoring_proxy, docker_host, ntp]` |
| **Tag** | An ad-hoc label: an exception, a pilot group, a compliance scope | `pci`, `canary`, `no-auto-update` |
| **Config context** | Settings (Ansible variables) for every host a scope matches | NTP servers for prod, nginx workers for web servers |
| **Compliance policy** | A rule the CIs it selects must meet, checked against their values | VMs on `backup_policy: daily-30d` have `last_backup_at` within 26 h |

Every CI already has `name`, `status`, `owner` and `tags`. Never add attributes
with those meanings.

## 1. Which of these is it?

```mermaid
flowchart TD
    start(["I have a piece of information"]) --> thing{"Is it a thing in its own right?<br/>Own identity, lifecycle or owner,<br/>or you'd ask 'what breaks if it goes away?'"}

    thing -- yes --> exists{"Is there already a CI type<br/>for this kind of thing?"}
    exists -- yes --> newci["Create a CI of that type"]
    exists -- no --> newtype["New CI type<br/>(see section 3)"]

    thing -- no --> link{"Does it connect two CIs?"}
    link -- yes --> rel["Relationship<br/>(new relationship type if none fits)"]
    rel --> edge{"Is there a detail about<br/>the link itself? (port, weight)"}
    edge -- yes --> edgeattr["Edge attribute on the<br/>relationship type"]

    link -- no --> fact{"Is it a fact about one CI,<br/>true whatever its config?<br/>(serial, domains, vCPUs)"}
    fact -- yes --> attr["Attribute on the CI type<br/>(see section 2)"]

    fact -- no --> group{"Is it a way of grouping CIs?"}
    group -- yes --> grouping["Pick the grouping<br/>(see section 4)"]

    group -- no --> setting{"Is it a setting Ansible<br/>applies to hosts?"}
    setting -- yes --> ctx["Config context<br/>(see section 5)"]
    setting -- no --> ask["Probably not CMDB data.<br/>Ask in the team before adding it."]
```

## 2. Designing an attribute

```mermaid
flowchart TD
    a(["New attribute"]) --> who{"Who sets the value?"}
    who -- "a collector discovers it" --> obs["x-ngcdb-kinds: [observed]<br/>read-only in the UI"]
    who -- "people declare it" --> int["x-ngcdb-kinds: [intended]"]
    who -- "people declare it and<br/>a collector checks it" --> both["Both kinds (the default)<br/>a difference shows as drift"]

    obs & int & both --> vals{"Is the set of valid<br/>values fixed?"}
    vals -- yes --> enum["enum, with x-ngcdb-labels<br/>for display names"]
    vals -- no --> pattern["type plus pattern / format<br/>where you can"]

    enum & pattern --> shared{"Does another type<br/>have the same attribute?"}
    shared -- yes --> def["Put it in definitions.yaml and use<br/>x-ngcdb-use in each type"]
    shared -- no --> local["Define it in the type"]

    def & local --> refers{"Does the value name<br/>another CI?"}
    refers -- yes --> stop["Stop: make it a relationship instead"]
    refers -- no --> done(["Done"])
```

Notes:

- **Lists:** use `type: array`. For drift, `x-ngcdb-compare: set` ignores
  order, and `covers` only flags observed items missing from the intended list
  (use this when a collector sees part of the list, as with `role`).
- **Versions:** a string holding a version (firmware, an agent's version)
  takes `x-ngcdb-compare: version`. Drift, filters and sorting then compare
  it as a package version (`7.10` after `7.9`), so a policy can require
  `observed.firmware_version:ge:7.10`. Without it, `ge` compares text.
- **Several collectors:** if two sources report the attribute, rank them with
  `x-ngcdb-sources: [proxmox, ansible-facts]` (most trusted first) on the
  property, or once at the top of the type's schema for every property.
  Without it, the most recent write wins.
- **IP addresses:** give the property `format: ipv4` or `ipv6` (for a list,
  on its `items`, or `anyOf` both). IPAM then finds the CI by that address
  (`GET /api/resolve?ip=`); nothing else needs declaring.
- **Identity:** if collectors must match items to this type by this attribute,
  add it to the type's `identity_keys`, strongest identifier first.

## 3. Designing a new CI type

```mermaid
flowchart TD
    t(["New CI type"]) --> host{"Does Ansible log in to it<br/>or configure it directly?"}
    host -- yes --> hosttype["Host type<br/>x-ngcdb-inventory: true<br/>fqdn, environment, role, site<br/>gets config contexts"]
    host -- no --> plain["Plain type<br/>not in the inventory<br/>read with the ngcdb.cmdb.cis lookup<br/>found through relationships"]

    hosttype & plain --> ident["Choose identity_keys:<br/>the identifiers collectors match on,<br/>strongest first, name last"]
    ident --> shared["Use shared definitions<br/>(environment, role, …) where<br/>they mean something for this type"]
    shared --> links["Define relationship types to the<br/>types it connects to"]
    links --> pr(["Open a pull request with the YAML"])
```

Checklist for the pull request:

- [ ] The name is singular, lower case, `a-z0-9_` (`load_balancer`, not `LoadBalancers`).
- [ ] `identity_keys` lists stable identifiers first. A VMID, an IP address or
      anything that changes on restore or migration is not an identity.
- [ ] Every attribute says who sets it (`x-ngcdb-kinds`) unless both do.
- [ ] Shared classifications (`environment`, `role`) come from
      `definitions.yaml` and are only used where you would filter or act on them.
- [ ] No attribute holds the name, FQDN or ID of another CI: use a relationship.
- [ ] `ngcdbctl schema diff schema-packs/<pack>` (or **Check for updates** on
      the Types page, when the server reads the pack) shows only what you meant to change.

## 4. Choosing a grouping

```mermaid
flowchart TD
    g(["I want to group CIs"]) --> what{"What does the group mean?"}
    what -- "how important / which stage<br/>(prod, staging, dev, lab)" --> env["environment attribute"]
    what -- "where it physically is" --> site["site attribute (rack for finer detail)"]
    what -- "what a host is for" --> role["A role: add the value to the<br/>role_name list in definitions.yaml"]
    what -- "a variant within a role, or any<br/>other property (engine, cluster, OS)" --> attr["An attribute with an enum;<br/>select config with an attribute scope"]
    what -- "an exception, pilot group,<br/>compliance scope, temporary" --> tag["A tag"]
    what -- "everything that depends on X" --> rel["Not a grouping: relationships<br/>(impact follows them)"]
```

How to tell a role from a tag from an attribute:

- **Role:** a lasting statement of the host's job, from a fixed list. A host may
  have several (`[monitoring_proxy, docker_host, ntp]`). Each role is an Ansible
  group, `role_<value>`.
- **Attribute:** a property with a fixed set of values that the schema can check
  and a collector might discover (`db_engine`, `cluster`, `os`).
- **Tag:** free text, nothing checks it. Use it for things that are not a
  property of the CI's job or location: exceptions and temporary groups. If a
  tag starts to drive a lot of config, it probably wants to be an attribute.
- Avoid catch-all values such as `other`. Leave the attribute unset instead, so
  unclassified CIs are easy to find.

### Role or application (component)?

Both describe software on a host; they answer different questions.

- **Role** (`role: [db]`): what Ansible should do to the host. It selects
  config and makes a group. It has no owner, version or dependents of its own.
- **`application` CI**, shown as **Component** (`shop-db`, `product:
  postgresql`): a part of a service, deployed on hosts, that other things
  depend on, with its own owner or lifecycle. It has no version of its own:
  the software on its hosts is their packages, and its page shows the
  running versions (a Windows service names the package it belongs to); a
  target version is a policy, `pkg.<package>:ge:<version>` on its hosts. It is
  `deployed_on` its hosts (several for a cluster) and `depends_on` other
  applications, with the `port` on the edge. `deployed_on` is `redundant`:
  on several hosts it is degraded while some remain, down when all are.
- **`service` CI** (`shop`): what users see and report outages against. It
  `depends_on` the applications that provide it, so the impact of a change to
  a host follows `hosts_applications` and `depended_on_by` up to the service.

A host often has both: `db01` has role `db` (so Ansible installs PostgreSQL)
and hosts the `shop-db` application (so the shop knows it depends on db01).
Start with the role; add the application CI when something needs to depend on
it or someone owns it separately from the host.

### Containers

The agent reports the containers on a Docker or Podman host as `container`
CIs, `container_on` the host. What needs one is declared, as the agent can't
see it. When a host goes down its containers go with it, and so does
whatever is linked to them:

| The service needs | Declare | Host down |
|---|---|---|
| One container, and can't run without it | service `depends_on` container, `impact: full` | service down |
| One container, and runs worse without it | service `depends_on` container | service degraded |
| Any of several containers, on different hosts | service `depends_on` (full) a component that is `deployed_on` each container | degraded while one is left, down when all are |

- Two `depends_on` edges are two needs, not a redundant pair: only
  `deployed_on` is redundant.
- A container nothing needs is left out of impact answers (it is a detail of
  its host, `x-ngcdb-detail`); one that something was reached through stays.
- A component `deployed_on` a container only is not found as one that runs on
  the host: a stopped service that monitoring reports on that host, and the
  roll-ups of observed traffic, look for `deployed_on` the host itself.
- A container is known by its host's name and its Compose project and service
  (or its name). Rename any of those and it is a new CI: move the declared
  links to it, they stay on the old one.

### Management controllers

A physical server's iDRAC, iLO, XClarity Controller or IPMI BMC is a
`management_controller` CI that `manages` the server, not a `bmc_address`
attribute on it: it has its own MAC, address, firmware and licence, and
fails on its own. One type for every vendor; the product is an attribute.

- It is a detail of its server (`x-ngcdb-detail`), and `manages` has no
  impact either way: a controller failing leaves the server up, and a
  server that is down still has its controller (that is how people reach
  it). A hardware alert the NMS reads from the controller should name the
  **server**, or the impact answer is "nothing affected".
- Name it after its server (`hv-01-idrac`). Its identity is its MAC
  address, then FQDN; its IP address is not an identity (management
  networks get renumbered). The address has an IP format, so IPAM counts
  it and the management prefix's sweep sees a known CI.
- `firmware_version` compares as a version, so a policy can require a
  minimum (`examples/policies/management-controllers.yaml`).
- **No credentials, ever:** not a username, password or a default-password
  flag. A collector that logs in to controllers keeps its own read-only
  account in its own environment file.

### One application per deployment, named for its purpose

An `application` CI is one deployment of some software for one purpose, not
one copy of it per host. Two haproxy pairs, one for the web shop and one for
its internal API gateway, are two applications, `haproxy-shop` and `haproxy-api`,
each `deployed_on` its two hosts and each with `product: haproxy`. The name
says what it is for; the product says what it is. So the application list
grows with the things you run, not with hosts times software, and searching
"haproxy" still finds both.

- **Several services of one product can be one component.** A product's
  management services installed and upgraded together (a management
  server with its event, log and data collector services) are one
  component listing every process; the UI's "Runs on" picker takes several
  services at once. Split one off only when something depends on it alone,
  it runs elsewhere, or its failure means something else.
- **Not one CI per host** (`haproxy@lb01`, `haproxy@lb02`). `deployed_on` is
  `redundant`, so one application on two hosts is degraded when one fails and
  down when both do, which is what per-host CIs and a cluster were for.
- **A per-host instance CI only when the instance has an identity of its
  own:** it fails, changes or is owned apart from its siblings. An
  availability group's replicas are (each holds databases and a role in the
  group); the two nodes of a keepalived pair are not.
- **Software that is everywhere** (sshd, a monitoring agent) is not an
  application: it is a package, and a role if Ansible manages it.
- The name must be unique among applications, since it is their identity
  key. The agent links a listening port to the application named like its
  process or listing it in `processes`, so give a purpose-named
  application the process names it runs as (`haproxy-shop` with
  `processes: [haproxy]`; on Windows without `.exe`). Two applications
  with the same process on one host (two SQL Server instances, say) are
  told apart by their `listen_ports`; without them, link the ports by hand
  (`exposed_by`).

## 5. Choosing a config context scope

Contexts merge from the broadest scope to the most specific; a later one
overrides an earlier one for the keys it sets. Pick the **broadest** scope that
is correct, then override for exceptions with a narrower one.

```mermaid
flowchart TD
    s(["A setting for hosts"]) --> all{"Same for every host?"}
    all -- yes --> global["global"]
    all -- no --> envq{"Differs by prod / dev?"}
    envq -- yes --> env["environment"]
    envq -- no --> siteq{"Differs by location?"}
    siteq -- yes --> site["site"]
    siteq -- no --> roleq{"Belongs to what the host does?"}
    roleq -- yes --> role["role"]
    roleq -- no --> attrq{"Depends on another property<br/>(engine, cluster, OS)?"}
    attrq -- yes --> attr["attribute (scope_key + value)"]
    attrq -- no --> tagq{"Ad-hoc group or exception?"}
    tagq -- yes --> tag["tag"]
    tagq -- no --> ci["ci: one specific host<br/>(replaces host_vars)"]
```

| Scope | Use it for | Example |
|---|---|---|
| `global` | Defaults for every host | timezone, SSH hardening, default NTP servers |
| `environment` | Differences by stage | backups on in prod, debug logging in dev |
| `site` | The nearest service | local DNS resolvers, syslog target |
| `role` | Service configuration | nginx for `web`, NTP upstreams for `ntp` |
| `attribute` | Variants within a role | settings per `db_engine` or analytics engine |
| `tag` | Exceptions and special groups | stricter SSH groups for `pci` |
| `instance` | One host that really is different (like Ansible `host_vars`) | a bigger worker count on one web server |

Within the same scope kind, a higher `weight` wins. A CI's own intended
attribute values override every context, so keep settings in contexts, not in
intended attributes.

To make a setting apply to every host **except** some, set the default in a
broad scope and override it in a narrower one (for example: every host is an NTP
client in `global`; the `ntp` role sets upstream servers). An override can
replace a value but never remove a key, so give the Ansible role an explicit
switch (`ntp.mode: client | server`) rather than relying on a key being absent.

Check the result on a CI's page under **Rendered config**: it shows every
variable and the context that set it.

## 6. Databases, clusters and virtual addresses

*The types are in the infra pack. `has_member`,
`deployed_on` and `routes_to` are `redundant`; `depends_on` is `degraded`
unless the edge sets `impact: full`, which the diagrams mark as
"depends_on (full)": a service that can't run without its database, an
application with a single payment service.* Three
generic types cover databases, anything that fails over between machines,
and the floating addresses clients connect to. None of them is specific to
SQL Server, PostgreSQL, haproxy or keepalived: the product is an attribute.

| Type | What it is | Example |
|---|---|---|
| `database` | One database inside a database server: the unit a change, restore or migration touches, and that a service needs | `orders-db`, `analytics-db` |
| `cluster` | A group that is a thing in its own right, whose members stand in for each other: an availability group, a Windows failover cluster | `ag-prod`, `fci-prod` |
| `vip` ("Virtual address") | An address (and DNS name) that moves between machines: an AG listener, a failover cluster's network name, a keepalived VIP | `ag-prod-listener`, `shop-listener` |

**When a cluster CI, and when not.** Add a `cluster` when the group has an
identity of its own: a name, roles or databases that move between members,
state people look at (an availability group, a failover cluster). A plain
redundant deployment, two haproxy nodes behind a keepalived address or
three web servers behind a load balancer, needs none: it is one application
`deployed_on` its hosts, and the address `fronts` that application. A VIP is
not required either (Kafka or Elasticsearch clients know every node), so
nothing enforces one; a check that a deployment has one belongs in a
compliance policy, with a relationship filter such as
`require: [rel.fronted_by:exists]` on the deployments that need one.

| Relationship | From → to | Impact (failure of *to* affects *from*) |
|---|---|---|
| `hosted_in` | database → application (the server instance), cluster, Azure SQL server or Cosmos DB account | full |
| `has_member` | cluster → application, vm or server | **redundant**: the cluster is fully affected only when every member is, degraded while some remain |
| `fronts` | vip → cluster or application | full: with nothing behind it the address serves nothing |
| `routes_to` | vip → application or service (a load balancer's backends) | redundant: the address is down only when every backend is |
| `held_by` | vip → vm or server: where the address is right now | none: observed only, never intended (no collector reports it yet) |

**Why the database is its own CI.** The server instance (an `application`,
`product: mssql`) and the databases in it change separately: a change that
breaks one database must show impact on the service that uses that database
and not on the others. Services `depends_on` the databases they need; the
databases are `hosted_in` the instance or the cluster that moves them. Until a
collector reads on-premises databases (it needs a database login), they are
created by hand. Azure's are collected (`collect-azure`): Azure SQL and
Cosmos DB databases are this same `database` type, `hosted_in` an
`azure_sql_server` or a `cosmosdb_account`, so one list holds every
database whatever its engine, and `product` tells them apart.

**Why the virtual address is a CI, but not a dependency on a node.** Clients
connect to the address, not to the machines behind it, and it can fail on its
own (a cluster IP resource that won't come online, a stale DNS record). So it
is a CI that owns its address (`address`, `format: ipv4`/`ipv6`, which makes
IPAM and `GET /api/resolve` find it) and is linked for good to what it
fronts. Which machine holds it right now is not a dependency: `held_by` is
for an **observed** edge that a collector replaces on each failover, so
`change_log` would keep the failover history, and impact never flows through
it. **No collector reports it yet**: `ngcdb-agent` does not detect floating
addresses (keepalived, a failover cluster's IP resources), so the edge is
absent unless a script posts it through the ingest API. Never declare it as an
intended edge: a failover would then show as drift. For the same reason the
agent does not leave cluster-held addresses out of a node's `ip_addresses`: it
reports every non-loopback, non-link-local address on the host's adapters
(minus container and virtual-network bridges), so while a node holds the
address, a lookup of it (`GET /api/resolve`, an edge by address) can find both
the `vip` and that node.

**The service depends on the database; the address is how it is reached.**
Declare `orders depends_on orders-db`. The agent's `connects_to`
edges from the app servers to the listener show the path; add
`depends_on ag-prod-listener` as well only if a listener outage should count
fully on its own.

**Observed traffic shows dependencies; it doesn't carry impact.** In the
infra pack, `connects_to` and `consumed_by` have impact mode `none`. They
are edges between a host and a port, whichever process connects, so if they
carried impact, a host that only polls or ships logs would become a hub:
degraded by anything it talks to, then passing that on to every port it
listens on and every host that talks to those. Instead, the traffic feeds
roll-ups and edge drift (the UI's Undeclared dependencies), and impact
follows the `depends_on` edges declared from them.

**List the processes that connect, too.** A connection counts for the
applications on the host known by the process that made it: named like it,
or listing it in `processes` or `services`. An application `shop-web` whose
worker `shop-api` opens the database connection needs `shop-api` in
`processes`, or its dependency shows as unseen; the Undeclared dependencies
page lists such connections under Declared, not seen. On Linux it is the
process's short name, cut to 15 characters. Where no process was reported,
every application on the host is proposed and marked as a guess.

**A collector that reads a dependency from configuration declares it.**
`collect-azure` reports `depends_on` edges Azure itself records (a function
app's storage account, a system topic's source). Those are facts, not
inferences from traffic, so the infra pack's `depends_on` lists the source
in `declared_by: [azure]`: its observed edges count as declared, and edge
drift doesn't ask anyone to declare them again. They carry impact as
observed edges do. Add a source there only if it reads the relationship
from the resource's own definition; never the agent's.

### Example: an Always On availability group

Two SQL Server instances, one per node, each with a copy of the databases;
clients connect through the AG listener.

```mermaid
flowchart TD
    ord["service orders"] -- "depends_on (full)" --> orddb["database orders-db"]
    ana["service analytics"] -- "depends_on (full)" --> anadb["database analytics-db"]
    orddb -- hosted_in --> ag["cluster ag-prod<br/>product: mssql-availability-group"]
    anadb -- hosted_in --> ag
    lsn["vip ag-prod-listener<br/>192.0.2.50:1433"] -- fronts --> ag
    ag -- "has_member (redundant)" --> i1["application mssql@sql01"]
    ag -- "has_member (redundant)" --> i2["application mssql@sql02"]
    i1 -- deployed_on --> s1["server sql01"]
    i2 -- deployed_on --> s2["server sql02"]
    lsn -. "held_by (observed, when reported)" .-> s1
```

| What fails | What ngcdb shows |
|---|---|
| A change breaks `orders-db` | `orders` fully affected; `analytics` untouched |
| sql01 goes down | its instance fully; `ag-prod`, both databases and both services degraded (running on one replica) |
| Both nodes go down | everything above them fully |
| A failover | if a collector reports `held_by`, the listener's edge moves from sql01 to sql02, one `change_log` entry; nothing is affected |

### Example: a failover cluster instance

One SQL Server instance that moves between nodes with shared storage. The
same types, with the cluster one level lower: the instance is `deployed_on`
the cluster, whose members are the nodes, and the databases are
`hosted_in` the instance.

```mermaid
flowchart TD
    orddb["database orders-db"] -- hosted_in --> inst["application mssql-prod"]
    anadb["database analytics-db"] -- hosted_in --> inst
    vnn["vip mssql-prod<br/>(the instance's network name)"] -- fronts --> inst
    inst -- deployed_on --> fci["cluster fci-prod<br/>product: windows-failover-cluster"]
    fci -- "has_member (redundant)" --> s1["server sql01"]
    fci -- "has_member (redundant)" --> s2["server sql02"]
```

A standalone instance with no cluster is the same without the `cluster`: the
databases are `hosted_in` the instance, which is `deployed_on` its host.

### Example: haproxy with keepalived

A customer service, the Web Shop, is reached at `shop.example.com`. That
name is the keepalived address `shop-listener`, held by one of two haproxy
nodes, which send traffic to two web servers. The web app needs a single
payment service.

```mermaid
flowchart TD
    svc["service Web Shop"] -- "depends_on (full)" --> vip["vip shop-listener<br/>shop.example.com, 192.0.2.90:443"]
    vip -- fronts --> lb["application haproxy-shop<br/>product: haproxy"]
    vip -- "routes_to (redundant)" --> web["application shop-web"]
    vip -. "held_by (observed when reported, no impact)" .-> l1
    lb -- "deployed_on (redundant)" --> l1["vm lb-s01"]
    lb -- "deployed_on (redundant)" --> l2["vm lb-s02"]
    web -- "deployed_on (redundant)" --> w1["vm web01"]
    web -- "deployed_on (redundant)" --> w2["vm web02"]
    web -- "depends_on (full)" --> pay["application payment-api"]
    pay -- deployed_on --> p1["server pay01"]
```

No cluster CI and no per-node haproxy CIs: `haproxy-shop` is one
application on two hosts, and the address fronts it. The DNS name is the
`vip`'s `dns_name`, not a CI of its own.

| Down | Impact |
|---|---|
| lb-s01 | `haproxy-shop`, `shop-listener` and the Web Shop degraded: lb-s02 takes the address |
| lb-s01 and lb-s02 | `haproxy-shop` and `shop-listener` down, so the Web Shop is down (its `depends_on` is full) |
| web01 | `shop-web` degraded, and through it the address and the service |
| pay01 | `payment-api` down, `shop-web` down (`depends_on` full: it can't take orders without it), so the address and the Web Shop are down: the single point of failure shows |

The same `vip` type covers the availability group's listener. There is one
`vip` per address, identified by the address (then its DNS name), with the
ports it serves as a list; when one address serves several unrelated things,
a `routes_to` edge per backend says which, with its `port`.

## Red flags

| You see | Do instead |
|---|---|
| An attribute holding another CI's name, FQDN or `host:port` | A relationship, with details as edge attributes |
| A config context value naming a host that is itself a CI (`ntp_servers: [ntp1…]`) | Derive it in Ansible from the inventory (`groups['role_ntp']`), or model a relationship |
| The same `instance`-scoped context on several hosts | A role, attribute or tag that says why they are alike |
| The same attribute defined in several types with different values | One shared definition in `definitions.yaml` |
| A tag that drives a lot of config or that people typo | An attribute with an enum |
| Config stored as an intended attribute on a CI | A config context (attributes are facts about the CI) |
| A value `other` / `misc` | Leave it unset |
| Two names for the same thing (`chrony.servers` and `ntp.servers`) | Agree on one variable name per setting, and check Rendered config |
| A host modelled twice (a "hypervisor" CI on top of a "server" CI) | One CI per real thing; what it does is a role |
| A floating address recorded on whichever node holds it, or a service that `depends_on` both nodes of a cluster | A `vip` that `fronts` the application (or the `cluster`, for an availability group), deployed on both nodes (section 6) |
| One `application` per host for the same deployment (`haproxy@lb01`, `haproxy@lb02`) | One application named for its purpose (`haproxy-shop`), `deployed_on` both hosts, `product: haproxy` (section 4) |
| A `cluster` CI for a pair that is nothing more than two nodes behind an address | The application on both nodes, with the `vip` fronting it (section 6) |
| An `application` per database inside one server instance, or one `application` for the instance when a change can hit one database | A `database` per database, `hosted_in` the instance (section 6) |
| An attribute such as `backup_ok: true` set by a person or a script | A compliance policy over the observed values (`last_backup_at`), which stays true to the data |
| A rule written into a policy per host (`selector: [intended.fqdn:eq:app01.example.local]`) | An attribute that says what the host should meet (`backup_policy`), selected by the policy |

## Worked examples

| Information | Where it goes | Why |
|---|---|---|
| A TLS certificate for `www.example.com` | `certificate` CI | It has its own lifecycle (issue, renew, expire) and one certificate can be served by many hosts |
| An Entra ID service principal an app signs in as | `service_principal` CI (`collect-azure -entra`), the app `depends_on` it | Like a certificate: its secrets and certificates expire, and what signs in with it breaks; expiry is a policy (`examples/policies/service-principal-expiry.yaml`), never a value stored |
| The certificate is served by `app01` on port 443 | `app01 secured_by www.example.com` with `port: 443` | A link, with a detail of the link |
| A server's serial number | Observed attribute on `server` | A fact a collector discovers |
| The server's rack | Intended attribute `rack` | A fact people declare |
| A Proxmox host | `server` with role `hypervisor` | One CI per machine; hypervisor is what it does |
| A host that is a monitoring proxy, Docker host and time server | `role: [monitoring_proxy, docker_host, ntp]` | Several jobs, each its own Ansible group |
| Which analytics engine a host runs | Attribute `analytics_engine` (enum), config by attribute scope | A variant within a role |
| Primary vs standby search index | One role plus an attribute `search_mode: primary \| standby` | Same software, different mode |
| Hosts in PCI scope | Tag `pci` | A compliance group, not a property of the job |
| A VM must have a daily backup | Intended attribute `backup_policy: daily-30d`, plus the policy `backup-daily` | The attribute says what this VM should have; the policy checks every VM that says so |
| Prod NTP servers | Config context, scope `environment: prod` | A setting for many hosts |
| One web server needing 8 workers | Config context, scope `instance` | A genuine one-off |
| A database server instance | `application` CI with `product: postgresql`, `deployed_on` its VM | It has an owner and dependents; its version is the package on the VM |
| A database in that instance | `database` CI `shop-db`, `hosted_in` the instance (section 6) | A change or restore can touch one database and not the others |
| The shop web app needs that database | `shop-web depends_on shop-db` with `port: 5432` | A dependency, with a detail of the link |
| Port 5432 is open on db01 and app01 connects to it | `endpoint` CI `db01:5432` ("TCP service") that `listens_on` db01 and is `consumed_by` app01; app01 `connects_to` it (from ngcdb-agent on each side, by address). The agent writes an endpoint only when an application exposes it or a known host connects in, so ports nothing uses are not CIs | Observed traffic, not a declared dependency: don't hand-write endpoints; declare `depends_on` between applications instead. It is not a `service` CI: those are what users see |
| That port belongs to the database server | `db01:5432 exposed_by` the instance (`application`): automatic when the application is named like the process (`postgres`) or lists it in `processes`, otherwise an intended edge you add | Ties observed traffic to the declared model, so roll-ups can compare the two: `GET /api/edge-drift` lists application and service dependencies seen but not declared, and declared ones never seen |
| The online shop as its users see it | `service` CI `shop` that `depends_on` `shop-web` | Outages and change impact are measured against it |
| The same app on three VMs behind a load balancer | One `application`, `deployed_on` each VM; the load balancer's address is a `vip` that `routes_to` it | One thing with one owner, on several hosts; its page shows the version on each |
| Two database nodes in an availability group | A `cluster` that `has_member` each instance; the listener is a `vip` that `fronts` the cluster | The group has its own name, roles and databases; losing one member degrades, losing all of them fails (section 6) |
| Two haproxy nodes behind a keepalived address | One application `haproxy-shop` (`product: haproxy`) `deployed_on` both nodes; the address is a `vip` that `fronts` it | Same impact as a cluster, with one CI instead of three (section 6) |
| A web app that can't take orders without its payment service | `shop-web depends_on payment-api` with `impact: full` | Other dependencies stay degraded; this one is a single point of failure |
