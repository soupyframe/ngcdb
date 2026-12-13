# SPDX-License-Identifier: AGPL-3.0-only
#
# ngcdb.cmdb.ingest_item and ngcdb.cmdb.ingest_packages: turn a host's
# Ansible facts into an ngcdb ingest item (ingest/README.md in the ngcdb
# repository). The ngcdb.cmdb.facts role uses them; they are filters so the
# mapping is plain Python, tested without running a play.

from __future__ import annotations

import re

# ingest_item(hostvars[host], packages=false):
#   - the type is vm for a KVM/QEMU guest, server otherwise (ngcdb_facts_type
#     on a host overrides it);
#   - identity is the SMBIOS/DMI UUID, the serial (servers) and the FQDN,
#     whichever look real; the inventory name only if none does;
#   - with packages=true the item carries identity and packages only (for
#     package batches), and no packages key at all if package_facts didn't
#     run, so a host without them keeps its list.

UUID_RE = re.compile(r"^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$")
FQDN_RE = re.compile(r"^[A-Za-z0-9.-]+$")

# Placeholder values firmware puts where a serial or UUID should be.
JUNK = {
    "", "na", "n/a", "none", "null", "unknown", "not specified", "not available", "default string",
    "to be filled by o.e.m.", "system serial number", "0123456789", "00000000-0000-0000-0000-000000000000",
    "03000200-0400-0500-0006-000700080009", "ffffffff-ffff-ffff-ffff-ffffffffffff",
}

VM_TYPES = {"kvm", "qemu", "RHEV", "openstack"}

MAX_FIELD = 512  # the server's limit per package field


def _real(value):
    """value as a stripped string, or None if it is a firmware placeholder."""
    if value is None:
        return None
    s = str(value).strip()
    return None if s.lower() in JUNK else s


def _facts(hostvars):
    facts = hostvars.get("ansible_facts") or {}
    return facts if facts else {k[len("ansible_"):]: v for k, v in hostvars.items() if k.startswith("ansible_")}


def _host_type(hostvars, facts):
    override = hostvars.get("ngcdb_facts_type")
    if override:
        return str(override)
    if facts.get("virtualization_role") == "guest" and facts.get("virtualization_type") in VM_TYPES:
        return "vm"
    return "server"


def _identity(ci_type, hostvars, facts):
    identity = {}
    uuid = _real(facts.get("product_uuid"))
    if uuid and UUID_RE.match(uuid.lower()):
        identity["smbios_uuid" if ci_type == "vm" else "dmi_uuid"] = uuid.lower()
    if ci_type != "vm":
        serial = _real(facts.get("product_serial"))
        if serial:
            identity["serial"] = serial
    fqdn = _real(facts.get("fqdn"))
    if fqdn and "." in fqdn and FQDN_RE.match(fqdn) and not fqdn.startswith("localhost"):
        identity["fqdn"] = fqdn.lower()
    if not identity:
        identity["name"] = str(hostvars.get("inventory_hostname"))
    return identity


def _int(value):
    try:
        n = int(value)
    except (TypeError, ValueError):
        return None
    return n if n > 0 else None


def _observed(ci_type, facts):
    obs = {}
    dist, ver = _real(facts.get("distribution")), _real(facts.get("distribution_version"))
    if dist:
        obs["os"] = f"{dist} {ver}" if ver else dist
    mem = _int(facts.get("memtotal_mb"))
    if mem:
        obs["memory_mb"] = mem
    if ci_type == "vm":
        vcpus = _int(facts.get("processor_vcpus"))
        if vcpus:
            obs["vcpus"] = vcpus
        ips = [ip for ip in list(facts.get("all_ipv4_addresses") or []) + list(facts.get("all_ipv6_addresses") or [])
               if not ip.lower().startswith("fe80:")]
        if ips:
            obs["ip_addresses"] = sorted(set(ips))
        return obs
    kernel = _real(facts.get("kernel"))
    if kernel:
        obs["kernel_version"] = kernel
    proc = facts.get("processor") or []
    # ["0", "GenuineIntel", "Example CPU", "1", "GenuineIntel", ...]: the model follows the vendor.
    if len(proc) >= 3 and _real(proc[2]):
        obs["cpu_model"] = str(proc[2]).strip()
    sockets, cores = _int(facts.get("processor_count")), _int(facts.get("processor_cores"))
    if sockets:
        obs["cpu_sockets"] = sockets
        if cores:
            obs["cpu_cores"] = sockets * cores
    threads = _int(facts.get("processor_vcpus"))
    if threads:
        obs["cpu_threads"] = threads
    for key, fact in (("vendor", "system_vendor"), ("model", "product_name")):
        v = _real(facts.get(fact))
        if v:
            obs[key] = v
    return obs


def ingest_packages(packages):
    """package_facts' packages ({name: [entry, ...]}) as ingest packages.

    rpm entries become epoch:version-release (no epoch when it is 0 or
    missing); apt entries already carry the full version. Entries without a
    version are skipped.
    """
    out = []
    for name, entries in sorted((packages or {}).items()):
        for e in entries or []:
            version = _real(e.get("version"))
            if not version:
                continue
            release = _real(e.get("release"))
            epoch = e.get("epoch")
            if release:
                version = f"{version}-{release}"
            if epoch not in (None, "", 0, "0", "(none)") and ":" not in version:
                version = f"{epoch}:{version}"
            pkg = {"name": str(e.get("name") or name), "version": version}
            arch = _real(e.get("arch"))
            if arch:
                pkg["arch"] = arch
            repo = _real(e.get("origin") or e.get("repo"))
            if repo:
                pkg["repo"] = repo
            if all(len(v) <= MAX_FIELD for v in pkg.values()):
                out.append(pkg)
    return out


def ingest_item(hostvars, packages=False):
    """An ingest item for one host, from hostvars[host]."""
    facts = _facts(hostvars)
    ci_type = _host_type(hostvars, facts)
    item = {
        "type": ci_type,
        "name": str(hostvars.get("inventory_hostname")),
        "identity": _identity(ci_type, hostvars, facts),
    }
    if packages:
        if "packages" in facts:
            item["packages"] = ingest_packages(facts["packages"])
    else:
        item["observed"] = _observed(ci_type, facts)
    return item


class FilterModule:
    def filters(self):
        return {"ingest_item": ingest_item, "ingest_packages": ingest_packages}
