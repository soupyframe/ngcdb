# The API contract

What a client of ngcdb can rely on: which endpoints are stable, how they may
change, and how a change that breaks clients is rolled out. It covers the REST
API, the public Go packages `ingest` and `impact`, and their JSON Schemas.

## Versions and paths

- The REST API is **`/api/v1/…`**. Every client in this repository
  (`ngcdbctl`, `ngcdb-mcp`, `ngcdb-agent`, the collectors, `ingest.Client`, the
  Ansible collection, the web UI, `examples/zabbix`) calls it there.
- **`/api/…` is a permanent alias of v1**: the same handlers, auth and
  answers. Scripts written against `/api/…` keep working; new ones should use
  `/api/v1/…`.
- The docs write paths short (`GET /api/cis/{id}`); each one is also
  `/api/v1/…`. `Location` headers name the v1 path.
- Not versioned, as they are not part of the API: `/healthz`, `/readyz`,
  `/auth/*` (sign-in) and the UI at `/`.

## What may change within v1

Only additions:

- new endpoints, and new optional query parameters and request fields;
- new fields in responses, and new values in lists of values that the docs say
  grow (CI statuses, change-log operations, ingest run statuses, address `use`,
  unresolved reasons, scan `methods`);
- new error `details`, and new HTTP statuses for cases that were not valid
  before.

So a client must ignore response fields it doesn't know, and treat an unknown
value in those lists as "something else", not as an error.

The server rejects unknown **request** fields (a typo should fail, not be
dropped). A client that sends a field added in a newer release gets a 400 from
an older server: **upgrade the server before its clients.** Clients from this
repository ship in the same release as the server, and `ngcdb-agent` is
fetched from the server it reports to, so this only matters when a server
lags behind.

**Limits** are deployment settings, not part of the contract: each token
(and each signed-in person) may make so many requests a minute, and a host's
own tokens fewer, with a smaller body cap (`docs/deploy.md`, "Managing
tokens"). Past the rate the server answers **429** with a `Retry-After`
header in seconds; a client waits that long and sends the request again
(`ngcdbctl` does, up to five tries). A body over the cap is a **413**.

Breaking changes are anything else: removing or renaming an endpoint, a field
or a parameter; changing a field's type, meaning or default; making something
optional required; refusing a request that used to succeed. They don't happen
within v1.

## Breaking changes: /api/v2

A breaking change makes a new version, `/api/v2/…`, served beside v1:

1. The release that adds v2 keeps v1 working unchanged and says so in its
   notes. v1 responses carry `Deprecation` (RFC 9745) and, once a date is set,
   `Sunset` (RFC 8594) headers. (Not built yet: nothing sets these headers
   while v1 is the only version; the release that adds v2 adds them.)
2. The clients in this repository move to v2 in that release.
3. v1 is served for **at least one further minor release** after the one that
   adds v2, and its removal is announced in the release notes of the release
   before.

The `/api/…` alias stays on v1 for as long as v1 is served.

## Stable

Everything under `/api/v1` is stable unless listed under "Experimental":

| Area | Endpoints |
|---|---|
| Ingest | `POST /ingest/{source}`, `POST /enrol`, `GET /ingest-runs[/{id}]` ([ingest/README.md](../ingest/README.md), `ingest/schema`) |
| Impact | `GET /impact`, `GET /cis/{id}/impact`, `GET /path` ([impact/README.md](../impact/README.md), `impact/*.schema.json`) |
| Reported failures | `POST`, `PUT /failures/{source}`, `GET /failures` |
| CIs and the schema | `/types`, `/relationship-types`, `/cis` (with the filter language), `/relationships`, `/cis/{id}/history`, `/changes`, `/cis/{id}/changes` |
| Ansible | `GET /inventory`, `/config-contexts`, `GET /cis/{id}/config` |
| Packages | `GET /packages`, `GET /cis/{id}/packages` |
| IPAM | `/vlans`, `/prefixes` (with `usage`, `free`, `allocate`, `free-prefixes`, `allocate-prefix`), `/ip-addresses`, `/ip-ranges`, `GET /resolve`, `/seen-addresses`, `GET /scan-jobs` |
| Compliance | `/policies`, `GET /compliance`, `GET /cis/{id}/compliance` |
| Records | `/known-errors`, `/change-requests` |
| Access | `/tokens`, `GET /me`, `GET /audit-log`, `GET /version`, `GET /agent[/{file}]` |

Also stable: bearer tokens and their scopes (`read`, `write`, `admin`,
`ingest`, `collect`, `enrol`, `report`, `scan`), the error envelope
`{"error", "details"}`, and the `x-ngcdb-*` schema keywords a schema pack may
use ([schema-keywords.md](schema-keywords.md)). Outside the REST API, the same rules hold for the server's environment
variables (`NGCDB_*`, `DATABASE_URL`; see [deploy.md](deploy.md)) and for the
commands and flags of `ngcdb`, `ngcdbctl`, `ngcdb-agent` and the collectors:
new ones may appear, existing ones keep their meaning, and one is removed only
after a release that warns when it is used.

The Go packages `ingest` and `impact` follow the same rule: fields and
functions are added, never changed or removed, and they stay stdlib-only.

## Experimental

These serve the web UI and may change in any release, with a note in the
release notes. Don't build integrations on them yet:

- `GET /proposals` and `/dismissals` (placement proposals)
- `GET /rollups` and `/edge-drift`, `GET /cis/{id}/edge-drift` (and the
  `dependency` dismissal queue they read)
- `GET /cis/{id}/upstream`
- `count=true` on `GET /cis` (how many CIs match, by type and status)
- `GET /unknown-addresses`, `GET /unseen-records`, `GET /prefixes/{id}/map`
- `GET /schema/pending`, `POST /schema/apply`
- `/users` (the People page: who has signed in, disabling them and ending
  their sessions; needs the `admin` scope)
- `POST /compliance/preview`, `GET /package-names` (the policy editor's
  package name suggestions)
- `PUT /managed-prefixes/{source}` (prefixes another system masters, such
  as Azure subnets from `collect-azure`; the `managed_by` and
  `external_id` fields on prefixes are stable)

Outside `/api`: `/mcp`, the MCP tools over streamable HTTP
(`cmd/ngcdb-mcp/README.md`): read tools for any read token, and write tools
(create, update and relate CIs, source `mcp`) for a token with the write
scope. Tools may be added, and their arguments and answers may change, in
any release; each is a call on the API above.

Also outside `/api`: `GET /metrics`, unauthenticated, Prometheus text
about the server itself (requests, ingest runs, reported failures, the
database pool), and the same metrics, traces and logs over OpenTelemetry
(docs/deploy.md, "Monitoring ngcdb"). Metrics and labels may be added in
any release; a rename or removal is called out in the release notes.

An experimental endpoint becomes stable by moving to the table above; from
then on the rules above apply to it.

## Before 1.0

This contract binds from the 1.0 release. Until then a breaking change is
still possible; it is avoided where it can be and always called out in the
release notes.
