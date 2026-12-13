# SPDX-License-Identifier: AGPL-3.0-only

import io
import json
import os
import sys
import time
from urllib.error import HTTPError, URLError
from urllib.parse import parse_qs, urlsplit

import pytest
import yaml
from ansible.errors import AnsibleParserError
from ansible.inventory.data import InventoryData
from ansible.parsing.dataloader import DataLoader
from ansible.plugins.loader import inventory_loader

TOKEN = "ngcdb_test_token_not_secret"

INVENTORY = {
    "_meta": {
        "hostvars": {
            "app01": {
                "environment": "prod",
                "role": "web",
                "fqdn": "app01.example.local",
                "ntp": {"servers": ["ntp-prod.example.local"]},
                "greeting": "{{ 'hello' | upper }}",
                "ngcdb": {
                    "id": "0b6c1f7e-1d2a-4c55-9a3e-6f1f0f7a2b10",
                    "type": "vm",
                    "status": "active",
                    "tags": ["pci"],
                    "observed": {"ip_addresses": ["192.0.2.10"], "note": "{{ 7 * 6 }}"},
                    "relationships": {
                        "secured_by": [{"id": "1d0c6a4e-2b7f-4f3a-9c55-0a1b2c3d4e5f", "type": "certificate",
                                        "name": "www.example.com", "status": "active", "intended": {"port": 443}}],
                    },
                },
            },
            "hv-01": {"environment": "dev", "ngcdb": {"id": "x", "type": "server", "status": "active", "tags": []}},
        },
        "warnings": ['host "app01": another CI already uses this name; skipped the server CI'],
    },
    "all": {"children": ["environment_dev", "environment_prod", "role_web", "tag_pci", "type_server", "type_vm"]},
    "type_vm": {"hosts": ["app01"]},
    "type_server": {"hosts": ["hv-01"]},
    "environment_prod": {"hosts": ["app01"]},
    "environment_dev": {"hosts": ["hv-01"]},
    "role_web": {"hosts": ["app01"]},
    "tag_pci": {"hosts": ["app01"]},
}


class FakeAPI:
    """Stands in for open_url: returns INVENTORY or raises a queued error."""

    def __init__(self):
        self.calls = []
        self.error = None
        self.payload = INVENTORY

    def __call__(self, url, **kwargs):
        self.calls.append((url, kwargs))
        if self.error is not None:
            raise self.error
        return io.BytesIO(json.dumps(self.payload).encode())


def http_error(code, body=b'{"error": "boom"}'):
    return HTTPError("https://ngcdb.example.local/api/v1/inventory", code, "err", {}, io.BytesIO(body))


@pytest.fixture
def api(monkeypatch):
    fake = FakeAPI()
    plugin = inventory_loader.get("ngcdb.cmdb.inventory")
    monkeypatch.setattr(sys.modules[type(plugin).__module__], "open_url", fake)
    monkeypatch.setenv("NGCDB_TOKEN", TOKEN)
    return fake


@pytest.fixture
def warnings(monkeypatch):
    got = []
    plugin = inventory_loader.get("ngcdb.cmdb.inventory")
    monkeypatch.setattr(type(plugin.display), "warning", lambda self, msg, *a, **k: got.append(msg))
    return got


def parse(tmp_path, use_cache=True, **options):
    config = {"plugin": "ngcdb.cmdb.inventory", "url": "https://ngcdb.example.local/"}
    config.update(options)
    path = tmp_path / "inventory.ngcdb.yml"
    path.write_text(yaml.safe_dump(config))
    plugin = inventory_loader.get("ngcdb.cmdb.inventory")
    assert plugin.verify_file(str(path))
    inventory = InventoryData()
    plugin.parse(inventory, DataLoader(), str(path), cache=use_cache)
    try:  # as InventoryManager does: no cache plugin is loaded when caching is off
        plugin.update_cache_if_changed()
    except AttributeError:
        pass
    return inventory


def cached(tmp_path, **options):
    opts = {
        "cache": True,
        "cache_plugin": "ansible.builtin.jsonfile",
        "cache_connection": str(tmp_path / "cache"),
        "cache_timeout": 3600,
    }
    opts.update(options)
    return opts


def test_verify_file(tmp_path):
    plugin = inventory_loader.get("ngcdb.cmdb.inventory")
    for name, ok in [("inventory.ngcdb.yml", True), ("ngcdb.yaml", True), ("hosts.yml", False)]:
        p = tmp_path / name
        p.write_text("plugin: ngcdb.cmdb.inventory\n")
        assert plugin.verify_file(str(p)) is ok, name


def test_hosts_groups_and_vars(tmp_path, api, warnings):
    inv = parse(tmp_path)

    assert set(inv.hosts) == {"app01", "hv-01"}
    assert sorted(h.name for h in inv.groups["type_vm"].get_hosts()) == ["app01"]
    assert sorted(h.name for h in inv.groups["environment_dev"].get_hosts()) == ["hv-01"]
    assert sorted(h.name for h in inv.groups["tag_pci"].get_hosts()) == ["app01"]
    assert "role_web" in [g.name for g in inv.groups["all"].child_groups]

    v = inv.get_host("app01").get_vars()
    assert v["fqdn"] == "app01.example.local"
    assert v["ntp"] == {"servers": ["ntp-prod.example.local"]}
    assert v["ngcdb"]["observed"]["ip_addresses"] == ["192.0.2.10"]
    assert [(c["name"], c["intended"]["port"]) for c in v["ngcdb"]["relationships"]["secured_by"]] == [("www.example.com", 443)]
    assert any("already uses this name" in w for w in warnings)

    (url, kwargs), = api.calls
    parts = urlsplit(url)
    assert parts.scheme + "://" + parts.netloc + parts.path == "https://ngcdb.example.local/api/v1/inventory"
    assert parse_qs(parts.query) == {"status": ["active"], "group_by": ["environment,role"]}
    assert kwargs["headers"]["Authorization"] == "Bearer " + TOKEN
    assert kwargs["validate_certs"] is True
    assert kwargs["timeout"] == 30


def test_options_reach_the_request(tmp_path, api):
    parse(
        tmp_path,
        token="ngcdb_from_file",
        validate_certs=False,
        timeout=5,
        types=["vm", "lxc"],
        statuses=["active", "planned"],
        group_by=["site"],
        include_observed=False,
        include_relationships=False,
    )
    (url, kwargs), = api.calls
    assert parse_qs(urlsplit(url).query) == {
        "type": ["vm", "lxc"],
        "status": ["active", "planned"],
        "group_by": ["site"],
        "observed": ["false"],
        "relationships": ["false"],
    }
    assert kwargs["headers"]["Authorization"] == "Bearer ngcdb_from_file"
    assert kwargs["validate_certs"] is False
    assert kwargs["timeout"] == 5


def test_url_and_validate_certs_from_env(tmp_path, api, monkeypatch):
    monkeypatch.setenv("NGCDB_URL", "https://other.example.local")
    monkeypatch.setenv("NGCDB_VALIDATE_CERTS", "false")
    path = tmp_path / "inventory.ngcdb.yml"
    path.write_text("plugin: ngcdb.cmdb.inventory\n")
    plugin = inventory_loader.get("ngcdb.cmdb.inventory")
    plugin.parse(InventoryData(), DataLoader(), str(path))
    (url, kwargs), = api.calls
    assert url.startswith("https://other.example.local/api/v1/inventory?")
    assert kwargs["validate_certs"] is False


def test_reserved_names_are_prefixed(tmp_path, api):
    """environment is an Ansible play keyword: as a hostvar it would be shadowed."""
    inv = parse(tmp_path, compose={"env": "ngcdb_environment"})
    v = inv.get_host("app01").get_vars()
    assert "environment" not in v
    assert v["ngcdb_environment"] == "prod"
    assert v["env"] == "prod"
    assert v["role"] == "web", "names that are not reserved are unchanged"
    assert [h.name for h in inv.groups["environment_prod"].get_hosts()] == ["app01"]

    v = parse(tmp_path, reserved_var_prefix="").get_host("app01").get_vars()
    assert v["environment"] == "prod"


def test_constructed_options(tmp_path, api):
    inv = parse(
        tmp_path,
        compose={"ansible_host": "fqdn | default(inventory_hostname)"},
        keyed_groups=[{"key": "ngcdb.type", "prefix": "kind"}],
        groups={"web_prod": "ngcdb_environment == 'prod' and role == 'web'"},
    )
    assert inv.get_host("app01").get_vars()["ansible_host"] == "app01.example.local"
    assert inv.get_host("hv-01").get_vars()["ansible_host"] == "hv-01"
    assert [h.name for h in inv.groups["kind_server"].get_hosts()] == ["hv-01"]
    assert [h.name for h in inv.groups["web_prod"].get_hosts()] == ["app01"]


def test_ansible_host_prefers_ip(tmp_path, api):
    expr = ("(ip_addresses | default(ngcdb.observed.ip_addresses | default([]), true) | first)"
            " | default(fqdn | default(ngcdb.observed.fqdn | default(inventory_hostname), true), true)")
    inv = parse(tmp_path, compose={"ansible_host": expr})
    assert inv.get_host("app01").get_vars()["ansible_host"] == "192.0.2.10"
    assert inv.get_host("hv-01").get_vars()["ansible_host"] == "hv-01", "no address, no FQDN: the name"

    # A Proxmox node: no address, an FQDN observed only (not a top-level var).
    node = dict(INVENTORY["_meta"]["hostvars"]["hv-01"])
    node["ngcdb"] = dict(node["ngcdb"], observed={"fqdn": "hv-01.example.local"})
    api.payload = dict(INVENTORY, _meta=dict(INVENTORY["_meta"], hostvars=dict(INVENTORY["_meta"]["hostvars"], **{"hv-01": node})))
    inv = parse(tmp_path, compose={"ansible_host": expr})
    assert inv.get_host("hv-01").get_vars()["ansible_host"] == "hv-01.example.local"


def test_templating(tmp_path, api):
    """Context values template like group_vars; the ngcdb var never does."""
    from ansible.template import Templar

    inv = parse(tmp_path)
    v = inv.get_host("app01").get_vars()
    templar = Templar(loader=DataLoader(), variables=v)
    assert templar.template(v["greeting"]) == "HELLO"
    assert templar.template(v["ngcdb"]["observed"]["note"]) == "{{ 7 * 6 }}"

    inv = parse(tmp_path, template_vars=False)
    v = inv.get_host("app01").get_vars()
    assert Templar(loader=DataLoader(), variables=v).template(v["greeting"]) == "{{ 'hello' | upper }}"


def test_cache_hit_skips_the_api(tmp_path, api):
    parse(tmp_path, **cached(tmp_path))
    assert len(api.calls) == 1
    api.error = URLError("connection refused")
    inv = parse(tmp_path, **cached(tmp_path))
    assert len(api.calls) == 1, "a fresh cache entry is used without calling the API"
    assert "app01" in inv.hosts

    # cache=False (as with --flush-cache) refetches and refreshes the cache.
    api.error = None
    api.payload = dict(INVENTORY, type_vm={"hosts": ["app01", "app02"]})
    inv = parse(tmp_path, use_cache=False, **cached(tmp_path))
    assert len(api.calls) == 2
    assert "app02" in inv.hosts


def expire(cache_dir):
    old = time.time() - 7200
    for f in os.listdir(cache_dir):
        os.utime(os.path.join(cache_dir, f), (old, old))


@pytest.mark.parametrize(
    "error",
    [URLError("connection refused"), http_error(503), TimeoutError("timed out")],
    ids=["refused", "http-503", "timeout"],
)
def test_api_down_uses_last_good_inventory(tmp_path, api, warnings, error):
    parse(tmp_path, **cached(tmp_path, cache_timeout=60))
    expire(tmp_path / "cache")

    api.error = error
    inv = parse(tmp_path, **cached(tmp_path, cache_timeout=60))
    assert len(api.calls) == 2, "an expired entry means the API is tried first"
    assert set(inv.hosts) == {"app01", "hv-01"}
    assert inv.get_host("app01").get_vars()["fqdn"] == "app01.example.local"
    assert any("last good inventory" in w for w in warnings)


def test_api_down_without_fallback_fails(tmp_path, api):
    parse(tmp_path, **cached(tmp_path, cache_timeout=60))
    expire(tmp_path / "cache")
    api.error = URLError("connection refused")
    with pytest.raises(AnsibleParserError, match="connection refused"):
        parse(tmp_path, **cached(tmp_path, cache_timeout=60, cache_fallback=False))


def test_api_down_with_empty_cache_fails(tmp_path, api):
    api.error = URLError("connection refused")
    with pytest.raises(AnsibleParserError, match="connection refused"):
        parse(tmp_path, **cached(tmp_path))
    with pytest.raises(AnsibleParserError, match="connection refused"):
        parse(tmp_path)


def test_client_errors_never_fall_back(tmp_path, api):
    parse(tmp_path, **cached(tmp_path, cache_timeout=60))
    expire(tmp_path / "cache")
    api.error = http_error(401, b'{"error": "invalid token"}')
    with pytest.raises(AnsibleParserError, match="HTTP 401: invalid token"):
        parse(tmp_path, **cached(tmp_path, cache_timeout=60))


def test_not_an_inventory(tmp_path, api):
    api.payload = {"error": "nope"}
    with pytest.raises(AnsibleParserError, match="not an inventory"):
        parse(tmp_path)


def test_missing_token(tmp_path, api, monkeypatch):
    monkeypatch.delenv("NGCDB_TOKEN")
    with pytest.raises(Exception, match="token"):
        parse(tmp_path)
