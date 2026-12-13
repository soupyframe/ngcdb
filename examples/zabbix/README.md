# Zabbix: impact as event tags, failures held in ngcdb

| File | What it is |
|---|---|
| [`ngcdb-impact.js`](ngcdb-impact.js) | Webhook media type. When a trigger problem opens it tells ngcdb the host is down and returns the impact as event tags; while it lasts the action's repeated step keeps it held; on recovery it tells ngcdb it is up again. This is all a setup needs |
| [`ngcdb-resync.js`](ngcdb-resync.js) | Optional script item (below): sends ngcdb every open problem every few minutes, for a deployment that wants a missed recovery cleared within minutes rather than at the lease |

ngcdb holds what Zabbix reports **only** so impact answers count it. When the
second node of a pair fails, the answer says the pair is down, not "degraded". ngcdb keeps
no history of the reports, shows nothing about them in the UI and never changes a CI's status
because of them. A report is deleted on recovery, or once nothing has refreshed it for the
lease (`NGCDB_FAILURE_LEASE`, 24h by default).

The webhook also works without holding anything. Leave
`ngcdb_source` empty and it only asks (`GET /api/impact`), as if everything else were up.

## Tags

From the [impact contract](../../impact/README.md); values here are from its
[example answer](../../impact/schema/examples/response.json):

| Tag | Value |
|---|---|
| `impact_ci` | `server/hv-01`: the CI ngcdb found for the problem's host |
| `impact_ci_id` | its UUID, for a link to the CI page (repeated steps refresh the report by it) |
| `impact_on`, `impact_on_id` | `vm/db01` and its UUID: for a service on one host (`ngcdb_service`, below), the host; `impact_ci` is then the application |
| `impact_total` | `5`: the blast radius |
| `impact_full`, `impact_degraded` | `3`, `2` |
| `impact_owners` | `team-billing, team-payments, team-platform` |
| `impact_service` | `billing, payments (degraded)`: one tag per type in `summary.named`; `(already down)` marks one earlier failures had already taken down |
| `impact_service:payments` | `degraded`: one tag per CI in `impact_service` (and the other named types), the name in the tag name and `full`, `degraded` or `already down` as the value, so a Zabbix service can match it exactly (below). Off with `per_service_tags` = `off` |
| `impact_with` | `hv-02, postgres on db02`: earlier failures this answer counted (the other node of the pair, the service on it) |
| `impact_named_truncated` | `3 more`, when more than `max_named` CIs were named |
| `impact_storm` | `212 problems in the last minute (limit 60); impact not worked out`: instead of the counts, during a storm (below). `impact_ci` and `impact_ci_id` are still set and the failure is held |
| `impact_error` | instead of the above, when ngcdb knows no such CI, several match (with the candidates) or the question was bad. Nothing is held then |

Filter on them as on any tag: `impact_service` *contains* `payments`, or `impact_full` for
problems that take something down.

A Zabbix business service (*Services → Services*) maps problems by tag. For a service
`payments`, use the problem tag `impact_service:payments` *equals* `full` to show only outages,
or add a second tag with `degraded` to show those too. The name is the ngcdb CI's name, exactly
as spelt there. *Like* on the combined `impact_service` tag works too, but it matches
substrings (`payments` also matches `payments-api`) and can't tell full from degraded.

## How the host is found

The webhook tries, in order, and keeps the first that finds a CI:

1. If the event has an `ngcdb_service` tag (a service stopped): the application known by that
   name on the host (next section).
2. If it has an `ngcdb_port` tag (a port check): the endpoint on `{HOST.IP}` with that port.
3. Otherwise `{HOST.HOST}` by name: a CI's name, FQDN or other identity value, ignoring case.
4. Then `{HOST.IP}` by address: the CI using the host's address.

An `ngcdb_type` tag on the event (`server`, `vm`, `vip`, …) narrows the host's lookup to that
type; set it where a name is shared (a hypervisor and its management VM).

A repeated step of the action finds the event already tagged `impact_ci_id` (and
`impact_on_id`) and refreshes the report by those IDs, without looking anything up again or
adding tags; the tags keep the blast radius as it was when the problem opened. An event the
webhook couldn't place has no `impact_ci_id`, so each repeat looks it up again (and tags it once
the CI exists in ngcdb).

## A service or a port on one host

A stopped service is not the host failing, nor the whole application if that runs elsewhere
too. Tag the trigger `ngcdb_service` with the service's name as the host has it: in a service
discovery's trigger prototype the discovery macro (`{#SERVICE.NAME}` on Windows, `{#UNIT.NAME}`
for systemd), in a hand-made trigger the name itself (`MSSQLSERVER`, `nginx.service`; the
webhook also tries a unit's name without `.service`). Give it the action's tag condition too.

ngcdb then looks for the application (component) deployed on that host that has the name among
its `services` or `processes`, or is called that. It counts as down on that host only: degraded
while it runs on another, down if that was the last one (a host or service reported earlier
counts), and the services that depend on it follow. The event gets `impact_ci`
`application/postgres` and `impact_on` `vm/db01`. A name no application there goes by gives an
`impact_error` naming the host, and nothing is held: list the service on its component in ngcdb
(*New component* fills `services` from the host's list), or leave the tag off triggers for
services that don't matter. The host is never reported instead.

A closed port (`ngcdb_port`) works the same way through the endpoint: the application that
exposes it counts as down on the host it listens on. A port no application exposes affects
nothing.

**Don't let a service trigger through without one of these tags**: the webhook takes every
other problem the action passes for the whole host being down. Zabbix's application templates
may tag their "service is down" triggers `scope: availability` like the host's own.

## Setup

1. **A token** for Zabbix, which may only report for its source and ask for impact:

   ```
   ngcdb token create -name zabbix -scopes report -source zabbix
   ```

   (A read token is enough for the webhook alone, with `ngcdb_source` empty.)

2. **The media type** (*Alerts → Media types → Create media type*):
   - Type *Webhook*, name `ngcdb impact`.
   - Script: the contents of `ngcdb-impact.js`.
   - Parameters:

     | Name | Value |
     |---|---|
     | `ngcdb_url` | `https://ngcdb.example.local` |
     | `ngcdb_token` | the token from step 1 |
     | `ngcdb_source` | `zabbix` (the token's source); empty to only ask |
     | `event_id` | `{EVENT.ID}` |
     | `event_value` | `{EVENT.VALUE}` |
     | `event_source` | `{EVENT.SOURCE}` |
     | `host` | `{HOST.HOST}` |
     | `host_ip` | `{HOST.IP}` |
     | `ngcdb_type` | `{EVENT.TAGS.ngcdb_type}` |
     | `ngcdb_port` | `{EVENT.TAGS.ngcdb_port}` |
     | `ngcdb_service` | `{EVENT.TAGS.ngcdb_service}` |
     | `ci_id` | `{EVENT.TAGS.impact_ci_id}` (with another `tag_prefix`, that prefix's `ci_id` tag) |
     | `on_id` | `{EVENT.TAGS.impact_on_id}` (likewise) |
     | `tag_prefix` | empty for `impact_` |
     | `max_named` | empty for 10 |
     | `per_service_tags` | empty for a tag per named CI (`impact_service:payments`); `off` for only the combined tags |
     | `http_proxy` | empty, or a proxy URL |

     For a tag the event doesn't have, Zabbix passes the unresolved macro or `*UNKNOWN*`
     (depending on the version); the script treats both as empty.
   - Tick *Process tags*.
   - Optional: tick *Include event menu entry*, name `ngcdb: {EVENT.TAGS.impact_ci}`, URL
     `https://ngcdb.example.local/#/cis/{EVENT.TAGS.impact_ci_id}`. The entry shows only
     when ngcdb found the CI.
   - Message templates: *Problem* and *Problem recovery* (the script ignores the text).

3. **A user** with this media type (*Send to* is required but unused; put `ngcdb`).
   Zabbix advises against using a tag-processing webhook to notify several users, so
   keep it to this one.

4. **A trigger action of its own** for ngcdb (*Alerts → Actions → Trigger actions*), next to
   the actions that notify people, which stay as they are. ngcdb takes every problem this
   action passes for its host being down, so limit it to availability problems with a tag
   condition: `scope` equals `availability` (Zabbix's own templates tag "Zabbix agent is not
   available", "Unavailable by ICMP ping" and the like so; tag your own host-down triggers
   the same way). Not a severity condition: a full disk at *Warning* is not the host down.
   - **Operations**: send to the user from step 3, **steps 1 to 0** (0 repeats it until the
     problem resolves), with the action's *Default operation step duration* at `1h`. The
     first step reports the problem and tags the event; each repeat refreshes the report, so
     a long outage stays held past the lease.
   - **Recovery operations**: send to the same user. This clears the report, also when a
     problem is closed by hand.
   - Keep *Pause operations for suppressed problems* on (the default).

   The step duration must be well under the lease (`NGCDB_FAILURE_LEASE`, 24h by default). If
   a recovery is ever lost (ngcdb unreachable through every retry of the alert), the report
   stays until the lease runs out: lower the lease (`NGCDB_FAILURE_LEASE=3h` with an hourly
   repeat) to shorten that, or add the resync below.

Maintenance: with *Pause operations for suppressed problems* on, a host that goes into
maintenance isn't reported, and a problem already held when maintenance starts stops being
refreshed and expires with the lease (the resync clears it at once).

## Optional: the resync item

[`ngcdb-resync.js`](ngcdb-resync.js) is a Script item that sends ngcdb the whole set of open
problems every few minutes (`PUT /api/failures/{source}`), so a lost recovery or a problem
suppressed by maintenance is cleared within minutes instead of at the lease. It needs a Zabbix
API token and must select exactly the problems the action reports, by one tag: it can't follow
an action that filters on severity or host groups. Most setups don't need it.

- On the *Zabbix server* host (the server polls it; on a host monitored by a proxy the proxy
  runs it and must reach both URLs): type *Script*, key `ngcdb.resync`, type of information
  *Text*, update interval `5m`, the script's contents.
- Parameters:

  | Name | Value |
  |---|---|
  | `zabbix_url` | `http://localhost/api_jsonrpc.php` (the frontend's API, as the server reaches it) |
  | `zabbix_token` | a Zabbix API token of a user that can read the reported hosts' problems |
  | `zabbix_auth` | empty (`Authorization` header, Zabbix 6.4 and later), or `body` for 6.0 and 6.2 |
  | `ngcdb_url`, `ngcdb_token`, `ngcdb_source` | as for the media type |
  | `problem_tag`, `problem_tag_value` | the action's tag condition: `scope`, `availability` |
  | `tag_prefix` | as for the media type |

- Its value reads `held=2 added=0 refreshed=2 cleared=0 unresolved=0`. Add a trigger on
  `nodata(/host/ngcdb.resync,30m)=1` to hear when it stops.

It names each open problem by its `impact_ci_id` tag (with `impact_on_id`), else by
`ngcdb_service` on the host's name, else by the endpoint on the host's main interface (agent
interface first) and `ngcdb_port`, else by host name. A problem it can't name is counted as
`unresolved` and not held. If it selects fewer problems than the action reports, it clears
failures the webhook reported; if more, it holds failures that aren't availability.

## Monitoring ngcdb itself

Separate from the webhook: Zabbix watching the ngcdb server. Two ways, use either or both
(docs/deploy.md, "Monitoring ngcdb", has the server's settings).

### Zabbix 8 APM (OpenTelemetry)

Zabbix 8.0 takes OpenTelemetry over OTLP/gRPC on a proxy's APM collector. On a proxy that
ngcdb can reach, in `zabbix_proxy.conf`:

```ini
StartAPMCollector=1
APMListenPort=4317
```

(and the ClickHouse storage the proxy's APM needs; see Zabbix's own manual). Then in ngcdb's
`.env`:

```sh
OTEL_EXPORTER_OTLP_ENDPOINT=http://zabbix-proxy.example.local:4317
OTEL_TRACES_SAMPLER=parentbased_traceidratio
OTEL_TRACES_SAMPLER_ARG=0.1
```

and `docker compose up -d`; the server's start-up log line says `telemetry ...
otlp=traces,metrics,logs`. (Compose passes only the variables `docker-compose.yml` lists, so
a compose file from before v0.1.53 sends nothing: `otlp=none`.) ngcdb sends as service
`ngcdb`:

- **APM → Traces**: one trace per API request (sampled as above), named by its route
  (`GET /api/cis/{id}`, `POST /api/ingest/{source}`), with the method, path and client
  (`user_agent.original`, `ngcdb-agent/v0.1.53` for an agent). Its child spans are the SQL
  statements that took 5 ms or more, or failed; `ngcdb.db.statements` and
  `ngcdb.db.duration` on the request count all of them. An ingest run also has
  `ngcdb.ingest.source`, `.scope` (the agent's host), `.status` and its item counts, so
  filtering `POST /api/ingest/{source}` by `user_agent.original` shows which hosts still
  run an old agent.
- **APM → Metrics**: the metrics below, every minute, by their OpenTelemetry names.
- **APM → Logs**: the server's log lines, each with its request's trace ID. The collector has no sender authentication of its own:
let only ngcdb's host reach port 4317, or put TLS in front (`https://` in the endpoint,
`OTEL_EXPORTER_OTLP_CERTIFICATE` for a private CA).

### Prometheus text at /metrics

Without APM, or on an older Zabbix: an HTTP agent item reads `GET /metrics` (no token; scrape
the server's port directly, as the TLS proxy should not publish it), and dependent items pick
lines with *Prometheus pattern* preprocessing:

| Item | Key and preprocessing |
|---|---|
| master | HTTP agent, `http://ngcdb.example.local:8080/metrics`, every 1m, history 0 |
| last good run of a source, seconds ago | `ngcdb_ingest_last_success_age_seconds{ngcdb_ingest_source="agent"}` |
| failed ingest runs | `ngcdb_ingest_runs_total{ngcdb_ingest_status="failed"}`, *sum*, then *Change per second* |
| server errors | `http_server_request_duration_seconds_count{http_response_status_code=~"5.."}`, *sum*, *Change per second* |
| connections in use | `db_client_connection_count{db_client_connection_state="used"}` |
| waits for a connection | `ngcdb_db_pool_acquires_total{ngcdb_db_pool_waited="true"}`, *Change per second* |
| version | `ngcdb_build_info` with output label `version` |

A discovery rule with *Prometheus to JSON* on `ngcdb_ingest_last_success_age_seconds` gives
one item per source. Triggers worth having: a source's last good run older than three of its
intervals (`last(...)>3*3600` for an hourly collector), any failed runs, 5xx above zero for
5 minutes, waits for a connection that keep rising.

| Metric (Prometheus name) | Labels | What |
|---|---|---|
| `http_server_request_duration_seconds` | `http_request_method`, `http_route`, `http_response_status_code` | API requests (histogram) |
| `ngcdb_ingest_runs_total` | `ngcdb_ingest_source`, `_mode`, `_status` | finished runs |
| `ngcdb_ingest_run_duration_seconds` | the same | run time (histogram) |
| `ngcdb_ingest_items_total` | `ngcdb_ingest_source`, `ngcdb_ingest_result` | items created, updated, unchanged, skipped, failed |
| `ngcdb_ingest_last_success_age_seconds` | `ngcdb_ingest_source` | since the last succeeded or partial run |
| `ngcdb_failure_reports_total` | `ngcdb_failure_source`, `ngcdb_failure_outcome` | reports added, refreshed, cleared |
| `ngcdb_failure_storms_total` | `ngcdb_failure_source` | reports answered without impact (storm guard) |
| `db_client_connection_count`, `db_client_connection_max` | `db_client_connection_state` | the database pool |
| `ngcdb_db_pool_acquires_total`, `ngcdb_db_pool_acquire_duration_seconds_total` | `ngcdb_db_pool_waited` | connection checkouts, and the time spent waiting |
| `ngcdb_build_info` | `version`, `commit` | always 1 |

Over OTLP the names are the OpenTelemetry ones (`ngcdb.ingest.runs`, `http.server.request.duration`,
…) with the same attributes. The names are experimental (docs/api-contract.md).

## Errors and retries

A network error, a 5xx, 401 or 403 makes the alert or the item fail, and Zabbix retries the
alert as the media type's attempts say. A host ngcdb doesn't know is not an error: the event
gets `impact_error`, and nothing is held.

## Limits

- One request per problem. When a proxy or a site link goes, hundreds of problems can open
  in a minute; past `NGCDB_FAILURE_STORM` new reports a minute from the source (default 60,
  0 turns it off) ngcdb still holds each failure but skips its impact answer, and the event
  gets `impact_storm` instead of the counts. A busy day with many problems spread over hours
  is not a storm. The held failures still count in later answers and in What if….
- With the resync, a problem that opens while it runs (after it read Zabbix, before it wrote to
  ngcdb) is cleared by that resync and held again by the next one.
- A service on one host is found only through an application `deployed_on` that host itself,
  not one deployed on a cluster the host is a node of (a failover cluster instance).
- Written for the webhook and script item API (`HttpRequest`, `Zabbix.log`, *Process tags*) of
  Zabbix 6.0 and later. Tested against a real ngcdb with the Zabbix API mocked, not yet
  inside a running Zabbix.
- The APM export works with Zabbix 8.0's APM collector on a proxy (traces, metrics and logs
  arrive). The `/metrics` items above are not yet tried inside a running Zabbix.
