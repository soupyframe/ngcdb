# SPDX-License-Identifier: AGPL-3.0-only
#
# ngcdb.cmdb.packages: which CIs have a package, from an ngcdb server.

from __future__ import annotations

DOCUMENTATION = r"""
name: packages
short_description: Query the package inventory of the ngcdb CMDB
version_added: 0.4.0
description:
  - Returns package installs read from C(GET /api/packages), the inventory that collectors
    such as the C(ngcdb.cmdb.facts) role send, for example every host with C(openssl) older
    than C(3.0.15).
  - Each install is a dict with C(ci) (the C(id), C(type), C(name) and C(status) of the CI it is
    on), C(name), C(version), C(arch), C(repo), C(source) (the collector that reported it) and
    C(first_seen). A package that two sources report on the same CI is returned once per source.
  - With I(ci), returns that one CI's packages instead (C(GET /api/cis/{id}/packages)), filtered by
    the terms and version options; C(ci) is then the CI's id only.
  - Versions compare the way rpm and dpkg do (epoch, numeric and alphabetic segments, C(~)
    before anything).
  - A result larger than I(limit) fails rather than return part of the list, so a check for
    vulnerable versions never misses hosts silently.
  - Use C(query()) (or C(lookup(..., wantlist=true))) so the result is always a list.
options:
  _terms:
    description:
      - Package names, exact (or name prefixes with I(prefix)). Several are returned in term
        order.
      - Required unless I(ci) is set; with I(ci), no terms returns every package on the CI.
    type: list
    elements: str
    required: false
  url:
    description: Base URL of the ngcdb server, for example C(https://ngcdb.example.local).
    type: str
    required: true
    env:
      - name: NGCDB_URL
    vars:
      - name: ngcdb_url
  token:
    description: API token with the C(read) scope.
    type: str
    required: true
    env:
      - name: NGCDB_TOKEN
    vars:
      - name: ngcdb_token
  validate_certs:
    description: Verify the server's TLS certificate.
    type: bool
    default: true
    env:
      - name: NGCDB_VALIDATE_CERTS
    vars:
      - name: ngcdb_validate_certs
  ca_path:
    description: PEM file of CA certificates to verify the server with.
    type: path
    env:
      - name: NGCDB_CA_PATH
    vars:
      - name: ngcdb_ca_path
  timeout:
    description: HTTP timeout in seconds, per request.
    type: int
    default: 30
  prefix:
    description: Treat the terms as name prefixes (C(python3-) matches C(python3-requests)).
    type: bool
    default: false
  version:
    description: Only this exact version string.
    type: str
  version_lt:
    description: Only versions lower than this one.
    type: str
  version_le:
    description: Only versions lower than or equal to this one.
    type: str
  version_gt:
    description: Only versions higher than this one.
    type: str
  version_ge:
    description: Only versions higher than or equal to this one.
    type: str
  type:
    description: Only CIs of this type, for example C(vm). Ignored with I(ci).
    type: str
  status:
    description:
      - Only CIs with these statuses. Empty returns every status but C(retired). Ignored with
        I(ci).
    type: list
    elements: str
    default: []
  ci:
    description: The UUID of one CI (an inventory host's C(ngcdb.id)) whose packages to return.
    type: str
  limit:
    description:
      - The most installs one term may return; more fails the lookup. The server allows up to
        100000.
    type: int
    default: 10000
"""

EXAMPLES = r"""
- name: Hosts with an openssl older than 3.0.15
  ansible.builtin.debug:
    msg: "{{ item.ci.name }}: {{ item.name }} {{ item.version }}"
  loop: "{{ query('ngcdb.cmdb.packages', 'openssl', 'openssl-libs', version_lt='3.0.15') }}"

- name: The same as a list of host names, to limit a later play
  ansible.builtin.set_fact:
    to_patch: >-
      {{ query('ngcdb.cmdb.packages', 'openssl', version_lt='3.0.15', type='vm')
         | map(attribute='ci.name') | unique | sort }}

- name: Every python3 package on the current host, as ngcdb last saw it
  ansible.builtin.set_fact:
    py: "{{ query('ngcdb.cmdb.packages', 'python3-', prefix=true, ci=ngcdb.id) }}"
"""

RETURN = r"""
_list:
  description: The matching installs, by term, then package name, version and CI name.
  type: list
  elements: dict
  contains:
    ci:
      description: The CI the package is on (C(id), C(type), C(name), C(status); C(id) only with I(ci)).
      type: dict
    name:
      description: The package name.
      type: str
    version:
      description: The version as the package manager reports it, with the epoch and release.
      type: str
    arch:
      description: The architecture, or an empty string.
      type: str
    repo:
      description: The repository it came from, or an empty string.
      type: str
    source:
      description: The ngcdb source that reported it, for example C(ansible-facts).
      type: str
    first_seen:
      description: When that source first reported this version on this CI (RFC 3339).
      type: str
"""

import json
import socket
from urllib.error import HTTPError, URLError
from urllib.parse import quote, urlencode

from ansible.errors import AnsibleLookupError
from ansible.module_utils.common.text.converters import to_native, to_text
from ansible.module_utils.urls import open_url
from ansible.plugins.lookup import LookupBase

# The most installs the server returns for one request.
SERVER_MAX = 100000

VERSION_OPTS = ("version", "version_lt", "version_le", "version_gt", "version_ge")


class LookupModule(LookupBase):
    def run(self, terms, variables=None, **kwargs):
        self.set_options(var_options=variables, direct=kwargs)
        if not self.get_option("url"):
            raise AnsibleLookupError("ngcdb: no url; set the url option or NGCDB_URL")
        if not self.get_option("token"):
            raise AnsibleLookupError("ngcdb: no token; set the token option or NGCDB_TOKEN")
        for term in terms:
            if not isinstance(term, str) or not term:
                raise AnsibleLookupError("ngcdb: each term must be a package name, got %r" % (term,))
        limit = self.get_option("limit")
        if limit is None or limit < 1:
            raise AnsibleLookupError("ngcdb: limit must be at least 1")
        if self.get_option("ci"):
            return self._ci_packages(terms)
        if not terms:
            raise AnsibleLookupError("ngcdb: give at least one package name (or set ci)")
        out = []
        for term in terms:
            out.extend(self._search(term))
        return out

    def _search(self, term):
        params = [("name_prefix" if self.get_option("prefix") else "name", term)]
        for opt in VERSION_OPTS + ("type",):
            value = self.get_option(opt)
            if value:
                params.append((opt, value))
        statuses = [s for s in self.get_option("status") or [] if s]
        if statuses:
            params.append(("status", ",".join(statuses)))
        limit = self.get_option("limit")
        # Ask for one more than the limit, to tell a full result from a cut one.
        ask = min(limit + 1, SERVER_MAX)
        params.append(("limit", ask))
        url = "%s/api/v1/packages?%s" % (self.get_option("url").rstrip("/"), urlencode(params))
        installs = self._get(url)
        if len(installs) > limit or len(installs) >= SERVER_MAX:
            raise AnsibleLookupError(
                "ngcdb: %r matches more than %d installs; narrow the query or raise limit" % (term, min(limit, SERVER_MAX - 1)))
        return [_flatten(i) for i in installs]

    def _ci_packages(self, terms):
        ci_id = self.get_option("ci")
        url = "%s/api/v1/cis/%s/packages" % (self.get_option("url").rstrip("/"), quote(ci_id, safe=""))
        pkgs = self._get(url)
        prefix = self.get_option("prefix")
        out = []
        for term in terms or [None]:
            for p in pkgs:
                name = p.get("name") or ""
                if term is not None and not (name.startswith(term) if prefix else name == term):
                    continue
                if not self._version_ok(p.get("version") or ""):
                    continue
                out.append(_flatten({"ci": {"id": ci_id}, "package": p, "source": p.get("source"),
                                     "first_seen": p.get("first_seen")}))
        if len(out) > self.get_option("limit"):
            raise AnsibleLookupError(
                "ngcdb: CI %s has more than %d matching packages; narrow the query or raise limit" % (ci_id, self.get_option("limit")))
        return out

    def _version_ok(self, v):
        checks = (
            ("version", lambda c: v == c),
            ("version_lt", lambda c: compare_versions(v, c) < 0),
            ("version_le", lambda c: compare_versions(v, c) <= 0),
            ("version_gt", lambda c: compare_versions(v, c) > 0),
            ("version_ge", lambda c: compare_versions(v, c) >= 0),
        )
        return all(ok(self.get_option(opt)) for opt, ok in checks if self.get_option(opt))

    def _get(self, url):
        try:
            resp = open_url(
                url,
                method="GET",
                headers={"Authorization": "Bearer %s" % self.get_option("token"), "Accept": "application/json"},
                validate_certs=self.get_option("validate_certs"),
                ca_path=self.get_option("ca_path"),
                timeout=self.get_option("timeout"),
                http_agent="ngcdb.cmdb.packages",
            )
            body = resp.read()
        except HTTPError as e:
            raise AnsibleLookupError("ngcdb: %s: HTTP %d%s" % (url, e.code, _error_message(e)))
        except (URLError, socket.timeout, OSError) as e:
            raise AnsibleLookupError("ngcdb: %s: %s" % (url, to_native(e)))
        try:
            data = json.loads(to_text(body, errors="surrogate_or_strict"))
        except ValueError as e:
            raise AnsibleLookupError("ngcdb: %s: response is not JSON: %s" % (url, to_native(e)))
        if not isinstance(data, list):
            raise AnsibleLookupError("ngcdb: %s: expected a list of packages" % url)
        return data


def _flatten(install):
    """Reduce an API install to the CI link plus the package's own fields."""
    pkg = install.get("package") or {}
    return {
        "ci": install.get("ci") or {},
        "name": pkg.get("name") or "",
        "version": pkg.get("version") or "",
        "arch": pkg.get("arch") or "",
        "repo": pkg.get("repo") or "",
        "source": install.get("source") or "",
        "first_seen": install.get("first_seen") or "",
    }


# Version comparison for the ci mode, where the server does not filter: a
# port of internal/pkgver. An optional epoch ("N:"), then runs of digits
# (compared as numbers) and of ASCII letters; anything else separates them,
# except "~", which sorts before everything, even the end of the string.


def _digit(c):
    return "0" <= c <= "9"


def _alpha(c):
    return "a" <= c <= "z" or "A" <= c <= "Z"


def _separator(c):
    return c != "~" and not (_digit(c) or _alpha(c))


def _span(s, f):
    i = 0
    while i < len(s) and f(s[i]):
        i += 1
    return s[:i], s[i:]


def _compare_numeric(a, b):
    a, b = a.lstrip("0"), b.lstrip("0")
    if len(a) != len(b):
        return -1 if len(a) < len(b) else 1
    return (a > b) - (a < b)


def _split_epoch(v):
    head, sep, rest = v.partition(":")
    if sep and head and all(_digit(c) for c in head):
        return head, rest
    return "0", v


def _compare_segments(a, b):
    while a or b:
        a = a[len(_span(a, _separator)[0]):]
        b = b[len(_span(b, _separator)[0]):]
        ta, tb = a.startswith("~"), b.startswith("~")
        if ta or tb:
            if not tb:
                return -1
            if not ta:
                return 1
            a, b = a[1:], b[1:]
            continue
        if not a or not b:
            break
        if _digit(a[0]):
            sa, a = _span(a, _digit)
            sb, b = _span(b, _digit)
            if not sb:
                return 1  # a number is newer than letters
            c = _compare_numeric(sa, sb)
        else:
            sa, a = _span(a, _alpha)
            sb, b = _span(b, _alpha)
            if not sb:
                return -1
            c = (sa > sb) - (sa < sb)
        if c:
            return c
    if not a and not b:
        return 0
    return -1 if not a else 1


def compare_versions(a, b):
    """Return -1, 0 or 1 as version a sorts before, with or after b (rpm/dpkg style)."""
    ea, ra = _split_epoch(a)
    eb, rb = _split_epoch(b)
    return _compare_numeric(ea, eb) or _compare_segments(ra, rb)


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
