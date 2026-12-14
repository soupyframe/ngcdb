# ngcdb-agent

`ngcdb-agent` is ngcdb's collector on every host. Every 10
minutes it reads the host's identity, facts and installed packages and sends
them as **one snapshot**: `POST /api/ingest/agent` with scope
`{"host": "<host>"}`, using the host's own **ingest token**, which can send
that host's snapshot and nothing else.

Linux and Windows hosts: facts, packages (on Windows, installed programs),
services (systemd units, Windows services), listening ports and outbound connections, with endpoints linked to
applications (`exposed_by`). On Linux it also reports the containers of a Docker or Podman engine
([Containers](#containers)). On Windows it runs as a service (see
[Windows](#windows)).

## What it sends

The same identity and attributes as the `ngcdb.cmdb.facts` Ansible role, so
the agent lands on the CI that Proxmox or Ansible already reported:

| Read from | Sent as |
|---|---|
| `systemd-detect-virt --container`, then `--vm` (without systemd: `/run/systemd/container`, `container=` in PID 1's environment, `/.dockerenv`; DMI vendor and product) | CI type: `vm` for a container (an LXC guest on Proxmox) or a guest of any hypervisor (KVM/QEMU, Hyper-V, so every Azure VM, VMware, Xen...), `server` for bare metal. `-type` on enrol overrides it. In a container no DMI is read at all (it is the host's: its UUID would make every container on the host one CI), so a container is known by its FQDN |
| `/sys/class/dmi/id/product_uuid` | identity `smbios_uuid` (vm) or `dmi_uuid` (server); firmware placeholders are left out |
| `/sys/class/dmi/id/product_serial` | identity `serial` (servers) |
| host name, else `hostname -f`, else the resolver | identity `fqdn` (only a name with a domain); the short name is the new CI's label. With none of the three, identity `name` |
| `/etc/os-release` | `os`: `NAME VERSION_ID`, for example "Rocky Linux 9.4" |
| `/proc/meminfo` | `memory_mb` |
| interface addresses (not loopback or link-local, and not container or virtual bridges such as `docker0`, `br-*`, `veth*`, `virbr*`, `cni*`, whose addresses repeat across hosts) | `ip_addresses`, which make the host findable by address |
| `/proc/cpuinfo` | vm: `vcpus`; server: `cpu_model`, `cpu_sockets`, `cpu_cores`, `cpu_threads` |
| `/proc/sys/kernel/osrelease`, DMI vendor and product | server: `kernel_version`, `vendor`, `model` |
| `dpkg-query` (Debian, Ubuntu), else `rpm -qa` | `packages`; rpm versions as `epoch:version-release`, as the facts role does |
| `systemctl list-unit-files`, `list-units` and `show` (a host booted with systemd), each running unit's main process (`/proc/<pid>/exe`, `comm`, `cgroup`), `dpkg-query -S` or `rpm -qf` | `services`, as on Windows (see [Services on Linux](#services-on-linux)) |
| `/sys/bus/pci/devices` (display-class devices; names from `pci.ids`; driver; `mem_info_vram_total` for AMD), then `nvidia-smi` if installed | `gpus`, one entry per card (see [GPUs](#gpus)) |
| `/var/run/docker.sock`, else `/run/podman/podman.sock` (`GET /containers/json?all=1`; a host with neither has no containers) | a `container` CI per Compose service or named container, `container_on` the host (see [Containers](#containers)) |
| `ipmitool lan print` and `mc info` on bare-metal Linux with `/dev/ipmi0` | a `management_controller` CI (iDRAC, iLO, XClarity, BMC) that `manages` the server (see [Management controllers](#management-controllers)) |

A DMI file that exists but can't be read (they are root-only) is sent in
`keep`, so its last value stays. If neither package manager answers, the
item has no `packages` and the CI keeps its last list. The infra pack ranks
the source `agent` below `proxmox` and above `ansible-facts`
(`x-ngcdb-sources`), so for vCPUs and memory the hypervisor's view still
wins, and the facts role can drop what the agent covers.

## Windows

The same item, read through Windows APIs instead of `/sys` and `/proc`:

| Read from | Sent as |
|---|---|
| the raw SMBIOS table (`GetSystemFirmwareTable`), system information | identity `smbios_uuid` or `dmi_uuid` (formatted as Linux shows it), `serial` (servers), `vendor`, `model`; the vendor and model decide `vm` (a guest of any hypervisor, such as a Proxmox or Azure VM) or `server` (bare metal) |
| the computer's DNS name (host name plus primary DNS suffix) | identity `fqdn`; a workgroup machine has none, and the resolver is not asked (Docker Desktop's hosts file would name every such machine `host.docker.internal`) |
| `HKLM\SOFTWARE\Microsoft\Windows NT\CurrentVersion` | `os`, for example "Windows Server 2022 Standard 21H2" (build 22000 and later reads "Windows 11", which the registry still calls 10); `kernel_version` "10.0.20348.2700" |
| `GetLogicalProcessorInformationEx`, the processor's name in the registry | `cpu_sockets`, `cpu_cores`, `cpu_threads` (all processor groups), `cpu_model`; vm: `vcpus` |
| `GlobalMemoryStatusEx` | `memory_mb` |
| adapters that are up (`GetAdaptersAddresses`), leaving out WSL, the Default Switch, container NAT and tunnel adapters, temporary IPv6 addresses (they change daily) and deprecated ones | `ip_addresses` |
| the machine-wide Uninstall keys, 64-bit (`x64`) and 32-bit (`x86`, `WOW6432Node`) | `packages`: name and version as "Installed apps" lists them, leaving out system components, updates and entries without a version, except a hidden (system component) product a service runs from, which suites often install their server parts as. Not WMI's `Win32_Product`, which sees MSI installs only and makes Windows Installer check every one. Per-user installs are not seen |
| the service manager (`EnumServicesStatusEx`, then each service's configuration) | `services`: name, display name, process (the executable without `.exe`), the TCP ports its process listens on (`listen_ports`, matched by process ID from the TCP table, so two instances of one program differ), product and version (the executable's version information: ProductName and ProductVersion, else the fixed version numbers), the executable's own file version (`file_version`, which a hotfix that replaces the file moves), the package it belongs to (`package`, in order: the product Windows Installer records as installing the executable, read from its component records under `Installer\UserData\S-1-5-18\Components` and rescanned only when they change; else the listed program whose folder, its InstallLocation or else its DisplayIcon's folder, holds the executable, the most specific folder winning, with folders right under a drive's top level such as `C:\Program Files` and the Windows folder not counting; else the one program named exactly like the service), state and start type of each service whose executable is outside the Windows folder, so Windows' own services are left out. Creating an application in the UI offers these for the host it runs on, and picking one or more fills the component's name, processes, `listen_ports` and product. The component's page shows each one's package and version on every host it runs on. If the list can't be read the last one stays (`keep`). A server whose host types have no `services` attribute, or an older one without these keys (schema pack not updated), rejects the host for it: the agent then sends the snapshot again without it and logs a warning |
| the present display adapters (SetupAPI, display class) and their driver keys, then `nvidia-smi` if installed | `gpus`, one entry per card (see [GPUs](#gpus)) |
| the TCP tables with owning PIDs (`GetExtendedTcpTable`, from trajectory's agent) and a process snapshot | endpoints and connections as on Linux; process names lose `.exe`, so `postgres.exe` is `exposed_by` the application `postgres` |

The SMBIOS table, registry and TCP tables are readable without
administrator rights, so `show` works from any prompt; the service runs as
LocalSystem.

### Install on Windows

In an elevated PowerShell, with the binary in
`C:\Program Files\ngcdb-agent\ngcdb-agent.exe`:

```powershell
$env:NGCDB_ENROL_TOKEN = '<enrolment token>'
& 'C:\Program Files\ngcdb-agent\ngcdb-agent.exe' enrol -url https://ngcdb.example.local
Remove-Item Env:NGCDB_ENROL_TOKEN
& 'C:\Program Files\ngcdb-agent\ngcdb-agent.exe' service install
```

`enrol` writes `%ProgramData%\ngcdb-agent\agent.json` with access for
SYSTEM, Administrators and its owner only (the folder is readable by every
user, and the file holds the token). `service install` creates and starts
the service `ngcdb-agent` ("ngcdb agent"): LocalSystem, automatic (delayed)
start, restarted a minute after a failure, running `ngcdb-agent run -config
<file>`. Its log is the Application event log, source `ngcdb-agent`.
`ngcdb-agent service uninstall` stops and removes it and leaves the config;
revoke the host's token to stop the host for good. To upgrade, stop the
service (`Stop-Service ngcdb-agent`), replace the binary and start it again.

## GPUs

`gpus` lists every GPU in the host, one entry per card, with `vendor`,
`model`, `pci_address` (`0000:01:00.0`), `pci_id` (`10de:2504`),
`memory_mb`, `driver` (Linux), `driver_version` and, from `nvidia-smi`,
`serial` (data-centre cards; consumer cards have none) and `uuid`.

- **Linux:** the PCI devices of the display class (VGA, 3D controllers such
  as data-centre cards), named from the PCI ID database
  (`/usr/share/hwdata/pci.ids` or `/usr/share/misc/pci.ids`; without one
  the model is the PCI ID). A card bound to `vfio-pci` (a Proxmox node
  passing it to a VM) is listed with that driver; `nvidia-smi` can't see
  it. In a container (LXC) only the cards `nvidia-smi` can open count, as
  the container sees its host's whole PCI bus.
- **Windows:** the display adapters Windows has now (a removed card's
  registry keys are ignored), PCI devices only, so the Basic Display
  Adapter, remote and virtual displays and a Hyper-V guest's adapter are
  left out. The model is the driver's name, the memory what the driver
  records (`HardwareInformation.qwMemorySize`).
- **Both:** a server's management controller VGA (ASPEED, Matrox) and the
  adapters a hypervisor emulates (QEMU, QXL, virtio, VMware, Hyper-V) are
  not GPUs. `nvidia-smi`'s name, memory, driver version, serial and UUID
  replace what the bus scan found for the same card.

A host with no GPU sends `[]`, so a removed card disappears. In a VM the
list is what the guest sees: a passed-through card under the guest's own
PCI address. Which node card it is comes from Proxmox (`gpu_passthrough`,
see collect-proxmox's README). `gpus` ranks `agent` above `proxmox`.

A server whose schema pack predates `gpus` (or `services`) rejects the host
for it; the agent then sends the snapshot again without it and logs a
warning. Apply the updated pack.

## Services on Linux

On a host booted with systemd the agent sends the same `services` list
as on Windows, so creating an application on a Linux host offers its
services under "Runs on", and the component's page shows each one's
package and version. One entry per installed service unit (enabled or
not, running or not; instances such as `postgresql@15-main.service`
while they are loaded):

| Key | From |
|---|---|
| `name`, `display_name` | the unit and its `Description` |
| `process` | the main process's name (`comm`, as endpoints name their process) while it runs, else the ExecStart program's file name |
| `listen_ports` | the TCP ports of every process in the unit's cgroup, so a worker's socket counts |
| `package`, `version` | the package owning the program (`dpkg-query -S`, trying the `/usr`-merged alias and link target too; else `rpm -qf`) and its version from the host's package list. The program is the main process's executable while it runs (`postgres`, not the `pg_ctlcluster` wrapper), unless that is an interpreter (`python3`, `java`, `perl`, a shell…), then the ExecStart program (a virtualenv's `gunicorn`) |
| `state` | `running`, `stopped`, `starting`, `stopping`, `failed`, or the sub-state (`exited` for a one-shot that ran) |
| `start` | `auto` (enabled), `manual` (disabled), `disabled` (masked), else systemd's word (`static`, `indirect`, `generated`) |

**The operating system's services are left out**, as Windows leaves out
those under the Windows folder. On Linux nearly everything, nginx and
PostgreSQL too, comes from the distribution, so the test is the package
that owns the program, not its folder: a unit is the operating system's
if it runs one of systemd's own helpers (`/usr/lib/systemd/`), or its
package is a base-system package: Debian priority `required`, `important`
or `standard`, or one of a built-in list (`osPackages` in `systemd.go`:
systemd, D-Bus, OpenSSH, cron, rsyslog, chrony, NetworkManager, LVM,
polkit, firewalld, cloud-init, the hypervisor guest agents and the like).
A program no package owns (`/opt`, `/usr/local`) is always an
application. Units that only run a shell (`ExecStart=/bin/sh -c …`) are
taken for the operating system's; bring one back with `services_include`,
and leave noise out with `services_exclude` (both in `agent.json`).
Masked units, transient ones (`systemd-run`) and templates are not
services. Without systemd the item has no `services`; if `systemctl`
fails the last list stays (`keep`).

## Containers

On a Linux host with Docker or Podman, the agent reads the engine's socket
(`/var/run/docker.sock`, else `/run/podman/podman.sock`; it runs as root, so
it can) and sends a `container` CI for each Compose service or named
container, `container_on` the host. No socket means no containers, and no
extra setup; a socket nothing listens on is passed over for the next.
Containers made by Swarm or Kubernetes are left out: they are named by task
or pod, so each redeploy would be a new CI. An LXC guest is itself a
container, so the agent in one sends none.

- **Identity is the service or the name, never the container ID.** A Compose
  container is `<host>/<project>/<service>`, so a scaled service is one CI
  (`replicas` counts the running ones) and a recreated one (an upgrade, a
  redeploy, a new name) updates the same CI. Any other container is
  `<host>/<container name>`. The container ID is not stored. Renaming the
  host, the Compose project or the service makes a new CI, and what was
  declared to depend on the container stays on the old one.
- **Short-lived containers stay out.** A Compose service is always reported;
  any other container only while it runs, so an exited one-off `docker run`
  never becomes a CI, and a `docker compose run` one-off is not counted as
  its service. A running container with a random name (started without
  `--name`, a CI job) is a CI like any other: leave those out with
  `containers_exclude` in `agent.json`, globs of container names or Compose
  service names, for example `["ci-runner-*"]`.
- **What it sends** (all observed): `container_name`, `compose_project`,
  `compose_service`, `image`, `image_id` (the digest, which moves when the
  same tag is pulled again), `state` (in Docker's words, for Podman too),
  `created_at`, `replicas`, `published_ports` (host ports) and `networks`.
- **What needs a container is declared** in ngcdb, for example a service that
  `depends_on` it, so the host's failure reaches the service
  (`docs/modelling.md`, Containers).
- A container that is no longer reported goes `stale` after the usual three
  missed snapshots, also when the engine is stopped. An engine that accepts
  the connection but answers with an error, or not in time, says nothing
  about its containers: that run is sent as a delta, which marks nothing
  stale. Either way the agent logs a warning.
- **The host's token must allow the `container` type.** Enrol with
  `-types vm,server,endpoint,container` (in **Add a host**, tick Container
  under Options). A host enrolled without it still sends everything else:
  the server refuses its containers and the agent logs a warning and sends
  the snapshot without them; enrol it again to add them (a token's types
  can't be widened). A server whose schema pack has no `container` type
  yet is handled the same way: apply the updated `schema-packs/infra`.

## Management controllers

On a bare-metal Linux server (not a VM or container) with the kernel's
IPMI driver loaded (`/dev/ipmi0`; `modprobe ipmi_devintf`) and `ipmitool`
installed, the agent reads its own iDRAC, iLO, XClarity Controller or BMC
in-band and sends it as a `management_controller` CI that `manages` the
server. It never logs in to the controller and reads nothing about its
accounts (`lan print` also shows the SNMP community string, which is not
read). No IPMI device or no `ipmitool` sends no controller and costs
nothing.

- **What it sends** (all observed): from `ipmitool lan print` the
  `address`, `address_source` (static or DHCP) and `mac_address` (its
  identity); from `ipmitool mc info` the `firmware_version` (IPMI gives
  major and minor only, `7.10`, which is what a firmware policy compares),
  the `manufacturer` and the `product`, from the manufacturer's ID (Dell
  iDRAC, HPE iLO, Lenovo XClarity, else a plain IPMI BMC).
- It is named after the server, `hv-01-idrac` (`-ilo`, `-xcc`, `-bmc`).
  Declare its FQDN, licence or intended address on its page; a different
  observed address shows as drift.
- A controller ipmitool can't read this run is not sent, so it goes
  `stale` after the usual three missed snapshots, and back to `active` when
  it is read again.
- **The host's token must allow the `management_controller` type.** Enrol
  with `-types vm,server,endpoint,management_controller` (in **Add a host**,
  tick Management controller under Options). A host enrolled without it
  still sends everything else: the agent logs a warning and sends the
  snapshot without the controller; enrol it again to add it. A server whose
  schema pack has no `management_controller` type yet is handled the same
  way: apply the updated `schema-packs/infra`.
- Windows servers send none yet (Dell iSM, HPE AMS or WMI's IPMI are
  still to be chosen).

## Ports and connections

The agent reads the TCP socket table (`/proc/net/tcp` and `tcp6`; the parser
comes from trajectory's agent) and names each socket's process from
`/proc/<pid>/fd`. **Run it as root**: as another user it can name only that
user's own processes, and can't read the DMI UUID or serial.

| Seen | Sent as |
|---|---|
| a listening port | an `endpoint` item ("TCP service"), identity `endpoint_ref` = `<fqdn>/tcp/<port>`, with `protocol: tcp`, `port` and `process_name`; edge `endpoint listens_on <host>`. IPv4 and IPv6 listeners on one port are one endpoint. If one process listens there, also edge `endpoint exposed_by application`, the target given by **name** (the process name) with `match: {listen_ports: <port>}`: the server picks the application of that name (or listing it in `processes`) `deployed_on` this host, or the only one deployed nowhere, and links nothing if no application has the name (ingest/README.md, "Edge targets by name") |
| an established connection from a port nothing listens on (an outbound one) | edge `<host> connects_to endpoint`, the target given by **address** and `{protocol: tcp, port}`: the server pairs it with the endpoint that listens there on the host using that address, and lists it as an **unknown dependency** on the ingest run if there is none (ingest/README.md, "Edge targets by address"). The local processes go in the edge's `processes` |
| a connection to the host itself | nothing: it says nothing about other CIs, and the host's own endpoint may not exist |
| an inbound connection (to a listening port) from another machine | edge `endpoint consumed_by <peer>`, the peer given by **address** only: the server finds the vm or server using it. Kept for the same 24-hour window |

**A listening port becomes a CI only when it matters.** Every endpoint is
sent with `when_linked: [exposed_by, consumed_by]`, so the server writes it
only if an application named like its process (or listing it in `processes`) exists (as below) or one of
the machines that connected in within the window is a CI. Ports nothing
known uses (on Windows, `svchost`, `lsass` and RPC's dynamic ports) are
counted as `skipped` and never written; an endpoint that stops qualifying
goes stale after a few runs and comes back if it qualifies again. An
application or host created later makes the port a CI on the listening
host's next run. Clients without an agent count too, since the listening
side sees them.

Connections count for a **24-hour window** after they were last seen (kept
in `/var/lib/ngcdb-agent/state.json`), so one idle at poll time doesn't come
and go. Connections to internet addresses are left out unless
`"include_public": true` (they would only fill the unknown-dependency list).
If the socket table can't be read the agent sends nothing that run, since a
snapshot without it would drop every endpoint and connection.

A port that listens on IPv4, IPv6 or both is one `<host>/tcp/<port>` CI.

An endpoint is `exposed_by` the application named like its process, or
whose `processes` list holds it (`haproxy-shop` with `processes:
[haproxy]`); the server picks it: the agent's token can't
read application CIs, so it names the target by name (see the table above).

## Applications on the host

The agent never creates or joins applications by itself. For each service
it reports (name and process) it sends a `deployed_on` edge into the host,
from the application of that name (`incoming: [deployed_on]`, ingest/README.md,
"Edges into the item"). The server writes one only for an application a
person already placed on this host (an intended `deployed_on`), so those
placements are observed and drop when the service goes. A service no
application claims shows in the UI as a proposal (Proposed components,
`GET /api/proposals`): create a component from it, add the host to the
component that runs it elsewhere, or dismiss it. `application_type: none`
sends none of these edges; neither does a run whose services could not be
read, which leaves the last ones alone.

## Network sweep

An agent can also find the machines on a network that ngcdb doesn't know.
In the UI, edit a prefix, tick **Scan for responding
addresses** and pick the host under **Scanned by** (any host whose agent
reported in the last day, which can reach the prefix). That host's agent
then:

1. asks the server every 10 minutes which prefixes are its own
   (`GET /api/scan-jobs`, with its own ingest token: no other token or
   setting is needed);
2. sweeps each one that is due (never swept, or longer ago than
   `scan_interval`, default `1h`): one ping to every host address, at most
   500 a second, then a read of its ARP table, so a machine that drops ping
   but sits on the scanner's own subnet still shows;
3. reports what responded (`POST /api/seen-addresses/agent`), each address
   with how (`icmp`, `arp`); an empty sweep is reported too.

ngcdb keeps the first and last time each address was seen and never hands
one of them out as a free address. IPv4 only, at most a /16 per prefix; a
/24 takes a few seconds.

| | Ping | ARP table |
|---|---|---|
| Linux | an unprivileged ICMP socket (groups in `net.ipv4.ping_group_range`, which most distributions open to everyone), else a raw one (root or `CAP_NET_RAW`; the service runs as root) | `/proc/net/arp`, complete entries |
| Windows | `IcmpSendEcho`, no administrator rights needed | `GetIpNetTable`, dynamic and static entries |

`ngcdb-agent scan -prefix 192.0.2.0/24` sweeps a prefix now and prints what
responds, sending nothing, to try it from a host. `"scan_interval": "off"`
in the config file stops a host sweeping whatever the server assigns.

## Install

For a few hosts, use **Add a host** in the web UI (`#/hosts/new`, an admin): it
shows the commands to paste on a Linux or Windows host, which fetch this binary
from the server (`GET /api/agent/{file}`) and do the steps below.
With Ansible, use the role `ngcdb.cmdb.agent` (`ansible/README.md`, "The agent role"):
it does the steps below on Linux and Windows, enrols only hosts not yet enrolled with this server (`ngcdb_agent_url`), and
upgrades in place. By hand:

1. Once, on the ngcdb server, create an enrolment token. It can only issue
   host tokens for source `agent` and these types; give it an expiry and
   create a new one for each rollout:

   ```sh
   ngcdb token create -name agent-enrol -scopes enrol -source agent -types vm,server,endpoint,container,management_controller -expires 24h
   ```

2. On each host, as root, copy the binary to `/usr/local/bin/ngcdb-agent` and
   enrol. Enrolment names the host by its FQDN (`-host` to choose) and
   writes `/etc/ngcdb-agent/agent.json`, mode 0600, holding the host's token
   (`-config FILE`, or `NGCDB_AGENT_CONFIG`, names another file for
   `enrol`, `run` and `show`):

   ```sh
   NGCDB_ENROL_TOKEN=<enrolment token> ngcdb-agent enrol -url https://ngcdb.example.local
   ngcdb-agent show        # what it would send
   ngcdb-agent run -once   # send it now
   ```

3. Run it as a service:

   ```ini
   # /etc/systemd/system/ngcdb-agent.service
   [Unit]
   Description=ngcdb host agent
   Wants=network-online.target
   After=network-online.target

   [Service]
   ExecStart=/usr/local/bin/ngcdb-agent run
   Restart=on-failure
   RestartSec=60

   [Install]
   WantedBy=multi-user.target
   ```

   ```sh
   systemctl daemon-reload && systemctl enable --now ngcdb-agent
   ```

The agent sends a snapshot at start and then every 10 minutes, with up to
10% jitter so a fleet spreads out. A failed send is logged and tried again
next time. Re-sending an unchanged host writes nothing.

Optional keys in `agent.json` (enrol writes `url`, `host`, `token`, `source`
and `type`):

| Key | Default | |
|---|---|---|
| `interval` | `10m` | time between snapshots, at least `1m` |
| `window` | `24h` | how long a connection counts after it was last seen |
| `state` | `/var/lib/ngcdb-agent/state.json` | where the window is kept |
| `include_public` | `false` | also report connections to internet addresses |
| `application_type` | `application` | the CI type endpoints are `exposed_by` and services are `deployed_on` the host from; `none` sends neither |
| `services_include` | none | globs of systemd units (with or without `.service`) to report although the agent takes them for the operating system's, for example `["postfix"]` |
| `services_exclude` | none | globs of services (systemd units or Windows services) to leave out |
| `containers_exclude` | none | globs of container names or Compose service names to leave out |

## Which hosts run an old agent

The server records each host's agent version as observed `agent_version`
(on `server` and `vm`), read from the agent's User-Agent
(`ngcdb-agent/v0.1.53`), so agents of every release show up, not only new
ones. Apply the infra pack of the server's release first (older types lack
the property, and nothing is recorded; the next run of each agent fills it
in). Then the CI list filter `observed.agent_version:lt:0.1.53` lists the
hosts on an agent older than 0.1.53, a host's
History shows when it was upgraded, and the policy `agent-up-to-date` in
`examples/policies/agent-coverage.yaml` reports them (raise its version
after each rollout).

## Stopping an agent, re-enrolling a host

Revoking the host's token is the kill switch: the server refuses it at once
and the agent logs that the token was refused.

```sh
ngcdb token revoke agent:app01.example.local
```

A host that has an active token can't enrol again (409), so whoever holds
the enrolment token can add hosts but not take one over. To re-enrol a
reinstalled host, revoke its old token first, then `enrol -force`.

Nor can one host's token write another host's CIs: an item whose identity
matches a CI that another host's active token reports fails (the rest of
the snapshot is written), whatever identity the item sends. When a host
is renamed, it enrols under its new name; revoke the old name's token and
its next snapshot takes the CI over.

## Building

```sh
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags "-X github.com/soupyframe/ngcdb/internal/version.Version=$(git describe --always)" ./cmd/ngcdb-agent
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -ldflags "-X github.com/soupyframe/ngcdb/internal/version.Version=$(git describe --always)" ./cmd/ngcdb-agent
```

`TestAgentOnWindows` (integration tag) runs the agent against the Windows
machine running the test, with a real server; the Windows-only unit tests
cover the service handler.
