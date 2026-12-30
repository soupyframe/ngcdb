# web: the ngcdb UI in React

The whole UI is React and TypeScript: the shell in `src/shell/` and every page.
The skin is "clean console" (`ui/style.css` tokens).

- **Shell** (`src/shell/`): sign-in (through the server's provider when
  `GET /auth/config` says it has one, an HttpOnly session cookie; or an API
  token, kept in this tab's session storage, which wins over the cookie),
  the two-tier menu (an icon rail of areas, then the
  area's list: CI types with counts, by label, those with no CIs folded
  into "N empty types" and the rest under folding headings by their
  `x-ngcdb-menu-group` (a group opens when you arrive at one of its types;
  this browser remembers what you open), Needs attention, Packages for CIs; the
  IPAM pages; types and contexts; none for What if…, Compliance, Ingest
  runs, Audit log and Tokens, whose pages filter themselves; Tokens shows only with
  the `admin` scope, `GET /api/me`; the account, theme and sign-out icons
  are at the foot), the search box in the header (CIs
  by name then any value, types, contexts, Resolve for an address, a
  package lookup), hash routing (`routes.tsx`), the keys (`/` search,
  `j`/`k` or arrows move, `Enter` opens), the theme toggle and the
  confirmation dialog.

- **Overview** (`#/`; `src/overview/`): Needs attention (CIs that
  drift, are stale or fail a policy, each a link to its list, split by
  type when several types share it; one muted line when nothing does),
  then a tile per CI type that has CIs, most first, with its drifting,
  stale and retired counts. Types with no CIs fold into one line of
  links. Counts come from the shell's CI snapshot (`+` past 5000).
- **Change requests** (`#/change-requests`; `src/cr/`): work planned on
  production. Open ones by default (draft to in progress), or awaiting
  approval, ended, all; a preview that moves one along (submit, approve or
  reject with a note, start, succeeded or failed) with its overlaps,
  CIs and history; a form (`/new[?ci=]`, `/<id>/edit`) with the planned
  window, risk and impact, the manager's email, CIs each with an expected
  outage (a component's parts listed under it, their outage set together), "Check what else they reach" (an impact answer, to add), and
  overlapping changes as you plan. Never deleted: cancelled.
- **Known errors** (`#/known-errors`; `src/known/`): the knowledge base.
  All but retired ones by default, or unresolved (open, workaround),
  retired, all; a wide reading pane (most of the width, the list beside it)
  with the workaround and solution first, the affected CIs and the history; a form
  (`/new[?ci=]`, `/<id>/edit`) with a CI picker. Never deleted: retired.
- **CI finder** (`src/ui/CIFinder.tsx`), shared by those two forms: a
  search with type, environment and status filters, "Add all N", and
  "With its parts…" (`GET /api/cis/{id}/upstream`, a tree to untick).
- **CI page** (`#/cis/<id>`): the head (Edit, Retire, Copy ID), the type's
  facts (`x-ngcdb-facts`), Needs attention (drift, stale, failing
  policies, undeclared dependencies, active known errors, planned or
  in-progress change requests; nothing when all is well), then tabs:
  Overview (set attributes, one value when intended and observed agree;
  unset ones folded; the direct links by impact, soft ones tagged, TCP
  services counted), Relationships (impact drop-down, remove, declare an
  observed dependency), Impact, Changes and More (rendered config,
  packages). Changes shows "This CI" (its history) or "Nearby" (`GET
  /api/cis/{id}/changes`: changes to what could affect it, upstream by the
  impact rules, and to its neighbours, in the last hour/day/week/30 days,
  around its causes or any link; a change touching only this CI stays in
  its history), one row per change that opens to who, through what and
  the diff. The choice is in the URL (`show=nearby`, `since`, `around`);
  an alert's link (`?at=changes&until=…[&since=…]`) opens Nearby on that
  window. `?at=` takes the tab, and the old section names map to it.
  "Add a relationship" opens inline in the Relationships tab
  (`?at=relationships&add=1` opens it directly); Edit opens the CI form.
- **CI form** (`#/cis/new?type=<t>[&from=&link=&dir=]`, `#/cis/<id>/edit`;
  `src/ciform/`): name, status, owner, tags, then one field per property
  that takes intended values (`x-ngcdb-kinds`), chosen from its schema
  (`fields.ts`); editing shows the attributes that have a value and folds
  the unset ones. Values are checked against the schema as you type (a
  hint; the server decides, and its `key: message` errors replace the
  hints on their field). A nested object with simple listed properties
  gets a field each instead of a JSON box. Saving writes one `POST
  /api/cis/{id}/attributes`, then a `DELETE` per cleared value, then one
  `PATCH`, and says how far it got when a later step fails. A new CI of a
  type with `x-ngcdb-placed-via` gets the "Runs on" picker
  (`Placement.tsx`); opened from "New … and link it" it takes the other
  CI's environment and adds the relationship on create. `#/cis/new`
  without a type picks one first.
- **CI list** (`#/cis?type=&status=&drift=1&q=&cols=&sort=&sel=`): the
  CIs matching the filters (all in the URL), from the shell's shared
  snapshot of up to 5000 CIs (`host.cis()`; past that the server narrows
  by type and status), and a preview of the selected one. By default at
  most six columns, chosen by the schema and the rows: name (a link, with
  the owner), environment and the type's own columns (`x-ngcdb-columns`,
  else up to two identity keys) when a listed CI has a value, type when
  the list mixes types, status in a narrow column, drift when a listed CI
  drifts (under the status when it has no column), and when it changed
  (dropped first past six). Columns adds or removes any CI field (`ci.owner`, `ci.tags`, …) or
  attribute of the listed types (those with a value first); a heading
  sorts (ascending, descending, back to by name; numbers as numbers,
  missing values last); Export CSV saves the listed CIs with those
  columns, the ID last. The view (`cols`, `sort`) is in the URL, and the
  browser keeps it per type (`localStorage`), so a type's list opens as it
  was left (`src/cis/table.tsx`). Ticking rows (or all listed) offers
  **Edit them** (`src/cis/BulkEdit.tsx`): set or clear the owner, add or
  remove tags, and set intended values of any attribute every ticked
  type has and allows intended (a scalar is set, a list gets a value
  added or removed), with a per-CI preview of what changes; Apply sends
  one `PATCH /api/cis` (all or nothing). Ticked CIs the filter hides are
  left out. The preview shows
  drift and staleness as Needs attention, the set values (14, then a link
  to the CI page) and the direct links as the CI page's Overview panel
  shows them.
- **Undeclared dependencies** (`#/dependencies?ci=&view=&sel=`;
  `src/dependencies/`, in the menu's Needs attention with a count): the
  pairs the roll-up rules find in observed traffic with no intended edge
  (`GET /api/edge-drift`), services first, each with the chain of edges
  that implies it. Declare (an intended edge, with its impact where the
  type lets one edge set it), Not a dependency (dismissal queue
  `dependency`, with a note), both for ticked rows too. "Declared, not
  seen" lists intended edges nothing confirms (Remove), and the
  connections whose process no component claims; Dismissed lists
  dismissed pairs (Propose again), and apart those the rules no longer
  find (Forget).
- **Types** (`#/types`, `#/types/<name>`): the types, the schema files
  waiting to be applied (one line when there are none), and per type its
  attributes and relationship types.
- **Compliance** (`#/compliance?view=cis&failing=1&q=&sel=`;
  `src/compliance/`): every policy evaluated now, most severe first
  (critical, high, medium, low; a badge each), as a list of policies
  (failing ones tagged, passing ones grey) or of the CIs that fail one
  (those failing the most severe policy first),
  with a preview of the selected one: what it checks and requires in
  words (the filter in a tooltip), each failing CI with the requirements
  it fails and the value compared, Edit, Duplicate, Delete (set apart)
  and its history (loaded when opened, following the name across a
  delete and restore). Deleted policies are folded at the end, each with
  Restore.
- **Policy editor** (`#/compliance/new[?from=|?restore=|?type=]`,
  `#/compliance/<name>/edit`): name, severity, types (chips; none is
  every type) and statuses, then condition rows (which CIs it covers) and
  requirement rows (what each must have), each offered by the types'
  schemas and relationship types or an installed package, worded for the
  schema, or edited as filter text. "or…" on a requirement adds an
  alternative (one of the group must hold: `require_any`). A package row
  suggests the names the covered CIs have (`GET /api/package-names`) and
  warns, with "Did you mean", when none has the exact name typed.
  The server evaluates the unsaved policy as you edit (`POST
  /api/compliance/preview`); its complaints about a filter (422) show on
  that filter's row. A summary in words, the YAML `ngcdbctl policy apply`
  reads, and the history when editing.
- **IPAM** (`src/ipam/`): Prefixes (`#/ipam/prefixes?q=&sel=`, with a
  Used column; the preview has usage, the next free addresses, "Allocate
  next free address", its ranges, "Find a free /N" with each block
  linking to the prefix form filled in (`?cidr=&site=&vlan=&owner=`) and
  the addresses in use, past 20 behind "Show all"), Ranges
  (`#/ipam/ranges`; the preview lists the prefixes holding it; the form at
  `#/ipam/ranges/new[?prefix=<id>]` and `/<id>/edit`), VLANs
  (`#/ipam/vlans`; the preview lists its prefixes, with "New prefix on
  this VLAN"), the prefix and VLAN forms (`#/ipam/prefixes/new`,
  `#/ipam/prefixes/<id>/edit`, `#/ipam/vlans/new`, `#/ipam/vlans/<id>/
  edit`; Edit and Delete are in each preview), Address records
  (`#/ipam/addresses`; the preview has the record with Edit and Delete,
  and what Resolve finds), the record form (`#/ipam/addresses/new
  [?address=&ci=]`, `?prefix=<id>` to allocate, `#/ipam/addresses/<id>/
  edit`; the server's errors show on their field) and Resolve
  (`#/ipam/resolve?ip=`). Each preview has the entity's History, folded
  and loaded when opened. ngcdb is the source of truth for VLANs and
  prefixes too (`ngcdbctl ipam export` backs them up); columns no row
  has a value for are left out. An IP address
  value anywhere (`format: ipv4`/`ipv6`, directly or in `anyOf` branches)
  links to Resolve (`ui/Value.tsx`).
- **Packages** (`#/packages?name=&match=exact&op=&version=&type=`;
  `src/packages/`): which CIs have a package, by name or prefix, at, below
  or above a version (compared on the server the way rpm and dpkg order
  them), optionally of one CI type. A summary line (how many CIs and
  versions), the installs with a preview of the selected CI (the CI
  list's), and a filter past 10 rows. Package, status and source columns
  appear only when the rows differ in them; arch sits beside the version.
- **Config contexts** (`#/contexts`, `#/contexts/<name>[?ci=]`,
  `#/contexts/new[?scope_kind=&scope_key=&scope_value=]`,
  `#/contexts/<name>/edit`; `src/contexts/`): the list in merge order with
  a preview (scope, variable names, the JSON behind Raw); a context's
  page with its scope, weight, variables (nested objects as key–value
  lists), the rendered config of a chosen CI (its own CI for an instance
  scope) with the rows it sets marked, and its history; Edit and Delete.
  The form takes every scope kind (attribute with its key, instance with
  a CI picker), suggests enum values for the matched attribute, checks the
  name, weight and JSON before saving and puts the server's errors on
  their field. Instance scopes show the CI's name, never its ID.


- **Ingest runs** (`#/ingest?status=&q=&sel=`): runs newest first, with a
  preview of the selected one (counts, failed items, unresolved dependencies).
- **Audit log** (`#/audit?entity=&entity_id=&op=&actor=&source=&since=&until=&sel=`):
  every change, newest first (`GET /api/audit-log`), with the diff in the
  preview. The server names the objects, deleted ones included, and an id
  in a diff reads as a name. Filters go to the server; a page has 100
  changes, "Show older changes" adds the next, and a filter that finds
  little says how far back it has searched. A bare name under By means the
  person or the token. People show by their handle and tokens as
  "token <name>" (`actorText`, on every page).
- **What if…** (`#/impact?ci=ID[,ID…]`), a new page: pick the CIs that
  fail and see what that affects (`GET /api/impact`), updated on every
  change. A graph by hops (or a list past 300 CIs), counts of down and
  degraded CIs, the services and owners, and the failures monitoring has
  reported that the answer counted (`assumed`; untick to ignore them).
  Selecting a CI shows the chain from a failed CI to it, its redundant
  groups, and "Take this down too". Follow all, intended or observed
  edges, up to 3–50 hops. The question is in the URL (`ci`, `kind`,
  `depth`, `failures=ignore`, `view=list`), so it can be shared. Opened
  from the sidebar, or from a CI page's Impact tab, which shows the same
  answer for that CI alone (`ImpactAnswer`; its "Take this down too"
  opens What if… with both). CIs of types whose schema sets
  `x-ngcdb-detail` (the infra pack's `endpoint`) are folded into the CI
  they hang off (`+N` on its node), left out of the counts and of the CI
  picker, unless "Show … CIs" is ticked (`details=1`). A selected CI that
  is only degraded through a relationship type with an impact-mode
  attribute (`depends_on`) gets a link to the CI page where that edge's
  impact is set.

## How it fits in

- `npm run build` type-checks `src/` and bundles it with Vite into one
  script, `ui/react/ngcdb-react.js`. That file is **committed**, so the Go
  build and the Docker image need no Node; CI rebuilds it and fails if it
  differs from what is committed.
- The Go server embeds it with the rest of `ui/` and serves it at
  `/react/ngcdb-react.js`; `ui/index.html` loads it (deferred) and it
  draws the app into `#root`. The CSP is unchanged: a same-origin script
  with no `eval` and no inline script.
- The shell draws each page afresh on every navigation with a `Host`
  (`src/host.ts`): `api()` (as whoever is signed in, and the sign-in page
  when the token is rejected or the session has ended), the query string, the path's id, `setActiveList`
  for the keys, `cis()` (the shared snapshot of up to 5000 CIs, also
  behind the menu counts and the search), `changed()` after a write, `go()`
  and `ask()`. A page reads its view from `host.query` once, when it
  mounts; `pushParams` adds a history entry and Back draws the old view.
- Styles come from `ui/style.css`; the components use its class names
  (`explorer`, `preview`, `badge`, …), so both themes work unchanged.

## Files

| File | What |
|---|---|
| `src/main.tsx` | the bundle's entry: draws `App` into `#root` |
| `src/shell/App.tsx` | the shell: sign-in, layout, keys, theme, the page's `Host` |
| `src/shell/routes.tsx` | hash → page, area and menu entry |
| `src/shell/Nav.tsx`, `src/shell/icons.tsx` | the icon rail and the area's list |
| `src/shell/Search.tsx` | the header's search box and its ranking |
| `src/hosts/` | Add a host (`#/hosts/new`): the enrolment token, the install commands (`script.ts`) and the hosts that enrolled |
| `src/account/` | who is signed in: the account page, and how the rail names them |
| `src/shell/api.ts`, `src/shell/data.ts` | the token or session and API calls; the shared CI, type, context and compliance snapshots |
| `src/shell/SignIn.tsx`, `src/shell/Ask.tsx` | the sign-in page; the confirmation dialog |
| `src/host.ts` | what the shell hands a page; URL query helpers |
| `src/Explorer.tsx` | the list + preview pane |
| `src/format.tsx` | times, key/value lists, page heading, segmented control |
| `src/cis/CIList.tsx`, `src/cis/Preview.tsx` | the CI list and its preview pane |
| `src/overview/Overview.tsx` | the Overview page (`#/`) |
| `src/IngestRuns.tsx` | the Ingest runs page |
| `src/audit/AuditLog.tsx`, `model.ts` | the Audit log page; its wire types, filters, object names and links |
| `src/impact.ts` | the impact answer's types (`impact/wire.go`) |
| `src/whatif/WhatIf.tsx` | the What if… page |
| `src/whatif/ImpactAnswer.tsx` | an impact answer (tiles, services, graph or list, the chain to a CI), on What if… and a CI page's Impact tab |
| `src/whatif/ImpactGraph.tsx` | the impact answer as an SVG graph by hops, no library |
| `src/whatif/CIPicker.tsx` | a search box over every CI that picks one |
| `src/ciform/CIForm.tsx` | the CI create/edit page and its type picker |
| `src/ciform/fields.ts` | widget per property schema, draft ↔ value, checks as you type, error routing |
| `src/ciform/SchemaField.tsx` | one generated field (nested object fields included) |
| `src/ciform/Placement.tsx` | "Runs on" for types with `x-ngcdb-placed-via` |
| `src/ciform/AddRelationship.tsx` | "Add a relationship", inline on the CI page |
| `src/compliance/Compliance.tsx` | the compliance report: policies or failing CIs, with a preview |
| `src/compliance/PolicyEditor.tsx` | the policy create/edit/restore page and its live preview |
| `src/compliance/Conditions.tsx` | the editor's condition rows (guided or as filter text) |
| `src/compliance/model.ts` | policy wire types; filter ↔ row, wording, YAML, routing the server's errors to rows |
| `src/compliance/parts.tsx` | failed requirements, policy history, deleted policies, delete |
| `src/tokens/Tokens.tsx` | the Tokens page: list, filters, preview with history, revoke one or the ticked ones |
| `src/tokens/TokenForm.tsx` | the new-token form, then the secret, once |
| `src/tokens/model.ts` | token wire types, kinds of access, status, expiry choices |
| `src/ipam/model.ts` | the IPAM API's types; address, VLAN, range and resolve-link helpers; child subnet lengths, percentages; `isIPSchema` |
| `src/ipam/parts.tsx` | IPAM pieces: list filter, prefix list, Resolve's answer, History, deleting a record, prefix, range or VLAN, the CI chooser |
| `src/ipam/Ranges.tsx`, `src/ipam/RangeForm.tsx` | the ranges list with its preview, and the range create and edit form |
| `src/ipam/Prefixes.tsx`, `src/ipam/VLANs.tsx`, `src/ipam/Addresses.tsx` | the IPAM lists and their previews |
| `src/ipam/AddressForm.tsx` | the address record create, allocate and edit form |
| `src/ipam/PrefixForm.tsx`, `src/ipam/VLANForm.tsx` | the prefix and VLAN create and edit forms |
| `src/ipam/form.tsx` | what the IPAM forms share: problems on their fields, a text field |
| `src/ipam/Resolve.tsx` | Resolve an address |
| `src/packages/Packages.tsx` | the Packages page |
| `src/contexts/Contexts.tsx` | the config contexts list |
| `src/contexts/ContextDetail.tsx`, `src/contexts/ContextForm.tsx` | a context's page, and its create/edit form |
| `src/contexts/Rendered.tsx` | a CI's rendered config with provenance, and the CI chooser it uses |
| `src/contexts/model.ts`, `Scope.tsx`, `Variables.tsx`, `History.tsx` | scope kinds and rules, a scope as shown, a context's variables, its change log |
| `src/ci/ChangesTab.tsx` | the CI page's Changes tab: its history, or the changes nearby |
| `src/**/*.test.ts(x)`, `src/test-setup.ts`, `vitest.config.ts` | tests (`npm test`); not in the bundle |

## Working on it

```
cd web
npm ci
npm test            # Vitest: component and helper tests in jsdom
npm run build       # type-check, then write ../ui/react/ngcdb-react.js
go run ../cmd/ngcdb serve   # or rebuild the server image
```

Adding a page: write the component and route to it in
`src/shell/routes.tsx` (its area and menu entry too).

Tests sit next to the code as `*.test.ts` / `*.test.tsx` (Vitest,
@testing-library/react, jsdom). Every shared component in `src/ui/` has
one, and so do pure helpers such as
`src/ciform/fields.ts`. Query by role and label, as a user finds things;
a page test hands the component a stub `host` whose `api` returns canned
answers (see `src/ci/ChangesTab.test.tsx`). Vite builds only what
`src/main.tsx` imports, so tests never reach the bundle; CI runs
`npm test` before the build.
