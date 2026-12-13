# SPDX-License-Identifier: AGPL-3.0-only

from ansible.plugins.loader import filter_loader

from ansible_collections.ngcdb.cmdb.plugins.filter import ingest

VM_FACTS = {
    "virtualization_role": "guest",
    "virtualization_type": "kvm",
    "product_uuid": "6F1A2B3C-0000-4000-8000-000000000101",
    "product_serial": "NA",
    "fqdn": "App01.example.local",
    "distribution": "Rocky",
    "distribution_version": "9.4",
    "memtotal_mb": 3906,
    "processor_vcpus": 4,
    "all_ipv4_addresses": ["192.0.2.11"],
    "all_ipv6_addresses": ["fe80::1", "2001:db8::11"],
    "packages": {
        "openssl": [{"name": "openssl", "version": "3.0.7", "release": "27.el9", "epoch": 1,
                     "arch": "x86_64", "source": "rpm"}],
        "bash": [{"name": "bash", "version": "5.1.8", "release": "9.el9", "epoch": None,
                  "arch": "x86_64", "source": "rpm"}],
    },
}

SERVER_FACTS = {
    "virtualization_role": "host",
    "virtualization_type": "kvm",
    "product_uuid": "4c4c4544-0000-4000-8000-000000000001",
    "product_serial": "SN-EXAMPLE-0001",
    "fqdn": "hv-01.example.local",
    "distribution": "Debian",
    "distribution_version": "12",
    "kernel": "6.8.12-4-pve",
    "memtotal_mb": 257000,
    "processor": ["0", "GenuineIntel", "Example CPU 9000 @ 2.40GHz", "1", "GenuineIntel", "Example CPU 9000 @ 2.40GHz"],
    "processor_count": 2,
    "processor_cores": 16,
    "processor_vcpus": 64,
    "system_vendor": "Example Corp",
    "product_name": "EX-2000",
}


def filters():
    return ingest.FilterModule().filters()


def test_filters_load_by_name():
    # Playbooks call them as ngcdb.cmdb.ingest_item / ngcdb.cmdb.ingest_packages.
    for name in ("ingest_item", "ingest_packages"):
        assert filter_loader.get("ngcdb.cmdb." + name) is not None, name


def test_vm_item():
    item = filters()["ingest_item"]({"inventory_hostname": "app01", "ansible_facts": VM_FACTS})
    assert item == {
        "type": "vm",
        "name": "app01",
        "identity": {"smbios_uuid": "6f1a2b3c-0000-4000-8000-000000000101", "fqdn": "app01.example.local"},
        "observed": {
            "os": "Rocky 9.4",
            "memory_mb": 3906,
            "vcpus": 4,
            "ip_addresses": ["192.0.2.11", "2001:db8::11"],
        },
    }


def test_server_item():
    item = filters()["ingest_item"]({"inventory_hostname": "hv-01", "ansible_facts": SERVER_FACTS})
    assert item["type"] == "server"
    assert item["identity"] == {
        "dmi_uuid": "4c4c4544-0000-4000-8000-000000000001",
        "serial": "SN-EXAMPLE-0001",
        "fqdn": "hv-01.example.local",
    }
    assert item["observed"] == {
        "os": "Debian 12",
        "memory_mb": 257000,
        "kernel_version": "6.8.12-4-pve",
        "cpu_model": "Example CPU 9000 @ 2.40GHz",
        "cpu_sockets": 2,
        "cpu_cores": 32,
        "cpu_threads": 64,
        "vendor": "Example Corp",
        "model": "EX-2000",
    }


def test_placeholders_fall_back_to_name():
    facts = {"product_uuid": "03000200-0400-0500-0006-000700080009", "product_serial": "To Be Filled By O.E.M.",
             "fqdn": "localhost.localdomain"}
    item = filters()["ingest_item"]({"inventory_hostname": "box1", "ansible_facts": facts})
    assert item["identity"] == {"name": "box1"}
    assert item["observed"] == {}


def test_type_override_and_injected_facts():
    # Facts injected as ansible_* variables (no ansible_facts dict) work too.
    hv = {"inventory_hostname": "app01", "ngcdb_facts_type": "server",
          "ansible_fqdn": "app01.example.local", "ansible_virtualization_role": "guest",
          "ansible_virtualization_type": "kvm"}
    item = filters()["ingest_item"](hv)
    assert item["type"] == "server"
    assert item["identity"] == {"fqdn": "app01.example.local"}


def test_packages_item():
    hv = {"inventory_hostname": "app01", "ansible_facts": VM_FACTS}
    item = filters()["ingest_item"](hv, packages=True)
    assert "observed" not in item
    assert item["packages"] == [
        {"name": "bash", "version": "5.1.8-9.el9", "arch": "x86_64"},
        {"name": "openssl", "version": "1:3.0.7-27.el9", "arch": "x86_64"},
    ]
    # Without package_facts the item has no packages key, so the host's list is left alone.
    facts = {k: v for k, v in VM_FACTS.items() if k != "packages"}
    item = filters()["ingest_item"]({"inventory_hostname": "app01", "ansible_facts": facts}, packages=True)
    assert "packages" not in item


def test_apt_packages():
    pkgs = filters()["ingest_packages"]({
        "openssl": [{"name": "openssl", "version": "3.0.2-0ubuntu1.15", "arch": "amd64",
                     "category": "utils", "origin": "Ubuntu", "source": "apt"}],
        "libc6": [{"name": "libc6", "version": "2.35-0ubuntu3.8", "arch": "amd64", "source": "apt"},
                  {"name": "libc6", "version": "2.35-0ubuntu3.8", "arch": "i386", "source": "apt"}],
        "epoched": [{"name": "epoched", "version": "1:2.0-1", "epoch": 1, "source": "apt"}],
        "broken": [{"name": "broken", "source": "apt"}],
    })
    assert pkgs == [
        {"name": "epoched", "version": "1:2.0-1"},
        {"name": "libc6", "version": "2.35-0ubuntu3.8", "arch": "amd64"},
        {"name": "libc6", "version": "2.35-0ubuntu3.8", "arch": "i386"},
        {"name": "openssl", "version": "3.0.2-0ubuntu1.15", "arch": "amd64", "repo": "Ubuntu"},
    ]
