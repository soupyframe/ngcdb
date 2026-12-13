# Impact contract

What ngcdb answers when a monitoring system asks "X is down, what is impacted?"
An NMS calls it when a problem opens and turns the answer, usually the
`summary`, into event tags. Changed only by adding fields: ignore fields you don't know.

This package and its schemas are Apache-2.0 ([LICENSE](LICENSE)), unlike the rest of
ngcdb (AGPL-3.0-only), so collectors and integrations can use them under any licence.

| File | What it is |
|---|---|
| [`schema/response.schema.json`](schema/response.schema.json) | JSON Schema (2020-12) for a 200 response |
| [`schema/examples/response.json`](schema/examples/response.json) | The impact of a hypervisor failing (the estate is described below) |
| [`wire.go`](wire.go) | The same contract as Go types: `import "github.com/soupyframe/ngcdb/impact"` |

Tests keep these in step: the example validates against the schema and decodes into the Go
types, every object in the schema has exactly the Go struct's fields, and the estate below
built on a real server answers exactly the example (ids aside).

[`examples/zabbix`](../examples/zabbix) is a Zabbix webhook that uses it.

## Request

```
GET /api/v1/impact?name=hv-01&type=server
Authorization: Bearer ngcdb_…        (a token with the read scope)
```

Name the failed thing as the NMS knows it:

| Parameter | Finds |
|---|---|
| `name=` | A CI by name, or by a value of its type's identity keys or `x-ngcdb-name-keys` (an FQDN, a process name), ignoring case |
| `address=` | The CI using an IP address |
| `type=` | Narrows `name` or `address` to one CI type |
| `match.<key>=` | With `address` and a type that sets `x-ngcdb-address-via`: the endpoint on that address, for example `address=192.0.2.11&type=endpoint&match.port=5432` for a service check. A value is read as JSON if it parses (`5432` is a number), else as a string |
| `on.name=`, `on.address=`, `on.type=`, `on.ci=` | With `name` (or one `ci`): only as it runs on this CI. `name=nginx.service&on.name=web01` is the application known by that name on host web01, down there and nowhere else. It is looked for among CIs of types that set `x-ngcdb-placed-via`, placed on that CI |
| `ci=ID[,ID…]` | CIs by UUID instead (several: what a double failure affects) |
| `depth=` | How far to follow edges (default 10, max 50) |
| `kind=` | `intended` or `observed` edges only (default both) |
| `layer=` | Only edges of relationship types in these layers |
| `failures=` | `count` (default): failures a monitoring system reported count (below); `ignore`: answer as if everything else were up |
| `details=` | `omit` (default): CIs of types that set `x-ngcdb-detail` (a host's ports in the infra pack) are left out of `impacted` and `summary`, since they go down with the CI they hang off; one that another listed CI was reached through stays. `include`: list them too |

`GET /api/cis/{id}/impact` is the same for one CI.

Errors use the API envelope `{"error": "…", "details": […]}`: **404** when no CI matches,
**409** when several do (`details` lists `type/name` candidates; narrow with `type` or
`match`), **422** for a bad or unknown parameter.

## Response

- `start`: the CIs the question named; with `name` or `address`, the one CI found.
- `members` (left out when empty): what failed only on one CI, as `{ci, on}`: an application on
  one host. Either asked for with `on.*`, or what the failure of a start CI counts as (its type
  sets `x-ngcdb-failure`: a closed port is its application down on that host). That `ci` is not
  down by itself, so it is in `impacted`: `degraded` while other members are left, `full` if
  this was the last.
- `impacted`: every CI the failure reaches, nearest first, then by type and name. Each has
  - `impact`: `full` (it can't work: a chain of full-impact edges reaches it, or every member
    of a redundant group is down) or `degraded` (reached, but redundancy or a degraded edge
    remains);
  - `depth`, hops from the nearest start CI;
  - `via`, the relationship read from this CI and the CI it was reached from
    (`app01 runs_on hv-01`);
  - `groups`, its redundant groups the failure reached: `members` and how many are `down`
    ("degraded, 1 of 2 left");
  - `already_down` (left out when false): reported failures had already taken it down,
    so this failure adds nothing to it.
- `summary`, small enough for event tags:
  - `total` (the blast radius), `full`, `degraded`, `already_down`, `by_type`;
  - `owners`, the distinct owners of the impacted CIs;
  - `named`, the impacted CIs whose type sets `x-ngcdb-impact-summary: true` (services in
    the infra pack), with their `impact`: what an alert should name.

- `assumed`: the failures reported earlier that changed this answer (a group member counted as
  down because of them), each with its `ci` (and `on`, when it is down on one CI only), `source`,
  `ref` and `reported_at`. Empty when the answer is this failure's alone.

Which relationships carry impact, in which direction and how strongly, is data on each
relationship type (`impact: {direction, mode}`), not code. Retired CIs are never reached.

## The example

`hv-01` hosts `app01`. `payments-api` is deployed on `app01` and `app02` (a redundant pair),
`billing-api` on `app01` alone. The `payments` service `depends_on` `payments-api`; `billing`
`depends_on` `billing-api` with edge attribute `impact: full` (it can't run without it).
When `hv-01` fails:

| CI | Impact | Why |
|---|---|---|
| vm `app01` | full | `runs_on` hv-01 |
| application `billing-api` | full | its only host is down (group 1 of 1) |
| application `payments-api` | degraded | one of two hosts left (group 1 of 2) |
| service `billing` | full | `depends_on` billing-api, marked `impact: full` |
| service `payments` | degraded | `depends_on` is degraded by default |

`summary.named` lists both services, so Zabbix can tag the problem with them.

## Reported failures

An answer assumes everything is up except the CIs asked about and the failures a monitoring
system has reported (`POST /api/failures/{source}`, see
[docs/api-contract.md](../docs/api-contract.md)). Report each failure as it opens and its recovery as it closes, and the second
member of a redundant pair failing gets the right answer: the pair is down. ngcdb keeps no
history of them, and a report expires (24h by default) unless the NMS reports it again.
