# ngcdb web UI

Static files embedded in the server binary (`ui.go`, `go:embed`) and served at
`/` by `ngcdb serve`; the API stays under `/api`. The whole UI, shell and
pages, is React and TypeScript in [`web/`](../web/README.md), built into
`react/ngcdb-react.js`.
That file is committed, so the Go build still needs no Node. Here are only
`index.html` (loads the bundle into `#root`), `theme.js` (applies a saved
theme before first paint) and `style.css` (the "clean console" skin: the
tokens at the top set every colour, font and spacing value, and dark mode
is the same tokens redefined). After changing `web/src`, run `npm ci && npm
run build` in `web/`; CI fails if the committed bundle doesn't match.

## How it works

- `ui.With(apiHandler)` serves GET/HEAD for `/` and embedded files only; every
  other request, including all of `/api`, `/healthz` and unknown paths, goes to
  the API unchanged.
- The shell carries no data. People sign in through the server's provider when
  it has one (`GET /auth/config`), which leaves an HttpOnly session cookie, or
  paste an API token, kept in `sessionStorage` (per tab, cleared when the tab
  closes) and sent as `Authorization: Bearer …`; a tab with a token doesn't send
  the cookie. Each person uses their own sign-in or token (made on the Tokens
  page, or with `ngcdb token create -name <you>`). With only the `read` scope
  (the reader role) they can browse, and writes are refused with a message saying so.
- Routing is hash-based: `#/cis`, `#/cis?type=vm&status=stale&drift=1&q=web&cols=environment,memory_mb&sort=-memory_mb`,
  `#/cis/<id>` (`?at=history` and the like open it at a section),
  `#/cis/<id>/edit`, `#/cis/new?type=<t>[&from=<id>&link=<rel>&dir=out|in]`, `#/ipam/prefixes`, `#/ipam/vlans`,
  `#/ipam/prefixes/new?vlan=<id>&site=`, `#/ipam/prefixes/<id>/edit`, `#/ipam/vlans/new`, `#/ipam/vlans/<id>/edit`,
  `#/ipam/addresses`, `#/ipam/addresses/new?address=|prefix=<id>`,
  `#/ipam/addresses/<id>/edit`, `#/ipam/resolve?ip=<address>`,
  `#/packages?name=openssl&op=lt&version=3.0.14`, `#/contexts`,
  `#/contexts/<name>?ci=<id>`, `#/contexts/<name>/edit`, `#/contexts/new`,
  `#/ingest?status=failed`, `#/audit?entity=&entity_id=&op=&actor=&source=&since=&until=`, `#/compliance`, `#/compliance?view=cis`, `#/compliance/new[?from=<name>]`,
  `#/compliance/new?restore=<name>`, `#/compliance/<name>/edit`, `#/types`, `#/types/<name>`, `#/tokens?status=&access=`, `#/tokens/new`, `#/hosts/new`, `#/account`. On a list, `sel=<id>`
  is the selected row and `q=` the filter, so a view can be shared.
- Nothing is type-specific. Pages are generated from each type's
  `attribute_schema` (JSON Schema, local `$ref`s resolved) and the
  `x-ngcdb-kinds`, `x-ngcdb-observed-as` and `x-ngcdb-compare` extensions, so a
  type or field added with `ngcdbctl schema apply` shows up on the next page load,
  in the pages and in the forms. Enum values show their `x-ngcdb-labels`
  display name (with the stored value beside it) in pages, dropdowns and
  checkboxes.

## Layout: an explorer

The UI is built for looking things up quickly, so most of it needs no page
change:

- **Two-tier menu** (wireframe "B. Clean console"): an icon rail of areas
  (CIs, What if…, IPAM, Compliance, Ingest runs, Types and contexts, Audit log, and
  Tokens with the `admin` scope; account, theme and sign-out at the foot), then a list for the chosen area. The CIs list
  has every CI type with its count, "Needs attention" (CIs with drift, stale
  CIs, CIs that fail a compliance policy) and Packages; IPAM and Types and
  contexts list their pages. Areas whose page filters itself have no list,
  so the page gets the width. Under 760px the rail becomes a bar along the
  top and the list a strip under it.
- **List and preview pane:** selecting a row shows it in the pane beside the
  list: a CI's drift, attribute values and relationships, a prefix's usage, an
  address resolved, an ingest run's counts, failed items and unknown dependencies, a context's data, a change's diff.
  `j`/`k` or the arrow keys move the selection, `Enter` (or a double click)
  opens the row's own page. Under 900px the pane covers the list until closed.
- **Header:** the search box, and the shortcuts (`/`, `j`/`k`, `Enter`) on
  the right. The shortcuts are hidden under 1100px.
- **Look:** "clean console": a sans-serif UI with monospace for names,
  values and addresses, white cards with rounded corners, one blue accent,
  the selected row tinted. Every colour is a
  token at the top of `style.css`; the relationship column uses the same
  tokens. Fonts come from the system (JetBrains Mono or Cascadia Mono if
  installed, else the platform monospace); nothing is loaded from a CDN.
- **One search box** (`/` focuses it) over CI names, owners, tags and every
  attribute value, type and context names. Something that looks like an IP
  address offers "Resolve", and any text can be looked up as a package name.
- **One snapshot of the CIs** (`GET /api/cis?limit=5000`) feeds the menu
  counts, the search and the CI list. It is kept for a minute and dropped after
  a write made here. Past 5000 CIs the counts are left out and a list narrowed
  by type or status asks the server instead; search then covers the first 5000
  only (a server-side search is the fix when that matters).

## Compliance

`#/compliance` shows the compliance policies evaluated by the server when the
page loads (`GET /api/compliance`). ngcdb is the source of truth for policies
(unlike types and contexts, which are YAML in Git), so they are written here.
Two views:

- **Policies:** each with how many CIs it checked, passed and failed; the
  preview has what it covers (selector), what it requires, and every failing
  CI with the requirement it fails and the value compared, rendered as the
  type's schema says (times, enum labels). "Failing only" hides the rest.
- **Failing CIs:** one row per CI that fails at least one policy, with the
  policies it fails.

**New policy** (and **Edit**, **Duplicate**, **Delete** in a policy's preview)
opens a guided editor, so nobody has to learn the filter language:

1. A name and description.
2. Which CIs it checks: a CI type, statuses, and "only CIs where…" conditions.
3. What each must have: requirement rows.

Each condition row picks an attribute or relationship the chosen type has
(from its schema and the relationship types), which value to compare (best,
intended or observed), and a comparison worded for the attribute: an enum is
a drop-down with its labels, a date-time is "26 hours ago" or "from now", a
relationship is "has at least one", a count or a linked CI's name, an
installed package (typed name) "is installed" or "version is at least". The
filter text shows under each row, and "as text" edits a row as a filter
instead. Beside the form, a sentence says what the policy does in words, a
preview (`POST /api/compliance/preview`, nothing stored) shows how many CIs it
would check, pass and fail and why each fails, and the policy as YAML can be
copied (what `ngcdbctl policy apply` reads, to copy a policy to another
server). The server's refusals (a typo in a key, a value outside an enum) show
in the preview before saving. Saving is `PUT /api/policies/{name}` with source
`ui`; a new policy never overwrites one of the same name.

Every policy has a **History** (in its preview and on its edit page,
`GET /api/policies/{name}/history`), which follows the name across a delete
and restore. **Deleted policies** under the list (`GET /api/policies?deleted=true`)
shows each deleted policy whose name is free, with who deleted it and when;
**Restore…** opens it in the editor (`#/compliance/new?restore=<name>`) with
its last definition and the preview, so it is checked against the types as
they are now before it is saved again.

Each CI page has a **Compliance** section (`GET /api/cis/{id}/compliance`,
`?at=compliance` opens the page there): pass or fail for every policy that
covers the CI. The CIs menu's "Non-compliant" count is the number of CIs that
fail anything, refreshed with the other cached data.

## Applying schema files

Types are not edited here: they are YAML in Git. When the server has a schema
directory (`NGCDB_SCHEMA_DIR`), the Types page shows a **Schema files** card:
each CI type and relationship type in the files that is new or changed (with
its diff), the types on the server that the files do not mention (left as
they are), **Apply** (write scope; the same upserts as `ngcdbctl schema
apply`, logged with source `schema-dir`) and **Check for updates**. A new
type shows up in the CIs menu and in "New CI" as soon as it is applied. The
card is hidden when the server has no schema directory.

## Editing

The UI edits what people own and leaves the rest to collectors:

- **IPAM:** VLANs, prefixes, ranges and address records are created,
  edited and deleted here; ngcdb is their source of truth, and `ngcdbctl ipam export` backs VLANs, prefixes and ranges
  up as YAML. Allocate takes a prefix's next free address (the server picks
  it, under a lock, on save), or the free address picked on the prefix's
  address map; a free child subnet opens the prefix form filled in.
- **CI fields** (name, status, owner, tags) and **intended values**. Observed
  values and observed relationships stay read-only. Retiring is a button with a
  confirmation; nothing is deleted.
- **Forms come from the schema.** Each property that allows intended values gets
  a widget chosen from its JSON Schema: `enum` → select, `boolean` → select,
  `integer`/`number` → number input, `string` → text (email, URL and date
  inputs for those formats), an array of scalars → one item per line
  (checkboxes for an `enum` of items), an object whose properties are all
  listed and simple → a field per property, anything else → a
  JSON editor. An empty field means "no value".
- **The server validates.** The form also checks each value against
  its schema as you type (type, enum, pattern, lengths, ranges, item counts,
  common formats, required keys of a nested object), as a hint that doesn't
  block saving. Every value is
  checked by the API against the full schema, and its errors (`key: message`)
  are shown on the field they name (a nested object's on its own field).
- **Writes use source `ui`**, so the change log shows what was done here. An
  edit sends changed values in one `POST /api/cis/{id}/attributes` (a rejected
  batch writes nothing), then deletes cleared values (from the source that set
  them), then one `PATCH` for the CI fields. Those are separate requests, so a
  later step can fail after an earlier one succeeded; the error says so.
- **Impact** (a section on each CI page, `?at=impact`): what a failure or
  change of the CI affects (`GET /api/cis/{id}/impact`), down or degraded as
  each relationship type's impact rule says, with the hops and the edge each
  CI was reached through, counts by type and the owners; it can follow all
  edges or only intended or observed ones. Below it, a path finder shows the
  shortest chain of relationships to any other CI (`GET /api/path`).
- **Recent changes nearby** (a section on each CI page, `?at=changes`): the
  change log of the CIs around this one (`GET /api/cis/{id}/changes`): what
  could affect it by the impact rules (upstream) and its direct neighbours
  (linked), over the last hour, day, week or 30 days, or every CI within 3
  hops ("any link"). One collapsed row per change (time, operation, the
  nearby CI and how it is reached) opens to who made it, through which
  source, and the diff. Changes that touch only this CI are left to its
  History section. `?at=changes&until=<time>&since=<duration>` opens it on
  an alert's window.
- **Relationships:** "Add a relationship" offers each relationship type that
  allows this CI's type at either end, lists candidate CIs of the other end's
  types, and builds edge-attribute fields from the relationship type's schema.
  Only intended relationships have a Remove button. An intended edge whose
  relationship type has an `x-ngcdb-impact-mode` attribute (`depends_on`)
  has an Impact drop-down in the table: the type's default, or one of the
  enum's values by its label ("Hard dependency"). It saves on change
  (`PATCH /api/relationships/{id}`, the edge's other attributes kept).
- **Config contexts:** list (in merge order), create, edit and delete. The form
  says that contexts are kept in Git (`ngcdbctl context diff` shows UI edits). It
  has a name, description, scope kind and value (a CI picker for the
  `instance` scope; for an `attribute` scope, the attribute name with suggestions from
  the types; for attribute scopes, the values the types' enums allow, with
  their labels), weight and the data as a JSON object; the server validates it. A
  context's page renders the config of a chosen CI (`GET /api/cis/{id}/config`)
  with the layer that set each variable, and highlights the rows this context
  set, or says that its scope doesn't match. Matching and merging happen on the
  server only. Each CI page has the same rendered config, opened on demand,
  and a link to add a context scoped to that CI.
- All DOM is built with `createElement`/`textContent`, never from HTML strings.
  The CSP (`ui.go`) allows only same-origin scripts and API calls.
- Light and dark themes follow the OS, and the toggle pins one (`localStorage`).
  Tables collapse to one card per row under 700px.

## Pages

| Page | Endpoints |
|---|---|
| Overview (`#/`, the landing page): a tile per CI type with its count (and how many drift, are stale or retired), and tiles for drifting, stale and non-compliant CIs; each opens its list | `GET /api/cis?limit=5000` (shared snapshot), `/api/types`, `/api/compliance` |
| Types: list, and per type an attribute table (type, kinds, drift rule, constraints) plus the relationship types that use it | `GET /api/types`, `/api/types/{name}`, `/api/relationship-types` |
| CIs: per type (environment as the second column when the type has one, identity keys as columns), a status dropdown and a drift filter, filter over name, owner, tags and attribute values; a column chooser (CI fields and attributes), sorting by any column and CSV export, the view in the URL and kept per type in the browser; tick rows to bulk edit owner, tags and intended values with a preview (`PATCH /api/cis`, all or nothing); the preview pane adds the selected CI's relationships as a column of direct links (what can break it above, what it can break below, no impact last; groups of more than 6 fold into "+N more"), in a third pane right of the preview from 1800px wide (so the list keeps about 800px), else at the end of the preview | `GET /api/cis?limit=5000` (shared snapshot), `GET /api/cis/{id}/relationships`, `/api/relationship-types` |
| CI detail: owner, tags, current observed links (runs on, held by), times and a short ID with a copy button on one strip under the name; tiles for drift, compliance and relationships (drift and compliance open their panel: drift with array values diffed as sets, the policies with what fails); intended and observed columns with source and time, other sources; for a type with `x-ngcdb-placed-via` (a component), "Running on its hosts": per host it is placed on, the host's services whose process it is known by, with ports, package and that package's version (else the executable's), and a notice when a package's version differs between hosts; relationships as a column of direct links (what can break it above the CI, what it can break below, by each relationship type's impact rule; groups of more than 12 fold) in a pane on the right that stays in view while the page scrolls (from 1200px wide; narrower, above the relationship table), rendered config, packages (opened on demand); history as collapsed rows that open to the field-level diff, with bursts by one actor and source within 5 minutes folded into one row, filters by source, kind of change and text, 25 rows at a time; Edit, Retire, add and remove intended relationships | `GET /api/cis/{id}`, `/relationships`, `/packages`, `/history`, plus one `GET /api/cis/{id}` per neighbour for names; `DELETE /api/cis/{id}?source=ui`, `POST /api/relationships`, `DELETE /api/relationships/{id}?source=ui` |
| IPAM: prefixes (with how full each is; preview: usage, its ranges, who has each address and the gateway, the next free addresses and an Allocate button, free child subnets of a chosen size), ranges (preview: the prefixes holding it), VLANs (preview: their prefixes), address records, and resolving one address | `GET /api/prefixes`, `/api/prefixes/{id}/usage`, `/api/prefixes/{id}/free`, `/api/prefixes/{id}/free-prefixes`, `/api/ip-ranges`, `/api/vlans`, `/api/ip-addresses`, `/api/resolve?ip=` |
| New / edit / delete prefix (CIDR, status, name, gateway, site, owner, VLAN, description), range (first and last address, DHCP pool or reserved, name, description) or VLAN (VLAN ID, name, site, description) | `POST /api/prefixes`, `PATCH /api/prefixes/{id}`, `DELETE /api/prefixes/{id}?source=ui`, the same under `/api/ip-ranges` and `/api/vlans` |
| A prefix's address map: a block of 256 addresses as a grid coloured by use (free, record by status, CI, seen and unknown, range, gateway, child prefix), its blocks with how full each is, what the picked address is, and allocating a free one in place | `GET /api/prefixes/{id}/map?block=`, `POST /api/prefixes/{id}/allocate` (with `address`) |
| New / edit / delete address record, or allocate in a prefix (record fields and a CI picker with "no CI"); also linked from a resolved address | `POST /api/ip-addresses`, `PATCH /api/ip-addresses/{id}`, `DELETE /api/ip-addresses/{id}?source=ui`, `POST /api/prefixes/{id}/allocate` |
| Packages: which CIs have a package, by name or prefix, version comparison and CI type | `GET /api/packages?name=|name_prefix=&version_lt=…&type=` |
| Ingest runs: newest first, by status; the preview has counts, the rollback error, failed items and unknown dependencies (edges by address that found no single target) | `GET /api/ingest-runs?status=&limit=200` |
| Audit log: every change, newest first, by what it was about, operation, actor, source and time; the preview has the diff, and narrows the list to that object or actor. Changes to tokens, people and sessions need the admin scope | `GET /api/audit-log` |
| Add a host (admin scope): an enrolment token, the commands that install ngcdb-agent with it (Linux, Windows, Ansible), and the hosts that enrolled since with their latest run | `GET /api/me`, `/api/types`, `/api/agent`, `/api/tokens`, `/api/ingest-runs?source=agent`; `POST /api/tokens`, `DELETE /api/tokens/{id}` |
| Your account: who is signed in, with what role or access, and until when | `GET /api/me`, `/auth/config` |
| New / edit CI: CI fields and a form generated from the type's schema. A new CI of a type with `x-ngcdb-placed-via` gets a "Runs on" picker (CIs the relationship allows): the chosen host's observed `services` (ngcdb-agent, Windows) are offered, and picking one or more (several services make one component) fills the name (the first one's display name), the first list-valued `x-ngcdb-name-keys` key other than `name` (their processes), a field named `services` (their names), every field named like one of the services' other keys (`listen_ports` as a union, `product` when they agree) and the host's environment, leaving fields already typed alone (what the picks filled follows them); the placement edge is added on create. Opened from a CI's "Add a relationship" ("New *type* and link it", `?from=&link=&dir=`), it takes that CI's environment and adds that relationship on create | `GET /api/relationship-types`, `GET /api/cis?type=`, `POST /api/cis`, `POST /api/relationships`, `POST /api/cis/{id}/attributes`, `DELETE /api/cis/{id}/attributes/{key}`, `PATCH /api/cis/{id}` |
| Compliance: policies with their results, or the failing CIs; new / edit / duplicate / delete a policy, with a live preview; each policy's history; deleted policies and restore | `GET /api/compliance`, `/api/policies`, `/api/policies?deleted=true`, `/api/policies/{name}`, `/api/policies/{name}/history`, `/api/types`, `/api/relationship-types`; `POST /api/compliance/preview`, `PUT /api/policies/{name}`, `DELETE /api/policies/{name}?source=ui` |
| Config contexts: list in merge order; per context its scope, data, history and the rendered config of a chosen CI; new / edit / delete | `GET /api/config-contexts`, `/api/config-contexts/{name}`, `/history`, `GET /api/cis/{id}/config`, `GET /api/cis?limit=5000` (CI picker); `POST /api/config-contexts`, `PUT /api/config-contexts/{name}`, `DELETE /api/config-contexts/{name}?source=ui` |

## Manual check

Go tests (`go test ./ui/`) cover content types, security headers and that `/api`
routing is unaffected. To check the pages themselves:

```
cp deploy/.env.example deploy/.env    # set values
docker compose -f deploy/docker-compose.yml -f deploy/docker-compose.build.yml up -d --build
export NGCDB_URL=http://localhost:8080 NGCDB_TOKEN=<NGCDB_BOOTSTRAP_TOKEN from deploy/.env>
go run ./cmd/ngcdbctl schema apply schema-packs/infra
scripts/smoke.sh                      # a certificate CI with history
```

Then open http://localhost:8080/, paste the token, and check:

1. **Types** lists `certificate`, `server`, `vm` with versions; `certificate` shows
   `domains`, `challenge` and `environment` as intended-only.
2. **CIs**: the type, status and search filters narrow the list, and the URL
   updates so the view can be shared.
3. **CI detail** for the smoke certificate: the intended values and their
   source are listed, and history shows each write with old → new values.
   For the drift box, write an observed value that differs from an intended
   one on a VM (for example `vcpus`): both rows are marked in the table.
4. Add a type with a new field (`ngcdbctl schema apply my-type.yaml`), write a
   CI of it, and reload: it appears with no UI change.
5. **Editing:** create a `vm` from the CI list's New button with `vcpus: 0`
   and an IP of `bogus`: both fields show the server's error and nothing is
   created. Fix them and create it. Edit a VM a collector reports, set an
   intended `vcpus` that differs: the drift box shows it. Add and remove an
   intended `runs_on` relationship, then Retire: the history shows each
   write `via ui`. With a read-only token, saving shows that the token lacks
   the write scope.
6. **Config contexts:** apply the example contexts
   (`ngcdbctl context apply examples/ansible/contexts`, or create them here), open one and
   choose CIs: rows it set are highlighted, and a CI it doesn't match says so.
   From a CI's "Rendered config", add a context for that CI with data
   `{"ngcdb": 1}`: the data field shows the server's error. Fix it, create it,
   change its scope and weight, then delete it: the context's history (until
   deleted) and the change log show each write `via ui`.
7. **Explorer:** on the CI list press `j` a few times, then `Enter`: the pane
   follows the selection and the CI's page opens. Press `/`, type an address a
   VM reports and press `Enter`: the resolve page names the VM, the prefix and
   the VLAN. Search a package name (`#/packages`), with and without a version
   comparison. Post a snapshot with one invalid item: Ingest runs shows it as
   partial, with the item's error in the pane.
8. Narrow the window below 900px (the preview covers the list), then below
   760px (the rail and the area's list become strips at the top), and
   toggle the theme.
9. **Tokens:** create a read-only token; its secret is shown once and is
   gone after a reload. Sign in with it: there is no Tokens icon, and
   `#/tokens` says the admin scope is needed. Back as the admin, revoke it
   (its History shows both changes `through ui`), then try to revoke your
   own: the last active admin token is refused.
10. Sign out, or paste a wrong token: the sign-in form returns with an error.
11. **Add a host:** on the overview, Add a host, Show the install commands.
    Run the Linux ones on a host with systemd: it appears under "Hosts
    enrolled since", then with its first run; Find its CI finds it. Running
    them again says it is already enrolled. Revoke the token: the commands
    go. Without the admin scope the page says to ask an administrator.
12. **Sign-in** (a server with `NGCDB_OIDC_*` set): open a CI's link signed
    out, sign in with the provider and land on that CI. The person icon
    names you and your role; a reader's edit is refused with a message about
    the role, an admin sees Tokens, and a change's history says
    "By <handle>" (a token's says "By token <name>"). Sign out in one tab and come back to another: it asks
    you to sign in. A reload stays signed out.
13. **Audit log** (the clock icon): it lists what the steps above did, newest
    first. Delete a policy: its rows still name it. Filter by yourself under
    By, by kind and by time; copy the URL to a new tab and see the same.
    Press `j`, and "Only this …" in the preview. Signed in with a read-only
    token, it says that changes to tokens, people and sessions are left out.
