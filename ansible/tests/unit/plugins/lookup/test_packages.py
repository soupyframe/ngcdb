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
APP01 = {"id": "00000000-0000-4000-8000-000000000101", "type": "vm", "name": "app01", "status": "active"}
DB01 = {"id": "00000000-0000-4000-8000-000000000102", "type": "vm", "name": "db01", "status": "active"}


def install(ci, name, version, source="ansible-facts", **pkg):
    return {"ci": ci, "package": dict(name=name, version=version, **pkg), "source": source,
            "first_seen": "2026-11-01T10:00:00Z"}


INSTALLS = [
    install(APP01, "openssl", "1:3.0.7-27.el9", arch="x86_64", repo="baseos"),
    install(DB01, "openssl", "3.0.2-0ubuntu1.15"),
]

# What GET /api/cis/{id}/packages returns: the package fields at the top level.
APP01_PACKAGES = [
    {"name": "openssl", "version": "1:3.0.7-27.el9", "arch": "x86_64", "source": "ansible-facts",
     "first_seen": "2026-11-01T10:00:00Z"},
    {"name": "python3", "version": "3.9.18-1.el9", "arch": "x86_64", "source": "ansible-facts",
     "first_seen": "2026-11-01T10:00:00Z"},
    {"name": "python3-requests", "version": "2.25.1-8.el9", "arch": "noarch", "source": "ansible-facts",
     "first_seen": "2026-11-02T10:00:00Z"},
]


class FakeAPI:
    """Stands in for open_url: serves installs by package name, a CI's packages by id, or raises."""

    def __init__(self):
        self.calls = []
        self.error = None
        self.by_name = {"openssl": INSTALLS}
        self.ci_packages = {APP01["id"]: APP01_PACKAGES}

    def __call__(self, url, **kwargs):
        self.calls.append((url, kwargs))
        if self.error is not None:
            raise self.error
        parts = urlsplit(url)
        if parts.path.startswith("/api/v1/cis/"):
            ci_id = parts.path.split("/")[4]
            if ci_id not in self.ci_packages:
                raise HTTPError(url, 404, "Not Found", {}, io.BytesIO(b'{"error": "ci not found"}'))
            return io.BytesIO(json.dumps(self.ci_packages[ci_id]).encode())
        q = parse_qs(parts.query)
        if "name" in q:
            rows = self.by_name.get(q["name"][0], [])
        else:
            p = q["name_prefix"][0]
            rows = [r for n, rs in sorted(self.by_name.items()) if n.startswith(p) for r in rs]
        return io.BytesIO(json.dumps(rows[:int(q["limit"][0])]).encode())


@pytest.fixture
def api(monkeypatch):
    fake = FakeAPI()
    monkeypatch.setattr(module(), "open_url", fake)
    monkeypatch.setenv("NGCDB_URL", "https://ngcdb.example.local/")
    monkeypatch.setenv("NGCDB_TOKEN", TOKEN)
    return fake


def module():
    return sys.modules[type(lookup_loader.get("ngcdb.cmdb.packages")).__module__]


def run(terms, variables=None, **kwargs):
    return lookup_loader.get("ngcdb.cmdb.packages").run(terms, variables=variables or {}, **kwargs)


def query(url):
    return parse_qs(urlsplit(url).query)


def test_returns_flattened_installs(api):
    got = run(["openssl"])
    assert got == [
        {"ci": APP01, "name": "openssl", "version": "1:3.0.7-27.el9", "arch": "x86_64", "repo": "baseos",
         "source": "ansible-facts", "first_seen": "2026-11-01T10:00:00Z"},
        {"ci": DB01, "name": "openssl", "version": "3.0.2-0ubuntu1.15", "arch": "", "repo": "",
         "source": "ansible-facts", "first_seen": "2026-11-01T10:00:00Z"},
    ]
    (url, kwargs), = api.calls
    parts = urlsplit(url)
    assert parts.scheme + "://" + parts.netloc + parts.path == "https://ngcdb.example.local/api/v1/packages"
    assert query(url) == {"name": ["openssl"], "limit": ["10001"]}
    assert kwargs["headers"]["Authorization"] == "Bearer " + TOKEN
    assert kwargs["validate_certs"] is True
    assert kwargs["timeout"] == 30


def test_options_reach_the_request(api):
    run(["openssl"], version_lt="3.0.15", version_ge="3.0", version="3.0.7", version_le="4", version_gt="1",
        type="vm", status=["active", "stale"], limit=50, timeout=5, validate_certs=False, token="ngcdb_direct")
    (url, kwargs), = api.calls
    assert query(url) == {
        "name": ["openssl"], "version": ["3.0.7"], "version_lt": ["3.0.15"], "version_le": ["4"],
        "version_gt": ["1"], "version_ge": ["3.0"], "type": ["vm"], "status": ["active,stale"], "limit": ["51"],
    }
    assert kwargs["headers"]["Authorization"] == "Bearer ngcdb_direct"
    assert kwargs["validate_certs"] is False
    assert kwargs["timeout"] == 5


def test_prefix_and_several_terms_in_term_order(api):
    api.by_name["python3"] = [install(APP01, "python3", "3.9.18-1.el9")]
    api.by_name["python3-requests"] = [install(APP01, "python3-requests", "2.25.1-8.el9")]
    got = run(["python3", "openssl"], prefix=True)
    assert [(i["name"], i["ci"]["name"]) for i in got] == [
        ("python3", "app01"), ("python3-requests", "app01"), ("openssl", "app01"), ("openssl", "db01")]
    assert [query(u).get("name_prefix") for u, _ in api.calls] == [["python3"], ["openssl"]]


def test_more_than_the_limit_fails(api):
    with pytest.raises(AnsibleError, match="more than 1 installs"):
        run(["openssl"], limit=1)
    assert run(["openssl"], limit=2) and query(api.calls[-1][0])["limit"] == ["3"]


def test_server_maximum_counts_as_cut(api, monkeypatch):
    monkeypatch.setattr(module(), "SERVER_MAX", 2)
    with pytest.raises(AnsibleError, match="more than 1 installs"):
        run(["openssl"], limit=5)
    assert query(api.calls[-1][0])["limit"] == ["2"]


def test_no_terms_fails_without_ci(api):
    with pytest.raises(AnsibleError, match="package name"):
        run([])
    assert api.calls == []


def test_bad_term_fails(api):
    with pytest.raises(AnsibleError, match="package name"):
        run([{"name": "openssl"}])


def test_bad_limit_fails(api):
    with pytest.raises(AnsibleError, match="limit"):
        run(["openssl"], limit=0)


def test_ci_mode_returns_that_cis_packages(api):
    got = run([], ci=APP01["id"])
    assert [i["name"] for i in got] == ["openssl", "python3", "python3-requests"]
    assert got[0] == {"ci": {"id": APP01["id"]}, "name": "openssl", "version": "1:3.0.7-27.el9", "arch": "x86_64",
                      "repo": "", "source": "ansible-facts", "first_seen": "2026-11-01T10:00:00Z"}
    (url, _), = api.calls
    assert urlsplit(url).path == "/api/v1/cis/%s/packages" % APP01["id"]


def test_ci_mode_filters_by_terms_and_versions(api):
    assert [i["name"] for i in run(["python3"], ci=APP01["id"])] == ["python3"]
    assert [i["name"] for i in run(["python3"], ci=APP01["id"], prefix=True)] == ["python3", "python3-requests"]
    assert [i["name"] for i in run(["openssl"], ci=APP01["id"], version_lt="3.0.15")] == []  # epoch 1 wins
    assert [i["name"] for i in run(["openssl"], ci=APP01["id"], version_ge="1:3.0.7")] == ["openssl"]
    assert [i["name"] for i in run(["openssl"], ci=APP01["id"], version="1:3.0.7-27.el9")] == ["openssl"]
    assert run(["python3"], ci=APP01["id"], prefix=True, version_gt="3") == [
        i for i in run(["python3"], ci=APP01["id"]) if i["name"] == "python3"]


def test_ci_mode_limit(api):
    with pytest.raises(AnsibleError, match="more than 2 matching packages"):
        run([], ci=APP01["id"], limit=2)


def test_ci_mode_unknown_ci(api):
    with pytest.raises(AnsibleError, match="HTTP 404: ci not found"):
        run([], ci="00000000-0000-4000-8000-000000000999")


def test_connection_from_play_vars(api, monkeypatch):
    monkeypatch.delenv("NGCDB_URL")
    monkeypatch.delenv("NGCDB_TOKEN")
    run(["openssl"], variables={"ngcdb_url": "https://vars.example.local", "ngcdb_token": "ngcdb_from_vars"})
    (url, kwargs), = api.calls
    assert url.startswith("https://vars.example.local/api/v1/packages?")
    assert kwargs["headers"]["Authorization"] == "Bearer ngcdb_from_vars"


def test_missing_token_fails(api, monkeypatch):
    monkeypatch.delenv("NGCDB_TOKEN")
    with pytest.raises(AnsibleError, match="token"):
        run(["openssl"])
    assert api.calls == []


def test_http_error_carries_the_server_message(api):
    body = json.dumps({"error": "validation failed", "details": ["unknown parameter(s) version_lte"]})
    api.error = HTTPError("https://ngcdb.example.local/api/v1/packages", 422, "Unprocessable", {},
                          io.BytesIO(body.encode()))
    with pytest.raises(AnsibleError, match="HTTP 422: validation failed: unknown parameter"):
        run(["openssl"])


def test_unreachable_server_fails(api):
    api.error = URLError("connection refused")
    with pytest.raises(AnsibleError, match="connection refused"):
        run(["openssl"])


def test_non_list_response_fails(api, monkeypatch):
    monkeypatch.setattr(module(), "open_url", lambda url, **kw: io.BytesIO(b'{"error": "nope"}'))
    with pytest.raises(AnsibleError, match="expected a list"):
        run(["openssl"])


# The same cases as internal/pkgver/pkgver_test.go, so the two stay in step.
@pytest.mark.parametrize("a,b,want", [
    ("1.0", "1.0", 0),
    ("1.0", "1.1", -1),
    ("1.10", "1.9", 1),
    ("3.0.15", "3.0.2", 1),
    ("3.0.7-27.el9", "3.0.7-28.el9", -1),
    ("1:1.0", "2.0", 1),
    ("0:2.0", "2.0", 0),
    ("1.0~rc1", "1.0", -1),
    ("1.0~rc1", "1.0~rc2", -1),
    ("1.0", "1.0.1", -1),
    ("1.0a", "1.0", 1),
    ("1.0a", "1.0.1", -1),
    ("2.0", "2.0.0", -1),
    ("1.01", "1.1", 0),
    ("1.0-1ubuntu1", "1.0-1", 1),
    ("3.0.2-0ubuntu1.15", "3.0.2-0ubuntu1.9", 1),
    ("1.2.3+dfsg", "1.2.3", 1),
    ("20240101", "999999999999999999999", -1),
])
def test_compare_versions(a, b, want):
    assert module().compare_versions(a, b) == want
    assert module().compare_versions(b, a) == -want
