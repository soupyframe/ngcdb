# collect-proxmox

`collect-proxmox` reads one or more Proxmox VE clusters through the API, using a
read-only token, and sends **one snapshot per cluster** to ngcdb:
`POST /api/ingest/proxmox` with scope `{"cluster": "<name>"}`.
It is a dumb collector. It reports what Proxmox says and leaves all matching to
the server. Right after each snapshot it sends the cluster's **backups** as a
second request with its own source (`proxmox-backup`, see [Backups](#backups)).

## What it sends

| CI | Identity (first match wins on the server) | Observed attributes |
|---|---|---|
| `server` (one per Proxmox node) | `fqdn` (the node name plus `domain=`, else plus the node's DNS search domain), or `name` if neither is known | `role` (always `[hypervisor]`), `cluster`, `hypervisor_status`, `cpu_model`, `cpu_cores`, `cpu_sockets`, `cpu_threads`, `memory_mb`, `hypervisor_version`, `kernel_version`, `gpus` |
| `vm` (QEMU only, no templates) | `smbios_uuid`, `primary_mac` (net0), `fqdn` (when the VM name is a dotted host name; not one ending in a number, such as `app01-192.0.2.10`); `name` only if none of these exist | `cluster`, `vmid`, `power_state`, `vcpus`, `memory_mb`, `os_type`, `mac_addresses`, `hypervisor_tags`, `onboot`, `ha_state`, `guest_agent`, `ip_addresses`, `gpu_passthrough` |

Each VM also carries the edge `vm runs_on server`.

A Proxmox node is a physical server whose role is hypervisor, so it is a
`server` CI, the same type as a bare-metal server that runs anything else.
The collector observes `role: [hypervisor]`. The server may have other
intended roles (`[hypervisor, backup]`, say) without drift; intended roles that
leave out `hypervisor` (the box is being repurposed) show as drift until the
collector stops seeing it as a hypervisor.

- **API calls:** `GET /cluster/resources` once per cluster. Then, per online
  node, `/nodes/{node}/status`, and `/nodes/{node}/dns` when `domain=` is
  not set. Per VM, `/nodes/{node}/qemu/{vmid}/config`.
  For a running VM with the agent enabled, also
  `/nodes/{node}/qemu/{vmid}/agent/network-get-interfaces`. Per online
  node `/nodes/{node}/hardware/pci`, and `/cluster/mapping/pci` once (see
  [GPUs and passthrough](#gpus-and-passthrough)).
- **VMIDs:** a VMID is only an attribute, never an identity, because it
  changes on restore.
- **Shared identities:** a VM restored or cloned beside its original keeps
  its SMBIOS UUID and MAC addresses unless asked otherwise (restore with
  *Unique*). ngcdb then can't tell them apart: the server records the first
  item that matches the CI and fails the others. So the collector sends the
  one to keep first: the running copy, else the newest (by creation time),
  else the lowest VMID, and warns naming the one kept and the others. Give the copies a new `smbios1` UUID and MAC to make each its
  own CI. Copies in different clusters arrive in different runs and aren't
  caught this way.
- **Server identity:** the Proxmox API exposes no DMI UUID or serial, so
  nodes are matched by FQDN, the node name plus a domain: `domain=` if set,
  else the node's DNS search domain (`/etc/resolv.conf`, read through the
  API). A node whose domain can't be read (offline, or no search domain)
  takes the one most nodes in the cluster have. **The FQDN must equal the
  host's `hostname -f`**, which ngcdb-agent sends: the agent never sends the
  node name, so a node identified by name, or by a different FQDN, ends up
  as two `server` CIs once the agent runs on it. Each node identified by
  name is a warning. Set `domain=` when the search domain isn't the hosts'
  own domain.
- **Guest agent:** a running VM whose agent is disabled in its config, or whose
  agent doesn't answer, gets `guest_agent: false`. A stopped VM keeps its last
  `guest_agent` and `ip_addresses` values. Loopback and link-local addresses
  are dropped, and so are those of container and virtual bridges (`docker0`,
  `br-…`, `veth…`), as ngcdb-agent drops them (`internal/netif`).

### When something can't be read

| What fails | What the collector does |
|---|---|
| `/cluster/resources`, or the token sees no nodes | Sends nothing for that cluster and exits 1. An empty snapshot would mark the whole cluster stale. |
| A node's DNS search domain (no `domain=` set) | Uses the domain most other nodes have and logs a warning; with none at all, identifies the node by name and logs a warning. |
| A node's status (for example a node that is down) | Sends the node without hardware attributes. Their previous values stay. |
| A VM's config (for example a VM on an offline node) | Leaves the VM out and sends that cluster as a **delta** instead of a snapshot, so nothing is marked stale that run. A warning is logged. |
| A backup storage's content, or the privileges to list it | Sends no backup request for that cluster (the last backup values stay), logs a warning and exits 1. The main snapshot is sent. |
| The backup jobs, or a datastore's size | Sends the backup request with `backup_jobs` and `backup_scheduled` (or the datastore's `total_bytes` and `used_percent`) kept as they were, and logs a warning. |
| The agent call returns 401 or 403 (missing privilege) | Leaves `guest_agent` and `ip_addresses` unchanged and logs a warning. A missing privilege is not a missing agent. |

Values the collector could not read are listed in the item's `keep`, so the snapshot leaves
them alone instead of removing them: a node's hardware when its status call fails or it is
offline, and `guest_agent` and `ip_addresses` for a stopped VM or an unreadable agent.

## Backups

Backups on Proxmox Backup Server storages are read through Proxmox VE, so they
are matched to VMs the collector already knows, with no second
token, but with two privileges `PVEAuditor` lacks (see
[Token setup](#token-setup-per-cluster)): `GET /storage`, then `GET /nodes/{node}/storage/{storage}/content?content=backup`
and `…/status` for each enabled storage of type `pbs`, on an online node that may
use it, and `GET /cluster/backup` once for the scheduled backup jobs.

| CI | Identity | Observed |
|---|---|---|
| `backup_datastore` (one per PBS datastore) | `datastore_ref`, `<server>/<datastore>` | `server`, `datastore`, `total_bytes`, `used_percent` |
| `vm` (every VM of the main request, same identity) | as above | `backup_count` (0 if none), `last_backup_at`, `oldest_backup_at`, `last_backup_verify` (`ok`, `failed` or `none`), `last_verified_backup_at`, `last_backup_size_bytes`, `last_backup_encrypted`, `backup_scheduled`, `backup_jobs` |

Each VM with backups has the edge `vm backed_up_to backup_datastore`, with the
storage names in `storages`.

- **Verification:** `last_backup_verify` is the newest backup's state, which is
  usually `none` until the datastore's verify job has run.
  `last_verified_backup_at` is the newest backup that passed, so a policy can ask
  for "a verified backup in the last week" without failing on every fresh one.
- **Jobs:** `backup_jobs` lists the enabled scheduled jobs that take the VM
  (`id`, `schedule`, `storage`, `mode`, and `retention` when the job sets its
  own `prune-backups`), picked as vzdump picks guests: its pool's members, else
  the job's VMID list, else every guest less `exclude` when it backs up all, and
  only on the job's node when it names one. `backup_scheduled` is whether there is
  any. A VM no job takes shows the day it is made, not when its last backup gets
  old. Jobs on any storage count, not only PBS ones.
- **Datastore size:** read through one storage that uses the datastore (every
  namespace on it reports the same). Used space goes in as a whole percentage, as
  bytes change every run and would write a change_log row each time.
- **Reused VMIDs:** a backup counts for a VM only if it was made after the VM
  was created (`meta: ctime=` in its config, which Proxmox VE sets on new VMs).
  A VM without that field counts every backup of its VMID.
- **Own source:** the request goes to `POST /api/ingest/proxmox-backup` with the
  same scope and mode as the main request (a delta when that one is). So the
  backup data never touches the VM's other attributes or its `runs_on` edge.
- **A storage that can't be read:** no backup request is sent for that cluster,
  so the last backup values and edges stay; a warning is logged and the exit
  code is 1. The main snapshot is sent as usual. When only the jobs or a
  datastore's size can't be read, the request is sent with those values kept
  as they were, and a warning.
- **One namespace per cluster:** the storage lists every backup in its
  namespace. If two clusters back up to the same datastore namespace, a VMID
  used in both counts the other cluster's backups too. Give each cluster its
  own namespace (or datastore).
- **Intended side:** `backup_policy` on a vm (for example `daily-30d` or
  `none-approved`) is set by people, not by the collector.
  `examples/policies/backup.yaml` checks it against the values above: backup
  age, a failed verification, a verified backup in the last 8 days, a job that
  takes the VM, and datastores below 85% used.
- **Not collected:** containers (LXC) and their backups, backups on storages
  other than PBS (vzdump files on `dir`, NFS or CIFS storages), the outcome of
  each job run (a failed run shows as `last_backup_at` getting old), and what
  only the backup server itself knows (garbage collection, sync jobs, its own
  verify and prune schedules).
- **Off:** `-backup-source ""`.

## GPUs and passthrough

A node's `gpus` are the display-class devices of its PCI list
(`GET /nodes/{node}/hardware/pci`), without the BMC's VGA: `vendor`,
`model`, `pci_address`, `pci_id`, and `mdev` when the card can be split
into vGPUs. ngcdb-agent on the node reports the same cards with drivers,
memory and serials, and wins (`gpus` ranks `agent` first).

A VM's `gpu_passthrough` lists the GPUs its `hostpci0` … `hostpci15`
settings pass through from the node it runs on, one entry per setting:

| Field | From |
|---|---|
| `slot` | the setting, `hostpci0` |
| `host_pci_address` | the node's address of the card (`0000:41:00.0`; `0000:41:00` for every function of it); for a resource mapping, the paths it gives on the VM's node (`;` between several) |
| `mapping` | the resource mapping named (`mapping=`, PVE 8, from `GET /cluster/mapping/pci`) |
| `mdev` | the mediated device type: a vGPU profile, the card shared |
| `vendor`, `model`, `pci_id` | the node's PCI list, matched by address |
| `pcie`, `primary_gpu` | `pcie=1`, `x-vga=1` |

So which card a VM has is its `gpu_passthrough.host_pci_address` against
the `pci_address` in its node's `gpus` (the node is the one it `runs_on`).
Other devices passed through (NICs, disk controllers) are left out. A VM
without passthrough has no `gpu_passthrough`. If a node's PCI list can't be
read, the node keeps its last `gpus` and its VMs with `hostpci` their last
`gpu_passthrough`, with a warning; the same for VMs using a mapping when
the mappings can't be read. A server whose schema pack predates these keys
rejects the items carrying them: the collector sends again without them
and logs a warning.

## Token setup (per cluster)

```bash
pveum user add ngcdb@pve --comment "ngcdb collector (read-only)"
pveum aclmod / -user ngcdb@pve -role PVEAuditor
pveum user token add ngcdb@pve collector --privsep 1
pveum aclmod / -token 'ngcdb@pve!collector' -role PVEAuditor
```

The secret is printed only once. Store it in a file readable only by the
collector's user, or in an environment variable (see below).

**Backups need two more privileges.** Proxmox VE lists a backup only to a
token with `Datastore.AllocateSpace` on the storage and `VM.Backup` on the VM
(or `Datastore.Allocate` on the storage); it leaves the others out of the list
without an error. With `PVEAuditor` alone every backup storage looks empty, so
the collector checks the token's privileges first (`GET /access/permissions`)
and, when they are missing, sends no backup request and exits 1 rather than
report every VM without backups. Grant them on each PBS storage and on `/vms`,
to the user and the token. **A role granted on a path replaces what the token
inherits there from `/`**, so grant `PVEAuditor` on those paths too, or the
token loses `VM.Audit` and `Datastore.Audit` and sees no VMs (the collector
then sends nothing and exits 1):

```bash
pveum role add NgcdbBackupList -privs "Datastore.AllocateSpace,VM.Backup"
pveum aclmod /storage/pbs-a -user ngcdb@pve -role PVEAuditor,NgcdbBackupList
pveum aclmod /storage/pbs-a -token 'ngcdb@pve!collector' -role PVEAuditor,NgcdbBackupList
pveum aclmod /vms -user ngcdb@pve -role PVEAuditor,NgcdbBackupList
pveum aclmod /vms -token 'ngcdb@pve!collector' -role PVEAuditor,NgcdbBackupList
```

Check the result: `pveum user token permissions ngcdb@pve collector --path /vms/<vmid>`
lists `VM.Audit` and `VM.Backup`, and `--path /storage/pbs-a` lists
`Datastore.Audit` and `Datastore.AllocateSpace`.

These are **not read-only**: with them the token can also start a backup of
any VM to that storage, and delete backups on it that are not protected.
Proxmox VE has no privilege that only lists backups. If that is too much,
leave backups off (`-backup-source ""`).

`PVEAuditor` includes `Sys.Audit` (the PCI list and the backup jobs),
`Datastore.Audit` (backup contents and storage status) and, on PVE 8,
`Mapping.Audit` (mappings it can't see are left out of the list).

**Guest agent privileges:** `PVEAuditor` covers everything above except,
depending on your Proxmox VE version, the guest agent call. On PVE 8 that call
needs `VM.Monitor`, which also opens the QEMU monitor, so it is not read-only.
Newer releases split out narrower guest-agent privileges. Check
`pveum role list` for your version, and grant the narrowest privilege that
allows `network-get-interfaces`, or nothing at all. Without it, the collector
still works, but it has no in-guest IPs.

## Configuration

Each cluster is a `-cluster` spec (repeatable) of comma-separated `key=value`
pairs:

| Key | Meaning |
|---|---|
| `name` | Cluster name, used as the snapshot scope (required, for example `pve-a`) |
| `url` | API URL, for example `https://pve-a.example.local:8006` (required) |
| `token-id` | `user@realm!tokenname` (required) |
| `secret-file` | File holding the token secret. Default: env `PVE_TOKEN_SECRET_<NAME>` |
| `domain` | DNS domain appended to node names to form their FQDN. Default: each node's DNS search domain |
| `ca-file` | Extra CA bundle to trust, for example a copy of the cluster's `/etc/pve/pve-root-ca.pem` |
| `insecure` | Skip TLS verification (`insecure` or `insecure=true`). For labs only. |

`<NAME>` is the cluster name in upper case, with any character other than a
letter or digit replaced by `_` (so `pve-a` becomes `PVE_TOKEN_SECRET_PVE_A`).
Secrets are never accepted on the command line. Instead of flags, the specs can
go in `PVE_CLUSTERS`, separated by `;` or newlines.

| Flag | Env | Default | |
|---|---|---|---|
| `-ngcdb-url` | `NGCDB_URL` | | ngcdb base URL |
| `-ngcdb-token-file` | `NGCDB_TOKEN` | | ngcdb API token with the `write` scope |
| `-source` | | `proxmox` | ingest source name |
| `-backup-source` | | `proxmox-backup` | ingest source name for backups; empty turns backups off |
| `-concurrency` | | `8` | parallel per-VM calls per cluster |
| `-timeout` | | `30s` | per Proxmox HTTP request |
| `-dry-run` | | | print the ingest requests as JSON; send nothing |
| `-every` | | `0` (once) | keep running, once per interval (at least `1m`); a failed run is tried again after a minute, then doubling |
| `-v` | | | log every warning, not just the first five |

**Exit codes:**
- `0`: every cluster was sent (a degraded delta counts as sent).
- `1`: a cluster could not be read or sent, or ngcdb rejected an item or edge.
- `2`: usage error.

Create the ngcdb token on the server:

```bash
ngcdb token create -name collector-proxmox -scopes collect -source proxmox,proxmox-backup
```

It can send this collector's data, for every cluster, and nothing else. The
two sources are the VMs and nodes, and their backups; if you change `-source`
or `-backup-source`, name those instead.

## Running it

```bash
export NGCDB_URL=https://ngcdb.example.local NGCDB_TOKEN=ngcdb_…
export PVE_TOKEN_SECRET_PVE_A=…
collect-proxmox -dry-run -cluster 'name=pve-a,url=https://pve-a.example.local:8006,token-id=ngcdb@pve!collector,domain=example.local,ca-file=/etc/ngcdb/pve-a-ca.pem'
```

In the server's compose project, with no timer or other host: the image
holds the collector, and the `proxmox` profile runs it with `-every 15m`
and its settings from `collect-proxmox.env` (docs/deploy.md, "Collectors").

### systemd timer (every 15 minutes)

`/etc/ngcdb/collect-proxmox.env` (mode 0600, owned by the `ngcdb` user):

```
NGCDB_URL=https://ngcdb.example.local
NGCDB_TOKEN=ngcdb_…
PVE_CLUSTERS='name=pve-a,url=https://pve-a.example.local:8006,token-id=ngcdb@pve!collector,domain=example.local;name=pve-b,url=https://pve-b.example.local:8006,token-id=ngcdb@pve!collector,domain=example.local'
PVE_TOKEN_SECRET_PVE_A=…
PVE_TOKEN_SECRET_PVE_B=…
```

`/etc/systemd/system/collect-proxmox.service`:

```ini
[Unit]
Description=ngcdb Proxmox VE collector
Wants=network-online.target
After=network-online.target

[Service]
Type=oneshot
User=ngcdb
EnvironmentFile=/etc/ngcdb/collect-proxmox.env
ExecStart=/usr/local/bin/collect-proxmox
NoNewPrivileges=yes
ProtectSystem=strict
ProtectHome=yes
PrivateTmp=yes
```

`/etc/systemd/system/collect-proxmox.timer`:

```ini
[Unit]
Description=Run the ngcdb Proxmox VE collector every 15 minutes

[Timer]
OnCalendar=*:0/15
RandomizedDelaySec=60
Persistent=true

[Install]
WantedBy=timers.target
```

```bash
systemctl enable --now collect-proxmox.timer
```

### cron

The file works for both (systemd strips the quotes), so `/etc/crontab` can
source it:

```
*/15 * * * * ngcdb set -a; . /etc/ngcdb/collect-proxmox.env; /usr/local/bin/collect-proxmox
```
