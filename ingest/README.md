# Ingest contract

How a collector reports what it sees to ngcdb. Write a collector in any language: build
the request, POST it, read the response. Collectors stay simple: they send raw observations,
and the server does matching, deduplication and stale detection.

This package and its schemas are Apache-2.0 ([LICENSE](LICENSE)), unlike the rest of
ngcdb (AGPL-3.0-only), so collectors and integrations can use them under any licence.

| File | What it is |
|---|---|
| [`schema/request.schema.json`](schema/request.schema.json) | JSON Schema (2020-12) for the request body |
| [`schema/response.schema.json`](schema/response.schema.json) | JSON Schema for a 200 response |
| [`schema/examples/request.json`](schema/examples/request.json) | A snapshot: one hypervisor and a VM that `runs_on` it |
| [`schema/examples/response.json`](schema/examples/response.json) | The response to that request on a fresh server |
| [`schema/examples/response-partial.json`](schema/examples/response-partial.json) | The same snapshot sent again with an invalid `power_state` on the VM |
| [`wire.go`](wire.go) | The same contract as Go types: `import "github.com/soupyframe/ngcdb/ingest"` |
| [`client.go`](client.go) | `ingest.Client`, which posts a request and turns error responses into `*ingest.APIError` |

Tests keep these in step: the examples validate against the schemas and decode into the Go
types, every object in the schemas has exactly the Go struct's fields, and the example request
sent to a real server returns the example responses (ids aside).

## Request

```
POST /api/v1/ingest/{source}
Authorization: Bearer ngcdb_…        (a collect token for this source, one per collector)
Content-Type: application/json
```

`{source}` names the collector (`^[a-z0-9][a-z0-9_.-]{0,62}$`, for example `proxmox`) and is
recorded as the source of every change. The body has:

- `mode`: `snapshot` (the items are everything this source sees in `scope`) or `delta` (upsert
  these items, nothing else).
- `scope`: string labels saying what the snapshot covers, for example `{"cluster": "pve-a"}`.
  A snapshot needs one. CIs this source reported for the same scope before but missed by
  several snapshots in a row (`NGCDB_STALE_AFTER_RUNS`, default 3) go `stale`, unless another
  source (or scope) still reports them; then they go stale once that one stops too: its snapshots
  miss them as well, or it has not reported them for `NGCDB_SOURCE_QUIET_AFTER` (default 36h; an
  agent removed with its host sends no snapshot to miss it in). If `ci_type` is
  set, every item must be of that type.
- `items`: one per observed CI, with its `type`, `identity` (candidate identity values, tried in
  the type's `identity_keys` order), `observed` attribute values, and `relationships` to other
  CIs found by type and identity (they may be other items in the same request), by address, or
  by name.
  Each item must be a CI of its own: an item whose identity matches a CI an earlier item of the
  request already wrote fails (`conflict: identity matches the same CI as item N …`) and writes
  nothing, so two machines sharing an identity value (a VM restored beside its original, with
  the same SMBIOS UUID and MAC) can't take turns overwriting one CI.

**Edge targets by address.** A sender that sees only the far end of a connection ("this process
connects to 192.0.2.21:5432") names the target by `address`, and optionally `match`, instead
of `identity`:

```json
{"type": "connects_to", "to": {"type": "endpoint", "address": "192.0.2.21",
                               "match": {"protocol": "tcp", "port": 5432}}}
```

The server finds the CIs that use the address (address records and any IP attribute, as
`GET /api/resolve` does; retired CIs left out), then the CI of the target type linked to one
of them by the relationship its schema names in `x-ngcdb-address-via` (the infra pack's
`endpoint` says `listens_on`), keeping those whose attributes equal `match` (intended, else
observed). Exactly one must be left. If none or several are, the edge is not written and is
listed in the response's `unresolved` (reason `no_ci`, `no_target` or `ambiguous`, with the
candidates): an unknown dependency for review, kept on the ingest run too. Unresolved edges are
not errors, so they don't make a run `partial`. A `match` key the type doesn't have, or both
`identity` and `address`, is an edge error.

For a type **without** `x-ngcdb-address-via` (a `vm`, `server` or `vip`), the target is the CI of
that type that uses the address itself. With **no** `type` at all, it is the one CI using the
address whose type the relationship type allows at its `to` end; the agent names the hosts that
connect to one of its ports this way (`{"type": "consumed_by", "to": {"address": "192.0.2.11"}}`),
since it can't tell a vm from a server. `match` doesn't apply to these (the user is the target).

**Edge targets by name.** A sender that knows a target only by what it is called (the agent
knows the process listening on a port, not which application CI that is) names it by `name`,
compared ignoring case, instead of `identity`:

```json
{"type": "exposed_by", "to": {"type": "application", "name": "postgres",
                              "match": {"listen_ports": 5432}}}
```

The candidates are the non-retired CIs of the type known by that name: the CI's own name, or,
if the type's schema sets `x-ngcdb-name-keys`, any key it lists (the infra pack's `application`
says `[name, processes, services]`, so `mssql-sql01` with `processes: [sqlservr]` is found by
`"name": "sqlservr"`); an attribute matches if a stored value (either kind, any source) is the
name or a list holding it, ignoring case. Here `match` only rules a
candidate out: one whose value for the key neither equals nor (a list) contains the match
value; a candidate without the key stays. If the type's schema sets `x-ngcdb-placed-via` (the
infra pack's `application` says `deployed_on`), the candidate with that relationship to a CI
the item's edges **by identity** point to wins (the endpoint's host, through its `listens_on`
edge; name edges are resolved after the item's others, wherever they sit in the list; edges by
address don't place anything, so a peer that `consumed_by` names doesn't); failing that,
the only candidate, if it is placed nowhere. Without the keyword, the only candidate. Several
that fit are `ambiguous`; candidates ruled out by `match` or placed only elsewhere are
`no_target`; both are listed in `unresolved` like address edges. A name **no** CI has is
skipped without a word, since most process names are not applications and would bury the
unknown dependencies worth reviewing. An unknown type, a `match` key the type doesn't have, or
`name` beside `identity` or `address` is an edge error.

**Conditional items.** `when_linked` lists relationship types; the item is written only if one
of its edges of those types resolves to an existing CI. Otherwise it is skipped: result
`skipped`, counted in `counts.skipped`, nothing written, not an error, and its edges are not
listed in `unresolved`. In a snapshot a CI it created before is then not reported, so it goes
stale after `NGCDB_STALE_AFTER_RUNS` snapshots like any CI the source stopped reporting, and comes
back when it qualifies again. Edges are checked against the CIs that exist when the item is
processed (earlier items in the request count). The agent sends its endpoints this way:

```json
{"type": "endpoint", "identity": {"endpoint_ref": "db01.example.local/tcp/5432"},
 "when_linked": ["exposed_by", "consumed_by"],
 "relationships": [
   {"type": "listens_on", "to": {"type": "vm", "identity": {"fqdn": "db01.example.local"}}},
   {"type": "exposed_by", "to": {"type": "application", "name": "postgres"}},
   {"type": "consumed_by", "to": {"address": "192.0.2.11"}}]}
```

**Edges into the item.** An edge may give `from` instead of `to`: it then points from the CI
found (by `type` and `identity`, or by `type` and `name`; not by address) to the item's CI. Its
type must be listed in the item's `incoming`, which also says which edges into the CI the item
owns: those of the listed types from this source are replaced like its other edges (in delta
mode only when `relationships` is present), and edges of other types into it, from other items
of the same source say, are left alone. By `name`, `from` only finds a CI that already has an
**intended** edge of that type to the item's CI, so a sender observes a link a person declared
and never joins a redundant group by itself; a name no such CI has is skipped silently, several
are `ambiguous`. The agent says which applications run on its host this way, by each service's
name and process:

```json
{"type": "vm", "identity": {"fqdn": "db01.example.local"}, "incoming": ["deployed_on"],
 "relationships": [
   {"type": "deployed_on", "from": {"type": "application", "name": "postgresql.service"}},
   {"type": "deployed_on", "from": {"type": "application", "name": "postgres"}}]}
```

Servers before this version reject `from` and `incoming` as unknown fields (400); the agent then
sends the snapshot again without them.

so a listening port becomes a CI only if an application exposes it or a host that is a CI
connects to it.

An item may also carry `packages`, the CI's installed packages
(`{"name", "version", "arch", "repo"}`; `version` is the full string, epoch and release included,
for example `1:3.0.7-27.el9`). A list replaces this source's previous list for the CI. Unlike
relationships, absent or null leaves the list alone in **both** modes, so a collector can send
attributes in a snapshot and packages in separate deltas; `[]` clears the list. The response
counts `packages_added` and `packages_removed`. Query them with `GET /api/packages?name=openssl&version_lt=3.0.15`
or `GET /api/cis/{id}/packages`.

In a snapshot, an item is everything this source sees of that CI: values this source reported
before for keys the item now leaves out are removed (identity values count as reported). If the
collector simply could not read a key this time (a status call failed, the token may not query
the guest agent), list it in the item's `keep` and its previous value stays. Other
sources' values are not touched, so if a type ranks sources (`x-ngcdb-sources`), the next source
in line takes over. In a delta, an item only adds or updates values. A source that reports the
same CI from two scopes should send the same keys from both, or each snapshot removes the other's.

The schema fixes the envelope only. Attribute and edge values are checked on the server against
each CI type's own schema (`GET /api/types/{name}`), so a new type or field needs no change here.
Unknown fields in the envelope are rejected.

## Response

| Status | When |
|---|---|
| 200 | The run happened. Items fail one at a time: check `counts.failed` and `errors` |
| 400 | The body is not valid JSON or has unknown fields |
| 401 / 403 | No token, or a token without the write scope (or an ingest or collect token sent outside its source, scope or types) |
| 413 | The body is over 32 MiB |
| 422 | Bad source, mode or scope (for example a snapshot without a scope) |
| 500 | The run failed as a whole and was rolled back |

Errors other than 200 use the API's envelope: `{"error": "message", "details": [...]}`.

A 200 body lists one result per item (`created`, `updated`, `unchanged`, `failed` or `skipped`, with the
CI's id) and an error per failed item or relationship, then `unresolved` edges by address (see
above; absent when there are none, counted in `relationships_unresolved`). If any item in a snapshot failed,
`stale_skipped` is true: nothing is marked stale, so a parse error can't stale half the estate.
Sending the same snapshot again writes nothing. Every run, including one that fails as a whole,
is listed at `GET /api/ingest-runs` and `GET /api/ingest-runs/{run_id}`.

## From a script or playbook

`ngcdbctl ingest` sends a request from a JSON or YAML file (or `-` for standard input), so
anything that can write a file can be a collector. `-mode` and `-scope` override the file's,
so the file may hold only `items`:

```bash
ngcdbctl ingest -source ansible-facts -mode snapshot -scope site=dc1 facts.yaml
```

It prints a summary and one line per failed item or relationship (`-json` prints the response
instead), and exits 1 if the request was rejected or anything failed. Make one
token per collector: `ngcdb token create -name NAME -scopes collect -source SOURCE` sends that
source and nothing else (a token with the write scope works too, but can change everything).

## Go client

```go
c := ingest.NewClient("https://ngcdb.example.local", os.Getenv("NGCDB_TOKEN"), "mycollector")
resp, err := c.Send(ctx, ingest.Request{Mode: ingest.ModeSnapshot, Scope: scope, Items: items})
if err != nil {
	// Nothing was applied: a transport error, or *ingest.APIError (status, message, details).
}
if !resp.OK() {
	// The run happened, but resp.Errors lists items or edges that failed.
}
```

`Client.Enrol(ctx, host)`, with an enrolment token as `Token`, trades it for that host's own
ingest token (`POST /api/enrol`), as `ngcdb-agent enrol` does.

The package depends on the standard library only. `cmd/collect-proxmox` and `cmd/ngcdb-agent` use it.

## Compatibility

The contract only grows: fields may be added to the response, and new optional fields to the
request. Read responses leniently (ignore fields you don't know). See
[docs/api-contract.md](../docs/api-contract.md) for the whole API's rules; `/api/…` paths here
are also served as `/api/v1/…`, which `Client` uses.
