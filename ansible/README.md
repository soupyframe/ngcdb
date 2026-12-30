# ngcdb.cmdb

Ansible collection for [ngcdb](https://github.com/soupyframe/ngcdb), an open source CMDB.
It contains:

- the inventory plugin `ngcdb.cmdb.inventory`: hosts, groups and every host variable come
  from ngcdb, so playbook repositories need no `host_vars`;
- the lookup plugin `ngcdb.cmdb.cis`: CIs of any type (certificates, services, anything that
  is not a host), filtered by attribute, without `uri` calls;
- the lookup plugin `ngcdb.cmdb.packages`: which hosts run a package, in which versions;
- the role `ngcdb.cmdb.facts`: a collector that sends host facts and the package inventory to
  ngcdb, with the filters `ngcdb.cmdb.ingest_item` and `ngcdb.cmdb.ingest_packages` it is
  built on;
- the role `ngcdb.cmdb.agent`: installs, enrols and upgrades `ngcdb-agent` on Linux and
  Windows hosts (below).

## Install

From a checkout of the ngcdb repository:

```bash
ansible-galaxy collection install ./ansible
```

or build an artifact with `ansible-galaxy collection build ansible/`.

## The inventory plugin

Create a file whose name ends in `ngcdb.yml` (for example `inventory.ngcdb.yml`):

```yaml
plugin: ngcdb.cmdb.inventory
url: https://ngcdb.example.local
# token: read from NGCDB_TOKEN (a token with the "read" scope)
validate_certs: true
cache: true
cache_plugin: ansible.builtin.jsonfile
cache_connection: ~/.cache/ngcdb-inventory
cache_timeout: 300
compose:
  ansible_host: (ip_addresses | default(ngcdb.observed.ip_addresses | default([]), true) | first) | default(fqdn | default(ngcdb.observed.fqdn | default(inventory_hostname), true), true)
```

and point Ansible at it: `ansible-inventory -i inventory.ngcdb.yml --graph`.

**The token comes from the environment, not from Vault.** Ansible reads the inventory
before it loads extra vars, so `-e @secrets.yml` can't give the plugin a token: export it
in the shell that runs Ansible (or set it in your automation server's environment for the
job):

```sh
read -rs NGCDB_TOKEN && export NGCDB_TOKEN   # paste a read token, then Enter
```

Without it the plugin fails with "Required config 'token' … not provided" and Ansible
carries on with an empty inventory ("Could not match supplied host pattern"). A `token:`
in the file wins over the variable; leave it out, or a rebuilt server's old token stays
there. The agent role downloads with the same variable (below).

`compose:` in your own file replaces the plugin's, so copy the `ansible_host` line above
into it. Without it a host is reached by its CI name, which DNS may not know
("Could not resolve hostname"); with it, by its first IP address, else its FQDN (intended,
else observed).

### What you get

The plugin reads `GET /api/inventory`.

- **Hosts:** the CIs of every type whose schema sets `x-ngcdb-inventory: true` (in the infra
  schema pack: `vm` and `server`), with status `active` by default. The host name is the CI name.
  When several of them share a name, only one can be the host, and a warning names the others.
  A host rebuilt under its old name is the new CI, as soon as its collector reports that one
  instead of the old. Intended values and tags set on the old CI (its environment, its roles)
  are not carried over: set them on the new one, and retire the old. Otherwise the choice stays
  the same from run to run until you rename or retire one.
- **Groups:** `type_<type>`, `tag_<tag>`, and `<attribute>_<value>` for each `group_by`
  attribute (default `environment` and `role`, so `environment_prod`, `role_web`). Characters
  outside `[A-Za-z0-9_]` become `_`.
- **Host variables:** the CI's config contexts merged from broad to specific, then the CI's
  own intended attributes (see "Config contexts" below), plus a reserved `ngcdb` variable:

  ```yaml
  ngcdb:
    id: 0b6c1f7e-…          # the CI's UUID
    type: vm
    name: app01
    status: active
    owner: sre
    tags: [pci]
    observed: {ip_addresses: [192.0.2.10], …}   # discovered values; include_observed: false drops them
  ```

Ansible reserves some names for play keywords (`environment`, `name`, `port`, `tags`,
`timeout`, …); a host variable with such a name is shadowed. The plugin renames those
top-level variables with `reserved_var_prefix` (default `ngcdb_`), so the `environment`
attribute is `ngcdb_environment` in playbooks. Groups keep their names (`environment_prod`).

`compose`, `groups` and `keyed_groups` work as in every constructed inventory plugin.

### Options

| Option | Default | Notes |
|---|---|---|
| `url` | `NGCDB_URL` | Base URL of the server |
| `token` | `NGCDB_TOKEN` | Prefer the environment variable to writing the token in the file |
| `validate_certs` | `true` (`NGCDB_VALIDATE_CERTS`) | |
| `ca_path` | (`NGCDB_CA_PATH`) | PEM bundle for a private CA |
| `timeout` | `30` | Seconds |
| `types` | `[]` | CI types to include; empty means the types marked `x-ngcdb-inventory` |
| `statuses` | `[active]` | For example `[active, planned]` to provision planned hosts |
| `group_by` | `[environment, role]` | Attributes that become groups |
| `include_observed` | `true` | Put observed values under `ngcdb.observed` |
| `template_vars` | `true` | Let Jinja in contexts and intended attributes render, as in `group_vars`. The `ngcdb` variable never templates |
| `reserved_var_prefix` | `ngcdb_` | Prefix for host variables whose names Ansible reserves; empty keeps them |
| `cache_fallback` | `true` | See below |
| `cache`, `cache_plugin`, `cache_timeout`, `cache_connection`, `cache_prefix` | | Ansible's standard inventory cache options |

### Provisioning planned hosts

A new machine can start in ngcdb before it exists, as a CI with status `planned` and its
intended values (FQDN, environment, role, size), made in the UI or with `POST /api/cis`.
A playbook builds it from those values:

```yaml
# inventory: include planned hosts as well
plugin: ngcdb.cmdb.inventory
statuses: [active, planned]
```

```yaml
- hosts: all
  tasks:
    - name: Create the VM
      when: ngcdb.status == 'planned'
      ansible.builtin.debug:
        msg: "build {{ inventory_hostname }} with {{ vcpus }} vCPUs"   # your provisioning role here
```

Once it runs, the first collector to report it (Proxmox, the agent) matches it to the
planned CI by an identity key the CI already holds, usually the intended `fqdn`, and sets
it `active`: one CI, its history starting with the plan. Anything built differently from
the plan shows as drift on its page. Give the planned CI the FQDN the machine will report
(`hostname -f`), or the collector makes a second CI.

### When ngcdb is down

ngcdb becomes tier-1 for automation once inventories come from it, so the plugin uses
Ansible's inventory cache:

- with `cache: true`, a fresh cache entry is used without calling the API
  (`--flush-cache` forces a refresh);
- once the entry has expired the API is called, and the cache refreshed;
- if that call fails with a connection error, a timeout or an HTTP 5xx, and `cache_fallback`
  is on, the plugin uses the **last good inventory in the cache, even though it has expired**,
  and prints a warning. Authentication and other 4xx errors always fail.

Use a persistent cache plugin (`ansible.builtin.jsonfile`) with a short `cache_timeout` (a few
minutes): runs see fresh data while ngcdb is up and keep working on the last good inventory
when it is not.

## The lookup plugin

`ngcdb.cmdb.cis` reads `GET /api/cis` for any CI type. Use `query()` so the result is
always a list:

```yaml
- name: Issue the certificates ngcdb lists
  ansible.builtin.include_tasks: issue.yml
  loop: "{{ query('ngcdb.cmdb.cis', 'certificate') }}"
  loop_control:
    loop_var: cert   # cert.name, cert.intended.domains, cert.intended.challenge, ...
```

Each CI is a dict:

```yaml
id: 3f0c…              # UUID
type: certificate
name: www.example.com
status: active
owner: web-team
tags: []
created_at: "2026-11-01T10:00:00Z"
updated_at: "2026-11-02T10:00:00Z"
intended: {domains: [www.example.com, example.com], challenge: http-01, environment: prod}
observed: {}           # discovered values, if any source reports them
drift: []              # [{key, observed_key, intended, observed}]
```

The terms are CI types (several are returned in term order; none means every type). Options:

| Option | Default | Notes |
|---|---|---|
| `url`, `token`, `validate_certs`, `ca_path` | as for the inventory | Also from the play variables `ngcdb_url`, `ngcdb_token`, `ngcdb_validate_certs`, `ngcdb_ca_path` |
| `timeout` | `30` | Seconds per request |
| `status` | `active` | `''` returns every status |
| `name`, `tag` | | Exact CI name; a tag the CI has |
| `filters` | `[]` | `[kind.]key:op[:value]`, op one of `eq ne lt le gt ge contains exists missing`; times accept `now`, `now+30d`, `now-12h`; `[kind.]rel.<relationship>:op[:value]` counts linked CIs (`rel.runs_on:exists`, `rel.has_member:ge:2`) |
| `drift` | unset | `true`: only CIs in drift; `false`: only CIs without |
| `match` | `all` | `any` ORs the filters and `drift` |
| `sort` | type, name | `[-][kind.]key` |
| `relationships` | `false` | Adds `relationships`, the linked CIs (see below) |

```yaml
# Every certificate with the hosts that should serve it, and the ones expiring within 30 days (or never seen).
certs: "{{ query('ngcdb.cmdb.cis', 'certificate', relationships=true) }}"
renew: "{{ query('ngcdb.cmdb.cis', 'certificate', match='any', filters=['observed.not_after:lt:now+30d', 'observed.not_after:missing']) }}"
```

Results are fetched in pages of 5000, so large types are returned whole. Values are data: Jinja
stored in ngcdb is never rendered. The lookup has no cache; a failed call fails the task.

## The packages lookup

`ngcdb.cmdb.packages` reads the package inventory (`GET /api/packages`) that the facts role
or another collector sends. The terms are package names; each result is one install:

```yaml
ci: {id: 0b6c…, type: vm, name: app01, status: active}
name: openssl
version: "1:3.0.7-27.el9"   # as the package manager reports it, epoch and release included
arch: x86_64              # '' if not reported
repo: baseos              # '' if not reported
source: ansible-facts     # the collector that reported it
first_seen: "2026-11-01T10:00:00Z"
```

```yaml
# Hosts with an openssl older than 3.0.15, as a sorted list of names.
to_patch: "{{ query('ngcdb.cmdb.packages', 'openssl', 'openssl-libs', version_lt='3.0.15') | map(attribute='ci.name') | unique | sort }}"
# Every python3-* package on the current host, as ngcdb last saw it.
py: "{{ query('ngcdb.cmdb.packages', 'python3-', prefix=true, ci=ngcdb.id) }}"
```

| Option | Default | Notes |
|---|---|---|
| `url`, `token`, `validate_certs`, `ca_path`, `timeout` | as for `cis` | |
| `prefix` | `false` | The terms are name prefixes |
| `version`, `version_lt`, `version_le`, `version_gt`, `version_ge` | | Versions compare rpm/dpkg-style: epoch first, then numeric and alphabetic segments, `~` before anything |
| `type` | | Only CIs of this type |
| `status` | `[]` | CI statuses; empty means all but `retired` |
| `ci` | | One CI's UUID (a host's `ngcdb.id`): return its packages, filtered by the terms (none: all) and versions |
| `limit` | `10000` | The most installs a term may return (server maximum 100000) |

A query that matches more than `limit` installs **fails** instead of returning part of the list,
so a check for vulnerable versions can't miss hosts without saying so. A package that two
sources report on the same CI is returned once per source; `unique` on `ci.name` gives the
hosts. Like `cis`, the lookup has no cache. See
[`examples/ansible/packages.yml`](../examples/ansible/packages.yml).

## Relationships

Relationships reach Ansible in two places, in the same shape:

- every inventory host has its own in `ngcdb.relationships` (turn off with `include_relationships: false`);
- the `cis` lookup adds them to each CI with `relationships=true`.

They are keyed by relationship name. Outgoing edges use the relationship type (a host's
`secured_by`); incoming ones use the type's inverse name (a certificate's `secures`, a server's
`hosts`). Each entry is the CI at the other end, with the edge attributes of each kind of edge
between the two:

```yaml
ngcdb:
  relationships:
    secured_by:
      - {id: 1d0c…, type: certificate, name: www.example.com, status: active, intended: {port: 443}}
    runs_on:
      - {id: 7a2e…, type: server, name: hv-01, status: active, intended: {}, observed: {}}
```

`intended` is there if someone declared the edge, `observed` if a collector saw it; both hold the
edge attributes (`{}` if it has none). When several sources report the same edge, the most recent
wins, as for attribute values. Links to retired CIs are left out.

```yaml
# Certificates this host should serve: from its own hostvar, no lookup.
my_certs: "{{ ngcdb.relationships.secured_by | default([]) | selectattr('intended', 'defined') | map(attribute='name') | list }}"
# Where a certificate should go: the hosts that secure it.
targets: "{{ cert.relationships.secures | default([]) | selectattr('intended', 'defined') | map(attribute='name') | list }}"
```

## Config contexts

A config context is a named set of variables plus a scope; the server merges them per host.

| `scope_kind` | Matches a CI when |
|---|---|
| `global` | always |
| `environment`, `site`, `role` | the CI's attribute of that name equals `scope_value` (or, for a list attribute, contains it). Intended values win over observed |
| `attribute` | the CI's attribute named by `scope_key` equals `scope_value` (or contains it) |
| `tag` | the CI has the tag |
| `instance` | `scope_value` is the CI's UUID (the old name `ci` is still accepted). In a context file, `scope_ci: {type: vm, name: app01}` names it instead |

Merge order: by scope as listed (broad to specific), then by `weight` (higher wins), then by
name; the CI's intended attributes are applied last. Objects merge key by key; lists, scalars
and `null` replace. `GET /api/cis/{id}/config` shows the result with the context (or attribute
source) behind every value.

YAML in Git is the source of truth for config contexts; the server holds what was last
applied. Manage them with `ngcdbctl`:

| Command | Does |
|---|---|
| `context apply DIR` | Creates or updates every context in the files |
| `context apply -prune DIR` | The same, then deletes contexts on the server that are not in the files (refused if the files hold none) |
| `context diff [-exit-code] DIR` | Shows contexts that changed on the server (for example in the UI), are new in Git, or exist only on the server |
| `context export [NAME...]` | Prints the server's contexts as YAML, to commit an edit made in the UI |

A CI job can run `context diff -exit-code` to catch edits made outside Git, and `apply -prune`
after merge.

An `instance` context is stored with the CI's UUID, which only means something in one database,
so a file names the CI by type and name instead:

```yaml
kind: config_context
name: app01-workers
scope_kind: instance
scope_ci: {type: vm, name: app01}
data:
  workers: 8
```

`apply` and `diff` resolve it to the one CI of that type and name that is not retired, and refuse
the context if there is none or more than one (then use `scope_value` with the UUID). `export`
writes `scope_ci` wherever the name is unambiguous. The API itself only takes the UUID. Before
reaching for an instance context, check whether an attribute or tag says why the host differs.

```yaml
kind: config_context
name: env-prod
scope_kind: environment
scope_value: prod
weight: 0
data:
  ntp_servers: [ntp1.example.local, ntp2.example.local]
```

### Connection variables

Ansible's connection variables are variables like any other, so they belong in a context
too, not in host_vars or the playbook: the inventory then reaches every host the way it
needs. Windows hosts reached over SSH with PowerShell, matched by the guest OS type Proxmox
reports (`os_type`; one context per value, as a context matches one value, or a tag such as
`windows` on the CIs instead):

```yaml
kind: config_context
name: windows-ssh-win11
description: Windows guests are reached over SSH with PowerShell.
scope_kind: attribute
scope_key: os_type
scope_value: win11
data:
  ansible_connection: ssh
  ansible_shell_type: powershell
  ansible_become: false
```

Never put a password or key in a context: any token with the `read` scope reads them.
Keep those in Vault or your automation server's credentials.

A complete, runnable example is in [`examples/ansible`](../examples/ansible).

## Development

Unit tests use pytest and mock HTTP; they need `ansible-core` (which does not run natively on
Windows; use WSL or a container):

```bash
pip install ansible-core pytest
cd ansible && python -m pytest tests/unit
```

## The facts role (a collector)

`ngcdb.cmdb.facts` reports what Ansible sees on each host: hardware and OS facts as observed
attributes, and the installed packages (`package_facts`). It is a thin collector: it builds
ingest requests and sends them with `ngcdbctl ingest` from the controller, and the server does
the matching.

```yaml
- hosts: all
  gather_facts: true
  vars:
    ngcdb_facts_scope: {inventory: production}   # what this playbook covers
  roles:
    - ngcdb.cmdb.facts
```

It needs `ngcdbctl` on the controller (`ngcdb_ctl` sets the path) and a token with the write
scope in `NGCDB_TOKEN` (or `ngcdb_token`); the server is `NGCDB_URL` (or `ngcdb_url`).

- **Hosts:** one request with every host in the play. A KVM/QEMU guest is a `vm`, anything
  else a `server` (set `ngcdb_facts_type` on a host to override). Identity is the SMBIOS/DMI
  UUID, the serial (servers) and the FQDN, skipping firmware placeholders such as
  `To Be Filled By O.E.M.`; the inventory name is used only when none of them looks real.
  Observed: `os`, `memory_mb`, and `vcpus` and `ip_addresses` for a vm, or the kernel, CPU,
  vendor and model for a server.
- **Snapshot or delta:** a full run is a snapshot for `ngcdb_facts_scope`, so hosts that drop
  out of the inventory go stale after a few runs. Keep the scope stable, and give playbooks
  that cover different hosts different scopes. A run with `--limit` is sent as a delta, so it
  stales nothing.
- **Packages:** sent afterwards in deltas of `ngcdb_facts_batch_size` hosts (default 50), so no
  request gets near the server's size limit. Each host's list replaces its previous one, and
  the change log records what was added and removed. A host whose package manager can't be read
  gets a warning, still has its facts sent, and keeps its last package list. Set
  `ngcdb_facts_packages: false` to skip packages.
- **Changed:** a task reports changed only when ngcdb changed something; a second run with
  nothing new is all `ok`.
- **Precedence:** the infra pack ranks `proxmox`, then `agent` (`ngcdb-agent`), then
  `ansible-facts` for vm and server attributes (`x-ngcdb-sources`), so the hypervisor's view of
  vCPUs and memory wins where both report, and on hosts that run the agent its values win over
  the role's. The role uses the same identity and keys as the agent, so both land on one CI.

Query the packages with the `ngcdb.cmdb.packages` lookup (above), or the API itself:
`GET /api/packages?name=openssl&version_lt=3.0.15` (versions compare rpm/dpkg-style) and
`GET /api/cis/{id}/packages`.

## The agent role (installing ngcdb-agent)

`ngcdb.cmdb.agent` puts `ngcdb-agent` on a host and keeps it at one release, on Linux
(systemd) and Windows (a service; reached over SSH or WinRM with `ansible.windows`).

1. Nothing to fetch: each host downloads the build the ngcdb server holds for its platform
   (`GET /api/v1/agent`; the server image carries Linux and Windows builds of its own
   release) and checks it against the SHA-256 the server lists. It downloads with
   `NGCDB_TOKEN` from the controller's environment, the read token the inventory plugin
   uses already, so there is nothing to set (without it, with the enrolment token). Don't
   put `ngcdb_agent_api_token` in Vault: it wins over `NGCDB_TOKEN`, so one left from an
   old or rebuilt server is refused (`401: invalid token … with the token from
   ngcdb_agent_api_token`). Set it only to download with another token. The hosts need to
   reach the server anyway, to report to it.

   To install from files on the controller instead (a release other than the server's, or
   hosts that may only talk to the server's ingest path), set `ngcdb_agent_source: files` and
   `ngcdb_agent_version`, and fetch the release once; the role refuses a file that doesn't
   match `SHA256SUMS`:

   ```sh
   gh release download v0.1.0 -p 'ngcdb-agent_*' -p SHA256SUMS -D files/ngcdb-agent/v0.1.0
   ```

2. Create an enrolment token for the rollout and keep it in Vault as
   `ngcdb_agent_enrol_token` (only hosts not yet enrolled with this server use it). It
   expires, so a later rollout needs a new one; an expired or revoked token keeps its
   name until revoked, so name each one (the UI's Add a host page makes one too):

   ```sh
   docker compose exec server ngcdb token create -name agent-enrol-20261208 -scopes enrol -source agent -types vm,server,endpoint,container,management_controller -expires 72h
   ```

3. Run the role (`examples/ansible/agent.yml`), with `NGCDB_TOKEN` exported for the
   inventory and the download, and the vault for the enrolment token:

   ```sh
   ansible-playbook -i inventory.ngcdb.yml -e @secrets.yml --ask-vault-pass agent.yml
   ```

   ```yaml
   - hosts: agents
     become: "{{ ansible_os_family | default('') != 'Windows' }}"
     vars:
       ngcdb_agent_url: https://ngcdb.example.local
     roles:
       - ngcdb.cmdb.agent
   ```

Per host it installs the binary (`/usr/local/bin/ngcdb-agent`, or
`C:\Program Files\ngcdb-agent\ngcdb-agent.exe`), enrols once (skipped when the agent's
config already names `ngcdb_agent_url`; a host enrolled with another server enrols again), and runs the agent as the `ngcdb-agent` systemd unit or Windows
service, then checks the installed version. An upgrade is the same run after the server
was upgraded (or, with `files`, with a new `ngcdb_agent_version`): the service restarts on
Linux, and on Windows it is stopped while the binary is replaced. When the installed binary
already matches, nothing changes. Setting `ngcdb_agent_version` with `server` pins it: the run
fails if the server holds another release. `ngcdb_agent_type` (`vm` or
`server`) and `ngcdb_agent_host` override what the agent detects; the rest of the options are
in `roles/agent/meta/argument_specs.yml`. To move a host to a new token, revoke the old one
(`ngcdb token revoke agent:<host>`), delete its config file and run the role again.

A server rebuilt at the same URL (a restore into a fresh database, a reinstall) no longer knows
its hosts' tokens, but their configs still name its URL, so the role keeps them and the agents
are refused (`invalid token` in their log). Run the role once with `-e ngcdb_agent_reenrol=true`
and a valid enrolment token: every host tries to enrol, those the server doesn't know get a new
token and restart, and those it knows are refused (409) and keep theirs.

### When a run fails

| What you see | Why | Fix |
|---|---|---|
| `Required config 'token' … not provided`, then `Could not match supplied host pattern` | `NGCDB_TOKEN` isn't exported in this shell (`-e @secrets.yml` doesn't reach the inventory) | `read -rs NGCDB_TOKEN && export NGCDB_TOKEN` |
| `Could not resolve hostname <name>` | your inventory file's `compose:` has no `ansible_host` line, or the host has no address or FQDN ngcdb knows | copy the `ansible_host` line from "The inventory plugin"; or set the CI's intended `fqdn` to a name that resolves |
| `/bin/sh` errors or `become` failures on Windows | Windows over SSH needs PowerShell and no become | a config context with the connection variables ("Connection variables") |
| `GET …/api/v1/agent answered 401: invalid token … with the token from ngcdb_agent_api_token` | a token from an old or rebuilt server set in Vault or vars | remove `ngcdb_agent_api_token`; `NGCDB_TOKEN` is used |
| the same, `with the token from ngcdb_agent_enrol_token` | `NGCDB_TOKEN` isn't set and the enrolment token is wrong or expired | export `NGCDB_TOKEN`; make a new enrolment token for hosts not yet enrolled |
| `enrol` fails with `401` | the enrolment token is expired, revoked or from another server | a new one (step 2) |
| `enrol` fails with `409 … already enrolled` | the host has an active token on this server, but its config was removed | revoke `agent:<host>` on the Tokens page, run again |
| deployed, but the agent logs `invalid token` | the server was rebuilt at the same URL | run once with `-e ngcdb_agent_reenrol=true` (above) |

