# SPDX-License-Identifier: AGPL-3.0-only
#
# ngcdb.cmdb.cis: query CIs of any type from an ngcdb server.

from __future__ import annotations

DOCUMENTATION = r"""
name: cis
short_description: Query CIs of any type from the ngcdb CMDB
version_added: 0.2.0
description:
  - Returns the CIs of the given types that match the filters, read from C(GET /api/cis).
  - Works for every CI type, not only inventory hosts, so a role can read for example the
    C(certificate) CIs it manages without C(uri) calls.
  - Each CI is a dict with C(id), C(type), C(name), C(status), C(owner), C(tags), C(created_at),
    C(updated_at), C(intended) and C(observed) (the effective value of each attribute, keyed by
    attribute) and C(drift) (intended keys whose observed value differs).
  - With I(relationships), each CI also has C(relationships), the CIs it is linked to (see the
    option).
  - Use C(query()) (or C(lookup(..., wantlist=true))) so the result is always a list.
  - Values from ngcdb are data, so Jinja in them is never rendered.
options:
  _terms:
    description: CI types to return. With no terms, CIs of every type are returned.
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
  status:
    description: Only CIs with this status. An empty string returns every status.
    type: str
    default: active
  name:
    description: Only the CI with this exact name.
    type: str
  tag:
    description: Only CIs with this tag.
    type: str
  filters:
    description:
      - Attribute filters, combined as I(match) says. Each is C([kind.]key:op[:value]), where
        I(kind) is C(intended) or C(observed) (without it, the observed value if there is one,
        else the intended one) and I(op) is one of C(eq), C(ne), C(lt), C(le), C(gt), C(ge),
        C(contains), C(exists) or C(missing).
      - C(contains) matches an array that has the value as an element, or a string that has it
        as a substring.
      - Times compare chronologically; C(now), C(now+30d) and C(now-12h) are allowed as values.
    type: list
    elements: str
    default: []
  drift:
    description: Only CIs with drift (C(true)) or without it (C(false)). Unset returns both.
    type: bool
  match:
    description: Combine I(filters) and I(drift) with AND (C(all)) or OR (C(any)).
    type: str
    choices: [all, any]
    default: all
  relationships:
    description:
      - Add C(relationships) to each CI, the CIs it is linked to, by relationship name. Outgoing
        edges are under the relationship type (a host's C(secured_by)), incoming ones under its
        inverse name (a certificate's C(secures)).
      - Each entry has the other CI's C(id), C(type), C(name) and C(status), plus C(intended)
        and/or C(observed) holding the edge attributes of that kind of edge (for example
        C(port)). Links to retired CIs are left out.
    type: bool
    default: false
  sort:
    description:
      - Order by an attribute, C([-][kind.]key); a leading C(-) sorts descending and CIs without
        the attribute come last.
      - Unset, CIs come by type, then name.
    type: str
"""

EXAMPLES = r"""
- name: Every active certificate and what it should cover
  ansible.builtin.debug:
    msg: "{{ item.name }}: {{ item.intended.domains | join(', ') }} via {{ item.intended.challenge }}"
  loop: "{{ query('ngcdb.cmdb.cis', 'certificate') }}"

- name: Where each certificate should be deployed (hosts linked by an intended secured_by edge)
  ansible.builtin.debug:
    msg: >-
      {{ item.name }} ->
      {{ item.relationships.secures | default([]) | selectattr('intended', 'defined')
         | map(attribute='name') | join(', ') }}
  loop: "{{ query('ngcdb.cmdb.cis', 'certificate', relationships=true) }}"

- name: Certificates that expire within 30 days, or were never seen
  ansible.builtin.set_fact:
    renew: >-
      {{ query('ngcdb.cmdb.cis', 'certificate', match='any',
               filters=['observed.not_after:lt:now+30d', 'observed.not_after:missing']) }}

- name: VMs and servers in drift, in any status
  ansible.builtin.set_fact:
    drifting: "{{ query('ngcdb.cmdb.cis', 'vm', 'server', drift=true, status='') }}"
"""

RETURN = r"""
_list:
  description: The matching CIs, in the order of the terms, then by name (or I(sort)).
  type: list
  elements: dict
  contains:
    id:
      description: The CI's UUID.
      type: str
    type:
      description: The CI type.
      type: str
    name:
      description: The CI name.
      type: str
    status:
      description: C(planned), C(active), C(stale) or C(retired).
      type: str
    owner:
      description: The owner, or an empty string.
      type: str
    tags:
      description: The CI's tags.
      type: list
      elements: str
    created_at:
      description: When the CI was created (RFC 3339).
      type: str
    updated_at:
      description: When the CI last changed (RFC 3339).
      type: str
    intended:
      description: Effective intended value of each attribute, by attribute.
      type: dict
    observed:
      description: Effective observed value of each attribute, by attribute.
      type: dict
    drift:
      description: The intended keys whose observed value differs, with both values.
      type: list
      elements: dict
    relationships:
      description: With I(relationships), the linked CIs by relationship name.
      type: dict
"""

import json
import socket
from urllib.error import HTTPError, URLError
from urllib.parse import urlencode

from ansible.errors import AnsibleLookupError
from ansible.module_utils.common.text.converters import to_native, to_text
from ansible.module_utils.urls import open_url
from ansible.plugins.lookup import LookupBase

# Page size; the server's maximum.
PAGE = 5000

CI_FIELDS = ("id", "type", "name", "status", "owner", "tags", "created_at", "updated_at")


class LookupModule(LookupBase):
    def run(self, terms, variables=None, **kwargs):
        self.set_options(var_options=variables, direct=kwargs)
        if not self.get_option("url"):
            raise AnsibleLookupError("ngcdb: no url; set the url option or NGCDB_URL")
        if not self.get_option("token"):
            raise AnsibleLookupError("ngcdb: no token; set the token option or NGCDB_TOKEN")
        out = []
        for ci_type in terms or [None]:
            if ci_type is not None and (not isinstance(ci_type, str) or not ci_type):
                raise AnsibleLookupError("ngcdb: each term must be a CI type name, got %r" % (ci_type,))
            out.extend(_flatten(ci, self.get_option("relationships")) for ci in self._fetch_all(ci_type))
        return out

    def _params(self, ci_type):
        params = []
        if ci_type:
            params.append(("type", ci_type))
        for opt in ("status", "name", "tag"):
            value = self.get_option(opt)
            if value:
                params.append((opt, value))
        params += [("filter", f) for f in self.get_option("filters") or []]
        drift = self.get_option("drift")
        if drift is not None:
            params.append(("drift", "true" if drift else "false"))
        if self.get_option("match") == "any":
            params.append(("match", "any"))
        if self.get_option("sort"):
            params.append(("sort", self.get_option("sort")))
        if self.get_option("relationships"):
            params.append(("relationships", "true"))
        return params

    def _fetch_all(self, ci_type):
        base = "%s/api/v1/cis?" % self.get_option("url").rstrip("/")
        params = self._params(ci_type)
        offset = 0
        while True:
            page = self._get(base + urlencode(params + [("limit", PAGE), ("offset", offset)]))
            for ci in page:
                yield ci
            if len(page) < PAGE:
                return
            offset += len(page)

    def _get(self, url):
        try:
            resp = open_url(
                url,
                method="GET",
                headers={"Authorization": "Bearer %s" % self.get_option("token"), "Accept": "application/json"},
                validate_certs=self.get_option("validate_certs"),
                ca_path=self.get_option("ca_path"),
                timeout=self.get_option("timeout"),
                http_agent="ngcdb.cmdb.cis",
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
            raise AnsibleLookupError("ngcdb: %s: expected a list of CIs" % url)
        return data


def _flatten(ci, relationships=False):
    """Reduce an API CI to its fields plus intended/observed value maps."""
    out = {k: ci.get(k) for k in CI_FIELDS}
    out["owner"] = out["owner"] or ""
    out["tags"] = out["tags"] or []
    intended, observed = {}, {}
    for key, state in (ci.get("attributes") or {}).items():
        state = state or {}
        if state.get("intended") is not None:
            intended[key] = state["intended"].get("value")
        if state.get("observed") is not None:
            observed[key] = state["observed"].get("value")
    out["intended"] = intended
    out["observed"] = observed
    out["drift"] = ci.get("drift") or []
    if relationships:
        out["relationships"] = ci.get("relationships") or {}
    return out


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
