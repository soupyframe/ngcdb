# SPDX-License-Identifier: AGPL-3.0-only

import io
import json
import sys
from urllib.error import HTTPError, URLError
from urllib.parse import parse_qs, urlsplit

import pytest
from ansible.errors import AnsibleError
from ansible.plugins.loader import lookup_loader

TOKEN = "ngcdb_test_token_not_secret"


def ci(name, ci_type="certificate", **extra):
    out = {
        "id": "00000000-0000-4000-8000-%012d" % (abs(hash(name)) % 10**12),
        "type": ci_type,
        "name": name,
        "status": "active",
        "owner": "",
        "tags": None,
        "created_at": "2026-11-01T10:00:00Z",
        "updated_at": "2026-11-02T10:00:00Z",
        "attributes": {},
        "drift": None,
    }
    out.update(extra)
    return out


WWW = ci(
    "www.example.com",
    owner="web-team",
    tags=["public"],
    attributes={
        "domains": {"intended": {"value": ["www.example.com", "example.com"], "source": "api", "updated_at": "x"}},
        "challenge": {"intended": {"value": "http-01", "source": "api", "updated_at": "x"}},
        "sans": {"observed": {"value": ["www.example.com"], "source": "scan", "updated_at": "x"}},
        "note": {"intended": {"value": "{{ 7 * 6 }}", "source": "api", "updated_at": "x"}},
    },
    drift=[{"key": "domains", "observed_key": "sans", "intended": ["www.example.com", "example.com"],
            "observed": ["www.example.com"]}],
)


class FakeAPI:
    """Stands in for open_url: serves pages from self.pages per type, or raises."""

    def __init__(self):
        self.calls = []
        self.error = None
        self.pages = {}

    def __call__(self, url, **kwargs):
        self.calls.append((url, kwargs))
        if self.error is not None:
            raise self.error
        q = parse_qs(urlsplit(url).query)
        cis = self.pages.get(q.get("type", [""])[0], [])
        offset, limit = int(q["offset"][0]), int(q["limit"][0])
        return io.BytesIO(json.dumps(cis[offset:offset + limit]).encode())


@pytest.fixture
def api(monkeypatch):
    fake = FakeAPI()
    fake.pages["certificate"] = [WWW]
    plugin = lookup_loader.get("ngcdb.cmdb.cis")
    monkeypatch.setattr(sys.modules[type(plugin).__module__], "open_url", fake)
    monkeypatch.setenv("NGCDB_URL", "https://ngcdb.example.local/")
    monkeypatch.setenv("NGCDB_TOKEN", TOKEN)
    return fake


def run(terms, variables=None, **kwargs):
    return lookup_loader.get("ngcdb.cmdb.cis").run(terms, variables=variables or {}, **kwargs)


def query(url):
    return parse_qs(urlsplit(url).query)


def test_returns_flattened_cis(api):
    got = run(["certificate"])
    assert got == [{
        "id": WWW["id"],
        "type": "certificate",
        "name": "www.example.com",
        "status": "active",
        "owner": "web-team",
        "tags": ["public"],
        "created_at": "2026-11-01T10:00:00Z",
        "updated_at": "2026-11-02T10:00:00Z",
        "intended": {
            "domains": ["www.example.com", "example.com"],
            "challenge": "http-01",
            "note": "{{ 7 * 6 }}",
        },
        "observed": {"sans": ["www.example.com"]},
        "drift": WWW["drift"],
    }]

    (url, kwargs), = api.calls
    parts = urlsplit(url)
    assert parts.scheme + "://" + parts.netloc + parts.path == "https://ngcdb.example.local/api/v1/cis"
    assert query(url) == {"type": ["certificate"], "status": ["active"], "limit": ["5000"], "offset": ["0"]}
    assert kwargs["headers"]["Authorization"] == "Bearer " + TOKEN
    assert kwargs["validate_certs"] is True
    assert kwargs["timeout"] == 30


def test_empty_fields_are_normalised(api):
    api.pages["vm"] = [ci("app01", "vm")]
    (got,) = run(["vm"])
    assert got["owner"] == "" and got["tags"] == [] and got["drift"] == []
    assert got["intended"] == {} and got["observed"] == {}


def test_options_reach_the_request(api):
    run(
        ["certificate"],
        status="",
        name="www.example.com",
        tag="public",
        filters=["intended.challenge:eq:http-01", "intended.domains:contains:example.com"],
        drift=True,
        match="any",
        sort="-observed.not_after",
        timeout=5,
        validate_certs=False,
        token="ngcdb_direct",
    )
    (url, kwargs), = api.calls
    assert query(url) == {
        "type": ["certificate"],
        "name": ["www.example.com"],
        "tag": ["public"],
        "filter": ["intended.challenge:eq:http-01", "intended.domains:contains:example.com"],
        "drift": ["true"],
        "match": ["any"],
        "sort": ["-observed.not_after"],
        "limit": ["5000"],
        "offset": ["0"],
    }
    assert kwargs["headers"]["Authorization"] == "Bearer ngcdb_direct"
    assert kwargs["validate_certs"] is False
    assert kwargs["timeout"] == 5


def test_relationships_on_request(api):
    links = {"secures": [{"id": "00000000-0000-4000-8000-000000000001", "type": "vm", "name": "app01",
                          "status": "active", "intended": {"port": 443}}]}
    api.pages["certificate"] = [dict(WWW, relationships=links)]
    (got,) = run(["certificate"])
    assert "relationships" not in got
    assert "relationships" not in query(api.calls[0][0])
    (got,) = run(["certificate"], relationships=True)
    assert got["relationships"] == links
    assert query(api.calls[1][0])["relationships"] == ["true"]


def test_relationships_default_to_empty(api):
    (got,) = run(["certificate"], relationships=True)
    assert got["relationships"] == {}


def test_drift_false_is_sent(api):
    run(["certificate"], drift=False)
    (url, _), = api.calls
    assert query(url)["drift"] == ["false"]


def test_several_types_in_term_order(api):
    api.pages["vm"] = [ci("app01", "vm"), ci("db01", "vm")]
    got = run(["vm", "certificate"])
    assert [(c["type"], c["name"]) for c in got] == [("vm", "app01"), ("vm", "db01"), ("certificate", "www.example.com")]
    assert [query(u)["type"] for u, _ in api.calls] == [["vm"], ["certificate"]]


def test_no_terms_means_every_type(api):
    api.pages[""] = [WWW, ci("app01", "vm")]
    got = run([])
    assert [c["name"] for c in got] == ["www.example.com", "app01"]
    (url, _), = api.calls
    assert "type" not in query(url)


def test_pages_until_a_short_page(api, monkeypatch):
    mod = sys.modules[type(lookup_loader.get("ngcdb.cmdb.cis")).__module__]
    monkeypatch.setattr(mod, "PAGE", 2)
    api.pages["vm"] = [ci("vm%02d" % i, "vm") for i in range(5)]
    got = run(["vm"])
    assert [c["name"] for c in got] == ["vm00", "vm01", "vm02", "vm03", "vm04"]
    assert [query(u)["offset"] for u, _ in api.calls] == [["0"], ["2"], ["4"]]


def test_connection_from_play_vars(api, monkeypatch):
    monkeypatch.delenv("NGCDB_URL")
    monkeypatch.delenv("NGCDB_TOKEN")
    run(["certificate"], variables={"ngcdb_url": "https://vars.example.local", "ngcdb_token": "ngcdb_from_vars"})
    (url, kwargs), = api.calls
    assert url.startswith("https://vars.example.local/api/v1/cis?")
    assert kwargs["headers"]["Authorization"] == "Bearer ngcdb_from_vars"


def test_missing_token_fails(api, monkeypatch):
    monkeypatch.delenv("NGCDB_TOKEN")
    with pytest.raises(AnsibleError, match="token"):
        run(["certificate"])
    assert api.calls == []


def test_bad_term_fails(api):
    with pytest.raises(AnsibleError, match="CI type name"):
        run([{"type": "vm"}])


def test_http_error_carries_the_server_message(api):
    body = json.dumps({"error": "invalid query", "details": ['filter "x" must look like [kind.]key:op[:value]']})
    api.error = HTTPError("https://ngcdb.example.local/api/v1/cis", 400, "Bad Request", {}, io.BytesIO(body.encode()))
    with pytest.raises(AnsibleError, match=r"HTTP 400: invalid query: filter \"x\" must look like"):
        run(["certificate"], filters=["x"])


def test_unreachable_server_fails(api):
    api.error = URLError("connection refused")
    with pytest.raises(AnsibleError, match="connection refused"):
        run(["certificate"])


def test_non_list_response_fails(api, monkeypatch):
    mod = sys.modules[type(lookup_loader.get("ngcdb.cmdb.cis")).__module__]
    monkeypatch.setattr(mod, "open_url", lambda url, **kw: io.BytesIO(b'{"error": "nope"}'))
    with pytest.raises(AnsibleError, match="expected a list"):
        run(["certificate"])


def test_values_do_not_template(api):
    """Jinja stored in ngcdb must stay text when a play uses the lookup."""
    from ansible.parsing.dataloader import DataLoader
    from ansible.template import Templar

    templar = Templar(loader=DataLoader(), variables={})
    expr = "{{ query('ngcdb.cmdb.cis', 'certificate')[0].intended.note }}"
    try:
        from ansible.template import trust_as_template

        expr = trust_as_template(expr)
    except ImportError:
        pass
    assert templar.template(expr) == "{{ 7 * 6 }}"
