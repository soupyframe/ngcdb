# SPDX-License-Identifier: AGPL-3.0-only
#
# ngcdb.cmdb.inventory: Ansible inventory from an ngcdb server.

from __future__ import annotations

DOCUMENTATION = r"""
name: inventory
short_description: Ansible inventory from the ngcdb CMDB
version_added: 0.1.0
description:
  - Reads hosts, groups and hostvars from an ngcdb server (C(GET /api/inventory)).
  - Hosts are the CIs of every type whose schema sets C(x-ngcdb-inventory), or of I(types).
  - Groups are C(type_<type>), C(tag_<tag>) and C(<attribute>_<value>) for each I(group_by) attribute.
  - Hostvars are the CI's config contexts merged broad to specific (global, environment, site, role,
    attribute, tag, instance), then its intended attributes, plus C(ngcdb) with the CI's id, type,
    status, tags, observed values and relationships. The goal is no C(host_vars) at all.
  - C(ngcdb.relationships) lists the CIs this host is linked to, by relationship name. Outgoing
    edges by relationship type (C(secured_by)), incoming ones by its inverse name (C(hosts)). Each
    entry has the other CI's C(id), C(type), C(name) and C(status), plus C(intended) and/or
    C(observed) holding the edge attributes of that kind of edge (for example C(port)).
  - Supports Ansible's inventory cache. With I(cache_fallback), a run whose API call fails
    (connection error, timeout, HTTP 5xx) uses the last good inventory in the cache, even if it
    has expired, and warns.
  - Uses a YAML configuration file whose name ends with C(ngcdb.yml) or C(ngcdb.yaml).
extends_documentation_fragment:
  - constructed
  - inventory_cache
options:
  plugin:
    description: Marks this file as a source for this plugin.
    required: true
    choices: [ngcdb.cmdb.inventory]
  url:
    description: Base URL of the ngcdb server, for example C(https://ngcdb.example.local).
    type: str
    required: true
    env:
      - name: NGCDB_URL
  token:
    description:
      - API token with the C(read) scope.
      - Prefer the environment variable to keeping the token in the file.
    type: str
    required: true
    env:
      - name: NGCDB_TOKEN
  validate_certs:
    description: Verify the server's TLS certificate.
    type: bool
    default: true
    env:
      - name: NGCDB_VALIDATE_CERTS
  ca_path:
    description: PEM file of CA certificates to verify the server with.
    type: path
    env:
      - name: NGCDB_CA_PATH
  timeout:
    description: HTTP timeout in seconds.
    type: int
    default: 30
  types:
    description: CI types to include. Empty means the types marked C(x-ngcdb-inventory) in their schema.
    type: list
    elements: str
    default: []
  statuses:
    description: CI statuses to include.
    type: list
    elements: str
    default: [active]
  group_by:
    description: Attributes that become groups named C(<attribute>_<value>).
    type: list
    elements: str
    default: [environment, role]
  include_observed:
    description: Include observed (discovered) values under C(ngcdb.observed).
    type: bool
    default: true
  include_relationships:
    description: Include the host's relationships under C(ngcdb.relationships).
    type: bool
    default: true
  template_vars:
    description:
      - Let Jinja templates in config contexts and intended attributes render, as they would in
        C(group_vars) files.
      - The C(ngcdb) variable (which carries discovered data) is never templated.
    type: bool
    default: true
  reserved_var_prefix:
    description:
      - Ansible reserves some names (play keywords such as C(environment), C(name), C(port),
        C(tags), C(timeout)). A host variable with one of these names is shadowed and Ansible warns.
      - A top-level variable with a reserved name is renamed with this prefix, so the
        C(environment) attribute becomes C(ngcdb_environment). Group names are not affected
        (C(environment_prod)).
      - Set to an empty string to keep the names unchanged.
    type: str
    default: ngcdb_
  cache_fallback:
    description:
      - When the API call fails (connection error, timeout or HTTP 5xx) and I(cache) is on, use the
        last inventory in the cache even if it has expired, with a warning.
      - Authentication and other client errors (HTTP 4xx) always fail.
    type: bool
    default: true
"""

EXAMPLES = r"""
# inventory.ngcdb.yml; the token comes from NGCDB_TOKEN.
plugin: ngcdb.cmdb.inventory
url: https://ngcdb.example.local
cache: true
cache_plugin: ansible.builtin.jsonfile
cache_connection: ~/.cache/ngcdb-inventory
cache_timeout: 300
compose:
  ansible_host: (ip_addresses | default(ngcdb.observed.ip_addresses | default([]), true) | first) | default(fqdn | default(ngcdb.observed.fqdn | default(inventory_hostname), true), true)
keyed_groups:
  - key: ngcdb.status
    prefix: status
"""

import json
import socket
from urllib.error import HTTPError, URLError
from urllib.parse import urlencode

from ansible.errors import AnsibleError, AnsibleParserError
from ansible.module_utils.common.text.converters import to_native, to_text
from ansible.module_utils.urls import open_url
from ansible.plugins.inventory import BaseInventoryPlugin, Cacheable, Constructable

try:  # ansible-core >= 2.19: strings from plugins are untrusted unless marked
    from ansible.template import trust_as_template
except ImportError:  # older ansible-core: strings template by default
    trust_as_template = None

try:
    from ansible.vars.reserved import is_reserved_name
except ImportError:  # pragma: no cover

    def is_reserved_name(name):
        return False


try:
    from ansible.utils.unsafe_proxy import wrap_var
except ImportError:  # pragma: no cover
    wrap_var = None

RESERVED_VAR = "ngcdb"


class Unavailable(Exception):
    """The server could not be reached or failed (eligible for cache fallback)."""


class InventoryModule(BaseInventoryPlugin, Constructable, Cacheable):
    NAME = "ngcdb.cmdb.inventory"

    def verify_file(self, path):
        return super().verify_file(path) and path.endswith(("ngcdb.yml", "ngcdb.yaml"))

    def parse(self, inventory, loader, path, cache=True):
        super().parse(inventory, loader, path, cache)
        self._read_config_data(path)

        cache_key = self.get_cache_key(path)
        caching = bool(self.get_option("cache"))
        data = None
        if caching and cache:
            try:
                data = self._cache[cache_key]
            except KeyError:
                data = None
        if data is None:
            try:
                data = self._fetch()
            except Unavailable as e:
                data = self._stale_cache(cache_key) if caching and self.get_option("cache_fallback") else None
                if data is None:
                    raise AnsibleParserError("ngcdb: %s" % to_native(e))
                self.display.warning("ngcdb: %s; using the last good inventory from the cache" % to_native(e))
            else:
                if caching:
                    self._cache[cache_key] = data
        self._populate(data)

    def _url(self):
        params = [("type", t) for t in self.get_option("types") or []]
        params += [("status", s) for s in self.get_option("statuses") or []]
        params.append(("group_by", ",".join(self.get_option("group_by") or [])))
        if not self.get_option("include_observed"):
            params.append(("observed", "false"))
        if not self.get_option("include_relationships"):
            params.append(("relationships", "false"))
        return "%s/api/v1/inventory?%s" % (self.get_option("url").rstrip("/"), urlencode(params))

    def _fetch(self):
        url = self._url()
        token = self.get_option("token")
        if not token:
            raise AnsibleParserError("ngcdb: no token; set the token option or NGCDB_TOKEN")
        try:
            resp = open_url(
                url,
                method="GET",
                headers={"Authorization": "Bearer %s" % token, "Accept": "application/json"},
                validate_certs=self.get_option("validate_certs"),
                ca_path=self.get_option("ca_path"),
                timeout=self.get_option("timeout"),
                http_agent="ngcdb.cmdb.inventory",
            )
            body = resp.read()
        except HTTPError as e:
            detail = _error_message(e)
            if e.code >= 500:
                raise Unavailable("%s: HTTP %d%s" % (url, e.code, detail))
            raise AnsibleParserError("ngcdb: %s: HTTP %d%s" % (url, e.code, detail))
        except (URLError, socket.timeout, OSError) as e:
            raise Unavailable("%s: %s" % (url, to_native(e)))
        try:
            data = json.loads(to_text(body, errors="surrogate_or_strict"))
        except ValueError as e:
            raise Unavailable("%s: response is not JSON: %s" % (url, to_native(e)))
        if not isinstance(data, dict) or not isinstance(data.get("_meta", {}).get("hostvars"), dict):
            raise Unavailable("%s: response is not an inventory (no _meta.hostvars)" % url)
        return data

    def _stale_cache(self, cache_key):
        """Read cache_key from the cache plugin, ignoring expiry."""
        plugin = getattr(self._cache, "_plugin", None)
        if plugin is None:
            return None
        has_timeout = hasattr(plugin, "_timeout")
        saved = getattr(plugin, "_timeout", None)
        try:
            if has_timeout:
                plugin._timeout = 0  # file-based cache plugins: 0 means never expires
            return plugin.get(cache_key)
        except (KeyError, AnsibleError, OSError, ValueError):
            return None
        finally:
            if has_timeout:
                plugin._timeout = saved

    def _populate(self, data):
        meta = data.get("_meta", {})
        for w in meta.get("warnings") or []:
            self.display.warning("ngcdb: %s" % to_native(w))

        for name, group in data.items():
            if name == "_meta" or not isinstance(group, dict):
                continue
            self.inventory.add_group(name)
            for host in group.get("hosts") or []:
                self.inventory.add_host(host, group=name)
            for child in group.get("children") or []:
                if child != name:
                    self.inventory.add_group(child)
                    self.inventory.add_child(name, child)

        strict = self.get_option("strict")
        template = self.get_option("template_vars")
        prefix = self.get_option("reserved_var_prefix") or ""
        for host, hostvars in meta.get("hostvars", {}).items():
            self.inventory.add_host(host)
            for key, value in hostvars.items():
                name = prefix + key if prefix and is_reserved_name(key) else key
                self.inventory.set_variable(host, name, _mark(key, value, template))
            hv = self.inventory.get_host(host).get_vars()
            self._set_composite_vars(self.get_option("compose"), hv, host, strict=strict)
            self._add_host_to_composed_groups(self.get_option("groups"), hv, host, strict=strict)
            self._add_host_to_keyed_groups(self.get_option("keyed_groups"), hv, host, strict=strict)


def _mark(key, value, template):
    """Trust a value for templating, or mark it unsafe so it never templates."""
    if key == RESERVED_VAR or not template:
        if trust_as_template is None and wrap_var is not None:
            return wrap_var(value)
        return value  # untrusted by default on ansible-core >= 2.19
    if trust_as_template is None:
        return value
    return _trust(value)


def _trust(value):
    if isinstance(value, str):
        return trust_as_template(value)
    if isinstance(value, dict):
        return {k: _trust(v) for k, v in value.items()}
    if isinstance(value, list):
        return [_trust(v) for v in value]
    return value


def _error_message(e):
    try:
        body = json.loads(to_text(e.read()))
        msg = body.get("error", "")
        details = body.get("details") or []
        if details:
            msg = "%s: %s" % (msg, "; ".join(details))
        return ": %s" % msg if msg else ""
    except Exception:
        return ""
