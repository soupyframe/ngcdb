# ngcdb-mcp

`ngcdb-mcp` is a [Model Context Protocol](https://modelcontextprotocol.io)
server for ngcdb. With it, an assistant such as Claude Code, Claude Desktop or
any other MCP client can ask ngcdb the questions people ask it: what a failure
of `hv-01` takes down, what changed near `app01` before an alert, how two CIs
are connected, which hosts still run an old `openssl`, who uses `192.0.2.11`,
and which CIs fail a policy.

The tools a token gets follow its scopes. A `read` token gets the read
tools, each a GET on the REST API. A token with the `write` scope also gets
three write tools, so an assistant can record what a person asks it to:
`create_ci`, `update_ci` and `relate_cis` (see [Writes](#writes)). There are
two ways to connect, with the same tools and answers:

- **Over HTTP, to the server itself:** `ngcdb serve` serves the tools at
  `/mcp` (streamable HTTP). Nothing to install; the client needs the URL
  and a token. See [Connecting over HTTP](#connecting-over-http).
- **Over stdio, with this binary:** the client starts `ngcdb-mcp` as a
  subprocess, and it asks the server's REST API like `ngcdbctl` does. For
  clients that only start local servers (Claude Desktop's config file).

## Connecting over HTTP

The endpoint is `https://<your ngcdb>/mcp`, and every request carries a
bearer token with the `read` scope (`Authorization: Bearer ngcdb_…`); a
missing or invalid token is a 401, a token that can't read (ingest, enrol,
report, scan) a 403. Each tool call is answered by the server's own REST
handlers with that token, so an assistant sees exactly what the token may
read, or write, over the API (admin-only history stays admin-only), and
each call is logged like any API request. The endpoint keeps no session, so it works
behind a load balancer across replicas.

Make a read-only token (step 1 below), then, for Claude Code:

```bash
claude mcp add --transport http ngcdb https://ngcdb.example.com/mcp --header "Authorization: Bearer ngcdb_…"
```

For clients configured with JSON that take a URL and headers (VS Code's
`.vscode/mcp.json` uses `"servers"` and `"type": "http"`; others
`"mcpServers"`):

```json
{
  "mcpServers": {
    "ngcdb": {
      "type": "http",
      "url": "https://ngcdb.example.com/mcp",
      "headers": { "Authorization": "Bearer ngcdb_…" }
    }
  }
}
```

There is no OAuth sign-in (not planned for 1.0), which claude.ai's and
Claude Desktop's custom connectors expect for a remote server. Use the
binary over stdio there.

## Setting it up over stdio

1. Make a read-only token for the assistant, in the web UI (**Tokens**) or on
   the server:

   ```bash
   ngcdb token create -name assistant -scopes read -expires 720h
   ```

2. Install the binary: `ngcdb-mcp_<version>_<os>_<arch>` from a release, or
   `go install github.com/soupyframe/ngcdb/cmd/ngcdb-mcp@latest`.

3. Register it with the client. For Claude Code:

   ```bash
   claude mcp add ngcdb -e NGCDB_URL=https://ngcdb.example.com -e NGCDB_TOKEN=ngcdb_… -- ngcdb-mcp
   ```

   For Claude Desktop and other clients that read a JSON config:

   ```json
   {
     "mcpServers": {
       "ngcdb": {
         "command": "ngcdb-mcp",
         "env": { "NGCDB_URL": "https://ngcdb.example.com", "NGCDB_TOKEN": "ngcdb_…" }
       }
     }
   }
   ```

The server and token come from `-url` / `-token` or `NGCDB_URL` / `NGCDB_TOKEN`
(default URL `http://localhost:8080`). At start it asks `GET /api/me`, so a
wrong URL or token fails at once rather than on the first question. If the
token can write, it says on stderr that it serves the write tools too.

## Tools

| Tool | Asks | What it is for |
|---|---|---|
| `describe_types` | `GET /api/types`, `/api/relationship-types` | the types with their attribute names, and the relationship types. The assistant reads this first so it can write filters. `type` gives one type's full definition, `properties` every attribute's JSON type, enum and description (large) |
| `find_cis` | `GET /api/cis` | search by type, name, status, tag and filters (`[kind.]key:op[:value]`, `rel.<name>:…`, `pkg.<name>:…`, `seen.<source>:…`), drift, sort. A page of CIs, compact (effective values, drift keys), 50 unless asked for more (at most 500), with `count` and `truncated` (and the next offset) so a cut list is never taken for all of them; `full` returns the server's objects |
| `count_cis` | `GET /api/cis?count=true` | how many CIs match the same filters, in total, by type and by status: "how many VMs" in one call |
| `get_ci` | `GET /api/cis/{id}?relationships=true` | one CI with every source's values, its drift and its links |
| `ci_history`, `ci_config`, `ci_packages` | `/api/cis/{id}/history`, `/config`, `/packages` | its change_log, its rendered Ansible vars with provenance, its packages |
| `impact` | `GET /api/impact` | what a failure reaches, by `ci` or as a monitoring system names it (`name`, `address`, `type`, `match`, `on_*`) |
| `path` | `GET /api/path` | how two CIs are connected |
| `changes_near` | `GET /api/changes` | what changed upstream of and next to some CIs in a window |
| `compliance`, `list_policies` | `GET /api/compliance`, `/api/cis/{id}/compliance`, `/api/policies` | failing CIs and why, and the policy definitions |
| `find_packages` | `GET /api/packages` | which CIs run a package, by name and version range |
| `resolve_ip`, `list_prefixes`, `prefix_usage`, `free_addresses`, `free_subnets`, `list_vlans`, `list_ip_addresses`, `list_ip_ranges` | `/api/resolve`, `/api/prefixes…`, `/api/vlans`, `/api/ip-addresses`, `/api/ip-ranges` | IPAM. `free_addresses` and `free_subnets` only list; they allocate nothing |
| `edge_drift` | `GET /api/edge-drift` | dependencies that traffic shows but nobody declared, and declared ones nothing confirms |
| `audit_log` | `GET /api/audit-log` | every change, by actor, entity, op, source and time |
| `ingest_runs` | `GET /api/ingest-runs` | collector runs and their errors |
| `reported_failures` | `GET /api/failures` | what monitoring systems report as down |

With a token that can write (`write` or `admin` scope), also:

| Tool | Calls | What it does |
|---|---|---|
| `create_ci` | `POST /api/cis` | a new CI with intended values, `planned` unless told otherwise (a collector that reports it later makes it `active`). Refused when a CI of the type already has that name (not counting retired ones), unless `allow_duplicate` |
| `update_ci` | `PATCH /api/cis` (one change) | a CI's name, status, owner, tags or intended values (only the keys given), in one transaction |
| `relate_cis` | `POST /api/relationships` | an intended relationship between two CIs, with its attributes; one already declared is answered `unchanged` |

A server error, such as a filter that doesn't parse or a name that matches no
CI, comes back as a tool error with the server's message and details, so the
assistant can correct itself. An answer larger than 8 MiB is refused with a
hint to narrow the question.

## Writes

The write tools are for "add the new web servers", "app03 now runs on
hv-02", "mark db01 retired": a person asks, the assistant does it.

- **Only a token that can write sees them.** `/mcp` and `ngcdb-mcp` list them
  for a token with the `write` scope only, and the server checks every
  write as it does for the UI: the schema (types, enums, formats), the
  relationship's end types and cardinality, and the token.
- **Intended values only.** Observed values are what collectors saw; an
  assistant never writes them, and there is no delete tool (`update_ci`
  can set status `retired`, which is how ngcdb removes a CI anyway).
- **Every write is in the change log** with the token as the actor
  (`token:<name>`) and source `mcp`, so the audit log (`source=mcp`) lists
  everything assistants changed, and a CI's history shows it.
- **The client asks first.** The write tools are not marked read-only
  (`update_ci` is marked destructive, as it overwrites values), so clients
  such as Claude Code and VS Code ask before each call unless told to
  trust them.
- **One token per person.** There is no sign-in over MCP (OAuth), so the
  change log names the token, not the person who asked. Give each person
  their own write token (`ngcdb token create -name alice-assistant -scopes
  read,write -expires 720h`) so it says who.

## Tests

`go test ./internal/mcptools` checks each tool against a fake API: that it maps
its arguments to the right parameters, that the read tools send only GETs
and the write tools only appear with a write token and send what they
should, and that server errors reach the assistant (they live in
`internal/mcptools`, which both transports use). `go test -tags=integration
-run TestMCP ./internal/api` asks a real server with a read token and a write
token, through the tools both at `/mcp` over HTTP and as this binary does,
checks the writes in the change log, and checks who the endpoint lets in.
