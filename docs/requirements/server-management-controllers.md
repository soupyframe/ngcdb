# Requirement: server management controllers (iDRAC, iLO, BMC)

**Status: proposed (2026-12-01). Not built.** This page records what ngcdb
should hold about a physical server's out-of-band management controller,
how it links to its server, and how it could be collected. It follows
`docs/modelling.md`. It covers Dell iDRAC, HPE iLO, Lenovo XClarity
Controller and plain IPMI BMCs alike: one vendor-neutral type, with the
product as an attribute (a variant is an attribute, not a type).

## Why they are CIs, not server attributes

A `bmc_address` attribute on `server` would hold the address and little
else. A management controller passes the modelling guide's test for a
thing in its own right:

- **Own identity and address:** it has its own MAC address, IP address
  and DNS name, usually on a separate management VLAN.
- **Own lifecycle:** its firmware is updated apart from the server's, and
  it has its own licence (iDRAC Express, Enterprise or Datacenter; iLO
  Standard or Advanced).
- **Own failures:** a controller can be unreachable or need a reset while
  the server runs fine. And when the server is down, the controller is how
  people get to its console.
- **Own risk:** controller firmware has its own security advisories, so
  "which servers have iDRAC firmware older than X" is a real question.

As CIs they are also found by address. The network sweep on the
management prefix then shows controllers as known CIs rather
than unknown addresses, and `GET /api/resolve?ip=` names them.

## R1. A `management_controller` CI type

A plain type in `schema-packs/infra` (not `x-ngcdb-inventory`: Ansible
does not log in to it over SSH; see R4 for how playbooks reach it).

- `identity_keys: [mac_address, fqdn, name]`. The MAC address is the
  controller's own hardware identity. Its IP address is not an identity:
  it is renumbered when the management network changes.
- `x-ngcdb-detail: true`: it is a detail of its server, like a host's
  ports. This changes little in practice: `manages` has no impact (R2),
  so an impact answer never reaches a controller anyway. It records the
  intent, and keeps a controller out of impact answers if a later edge
  type does reach one.
- Attributes:
  - `product`: enum (`idrac`, `ilo`, `xcc`, `ipmi`) with `x-ngcdb-labels`
    (`iDRAC`, `iLO`, `XClarity Controller`, `IPMI BMC`).
  - `address`: `anyOf` `format: ipv4` / `ipv6`, so IPAM finds it. Both
    kinds: people declare the address it should have, and a collector
    reports the one it has, so a difference shows as drift.
  - `fqdn` (both kinds), `mac_address` (observed).
  - `firmware_version`, `model` (for example `iDRAC9`), `license` (the
    licence tier as the controller reports it); all observed.
  - `environment` from the shared definitions.
- Naming convention for the CI's `name`: the server's name and a suffix
  (`hv-01-idrac`), so the two sort together.

**Hard rule: no controller credentials are stored.** Not the username,
not the password, not a default-password flag that could be read as one.
A collector that logs in to controllers holds its own read-only
credentials in its own environment file, like `collect-azure`.

## R2. A `manages` relationship to the server

A new relationship type in `schema-packs/infra/relationships.yaml`:

```yaml
kind: relationship_type
name: manages
inverse_name: managed_by
description: An out-of-band management controller (iDRAC, iLO, BMC) in this server.
from_types: [management_controller]
to_types: [server]
cardinality: one_to_one
layer: physical
impact:
  direction: none
  mode: none
```

- **One to one:** a server has one controller, and a controller sits in
  one server. Cardinality is enforced per kind.
- **No impact either way:** a controller failing does not take the server
  down, and a server failing (an OS crash, a powered-off host) leaves its
  controller up. A total power loss takes both, but the monitoring system
  reports that as both being down.
- People can declare the edge (intended) for servers no collector sees
  yet. A collector reports it as observed, and a difference shows in edge
  drift.
- The controller's CI page shows its server among its facts (placement
  is the observed outgoing `*_to_one` links, and `manages` points from
  the controller). The server's page lists the controller under its
  relationships as `managed_by`, so its address is one click from the
  server. Showing it among the server's facts would need placement to
  read incoming one-to-one links too; that is a separate UI change.

## R3. Collection

ngcdb has two ways to learn about a controller. Build R3a first. It needs
no new credentials.

### R3a. In-band, from ngcdb-agent on the server

The host can read its own controller's network settings without logging
in to the controller:

- **Linux:** `ipmitool lan print` (needs the `ipmi_devintf` driver and
  root, which the agent's service has) gives the address, MAC and source
  (static or DHCP). The firmware version comes from `ipmitool mc info`.
- **Windows:** the vendor's management agent (Dell iSM, HPE AMS) or IPMI
  through WMI (`Microsoft_IPMI`). Which ones to support is open.
- The agent sends the controller as a second item in its snapshot, with a
  `manages` edge to the host by identity. Its ingest token's types must
  then include `management_controller`, so existing enrolments need their
  types widened (a token change, documented in the agent's README).
- A host where none of this works sends no controller item, and nothing
  is lost.
- Only on physical servers: a VM has no controller. The agent already
  knows whether it runs in a VM.

### R3b. Out-of-band, a Redfish collector (later)

A `cmd/collect-redfish` collector logs in to each controller over
Redfish (`/redfish/v1/Managers/…` for the controller,
`/redfish/v1/Systems/…` for the server's serial and UUID) with a
**read-only** account. It can report what the host cannot:

- the licence tier and the controller model
- servers with no OS or no agent (new, decommissioned or appliance
  hardware)
- the server's `serial` and `dmi_uuid`, so the `manages` edge is matched
  to the right server by identity (`server` already lists both keys
  first)

It finds controllers from the address records and sightings on prefixes
marked as management networks, or from a list in its configuration.
Unlike R3a, it needs credentials on every controller. Whoever runs it
must decide that on purpose.

**Not collected, by either:** health, sensors, fan or power state, or the
System Event Log. ngcdb is not a monitoring system. Those stay
in the NMS, which can read them over SNMP or Redfish itself.

## R4. What it makes possible, without code

- **Compliance policies** (`examples/policies/`):
  - every active physical server has a controller:
    `type: server`, require `rel.managed_by:exists`;
  - a controller's firmware is the approved one:
    `type: management_controller`, require
    `observed.firmware_version:eq:<version>`. Attribute filters compare
    strings as text, not as versions (only `pkg.` filters use
    `internal/pkgver`), so `ge` would put `7.10` before `7.9`. A
    minimum firmware version needs version comparison for attribute
    filters first, a small, separate feature.
- **Ansible:** a server's `ngcdb.relationships` hostvar holds its
  `managed_by` controller, with its name and id. Playbooks using the
  vendors' collections (`dellemc.openmanage`, `hpe.ilo`) get the
  controller's address from it with one `ngcdb.cmdb.cis` lookup, so the
  address lives only in ngcdb.
- **IPAM:** the controller's address is in a CI attribute with an IP
  format, so the management prefix's usage and free addresses count it,
  and the sweep's sightings of it are no longer unknown.
- **Impact for monitoring:** when the NMS raises a hardware alert it reads
  from the controller (a failed disk or PSU over SNMP), it should name
  the **server** (by name or serial), not the controller's address. The
  controller has no impact, so naming it would answer "nothing affected".
  `examples/zabbix` should say this once there is a template for it.

## Out of scope

- Remote console, power control, firmware updates or any other action on
  a controller. ngcdb records, it does not manage.
- Chassis managers (Dell CMC/OME-Modular, HPE OneView frames) and switch
  management ports. They follow the same pattern and can reuse the type
  later if needed.

## Done when

- [ ] `management_controller` type and the `manages` relationship type in
      `schema-packs/infra`, and `TestSchemaPacksValid` passes.
- [ ] ngcdb-agent on Linux reports the controller in-band (R3a), with
      tests on recorded `ipmitool` output (made-up addresses from the
      RFC 5737 ranges). The agent README covers the token's types.
- [ ] Example policies for coverage and firmware.
- [ ] `docs/modelling.md` mentions controllers as a detail CI of a server.
- [ ] Later: Windows in-band, and `collect-redfish` (R3b).
