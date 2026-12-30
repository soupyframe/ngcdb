# Schema keywords

A CI type's `attribute_schema` is a JSON Schema object (`type: object`,
`properties`). ngcdb validates each attribute value against its property on
its own, so partial writes work; `required` is not enforced, as CIs fill in
gradually; unknown keys are rejected unless `additionalProperties` allows
them; `format` is asserted. Property keys match `^[a-z][a-z0-9_]{0,62}$`.

The keywords below are ngcdb's own; JSON Schema ignores them. They are part
of the contract ([api-contract.md](api-contract.md)): from 1.0 they only
grow until 2.0. They are how a new kind of CI gets behaviour without a code
change. [modelling.md](modelling.md) says when to use which, and
`schema-packs/infra` uses most of them.

## On a property

| Keyword | What it does |
|---|---|
| `x-ngcdb-kinds: [intended]` or `[observed]` | Which kinds of value may be written: what people declare, what collectors observe. Default both. |
| `x-ngcdb-observed-as: <key>` | On an intended property, the observed key it is compared with for drift. Default the same key. Example: intended `hostnames`, observed `served_names`. |
| `x-ngcdb-compare: set` | Drift compares arrays ignoring order. |
| `x-ngcdb-compare: covers` | Drift only when an observed element is missing from the intended array, which may hold more (a collector sees one role of several). |
| `x-ngcdb-compare: version` | A string holding a version: drift, filters (`observed.firmware_version:ge:7.10`) and sorting compare it as a package version (rpm and dpkg ordering). |
| `x-ngcdb-sources: [proxmox, agent]` | Source precedence, most trusted first: the effective value of a key comes from the most trusted source that has one. On a property it replaces the type's default (below); unlisted sources rank after listed ones. |
| `x-ngcdb-labels: {value: "Display name"}` | On a property (or array items) with an `enum`: names the UI shows. The stored value stays the enum value. |
| `x-ngcdb-columns: [name, process]` | On the `items` of an array of objects: the item properties the UI shows as table columns, in order. |
| `x-ngcdb-client-version: <product>` | On an observed string: ingest fills it from the sender's User-Agent (`<product>/v1.2.3` gives `1.2.3`) when the item doesn't send it. The infra pack's `agent_version` uses `ngcdb-agent`. |
| `x-ngcdb-use: <name>` | In a schema pack only: a copy of the pack's shared definition `<name>`, with this property's own keywords laid over it. The server stores resolved schemas and refuses this keyword, so apply a type together with its pack's definitions. |

## At the top level of a type's schema

| Keyword | What it does |
|---|---|
| `x-ngcdb-sources: [...]` | The default source precedence for every property. |
| `x-ngcdb-inventory: true` | The type's CIs are hosts in the Ansible inventory (`GET /api/inventory`). |
| `x-ngcdb-impact-summary: true` | An impact answer's `summary.named` lists the type's CIs it reaches, by name (for alert tags). The infra pack sets it on `service`. |
| `x-ngcdb-detail: true` | The type's CIs are details of another CI (a host's ports, its containers). Impact answers leave them out unless asked with `details=include`, except one another listed CI was reached through. |
| `x-ngcdb-facts: [environment, placement, observed]` | The tiles under a CI's name on its page, 1 to 6, in order: properties, or `owner`, `placement` (what it runs on) and `observed` (when last observed). Default `[environment, placement, observed]`. |
| `x-ngcdb-columns: [ip_addresses, role, os]` | The columns the type's list in the UI shows by default beside name, environment and status, 1 to 3 properties, in order (one no listed CI has a value for is left out). Without it the list shows up to two identity keys. Anyone can add and remove columns for themselves. |
| `x-ngcdb-menu-group: <label>` | The group the type is listed under in the UI's CIs menu (1 to 40 characters). Without it the type is listed ungrouped. |
| `x-ngcdb-address-via: <relationship type>` | Ingest edges may name a CI of this type by `address` (and `match`): the CI of this type with that relationship to a CI using the address. `endpoint` sets `listens_on`. |
| `x-ngcdb-placed-via: <relationship type>` | For ingest edges naming a CI of this type by `name`, the candidate placed (by this relationship) on a CI the item's other edges point to wins. Also what placement proposals are made from. `application` sets `deployed_on`. |
| `x-ngcdb-name-keys: [name, processes]` | What an ingest edge's `name`, or an impact question's `name=`, is compared with, ignoring case: `name` is the CI's name, another key a stored value that is the name or a list holding it. Default `[name]`. |
| `x-ngcdb-failure: {of: <type>, on: <type>}` | A failure of a CI of this type also counts as the CI it has `of` to failing on the CI it has `on` to. `endpoint` sets `{of: exposed_by, on: listens_on}`: a closed port is its application failing on that host. |

## On a relationship type's attribute schema

| Keyword | What it does |
|---|---|
| `x-ngcdb-impact-mode: true` | On one property, an `enum` of impact modes (`full`, `degraded`, ...): an edge that sets it uses that mode instead of the type's. The infra pack's `depends_on` has `impact: [full, degraded]`, so one dependency can be marked "can't run without it". |

A relationship type's own fields (its `impact` rule, `rollups`,
`declared_by`, cardinality and end types) are columns, not keywords: see
`schema-packs/infra/relationships.yaml`.

A roll-up rule may set `match: {step, attribute, names}`: the edge of the
path's step `step` must name, in its `attribute` (a string or a list), the
CI that the step `names` (the same or an earlier one) leaves from, by a name
in that CI's `x-ngcdb-name-keys`. So a host's connection rolls up only to
the application whose process made it. Both steps are written as in `path`.
An edge without the attribute still counts, and the pair is marked
`guessed`.
