# Requirement: role baselines

**Status: proposed 2026-12-13, after 1.0.** Not built: ngcdb has been
feature complete since 2026-12-04. This page records how a team keeps
a size baseline per server role with what ngcdb has today, and what
would make that better. Example: every product recommendation server should
have 16 vCPUs, 64 GiB of memory and one GPU. It follows
`docs/modelling.md`: a baseline is configuration shared by a role, not
a CI type or an attribute of each CI.

## What works today

A baseline can be expressed in two ways. Both are built.

### Option 1: a compliance policy per role (checks the baseline)

```yaml
name: baseline-recommendations
types: [vm, server]
severity: high
selector:
  - role:contains:recommendations
require:
  - observed.vcpus:ge:16          # cpu_threads on a server
  - observed.memory_mb:ge:65536
  - observed.gpus:exists          # observed.gpu_passthrough:exists on a VM
```

Every CI with the role is checked against what the collectors observe.
CIs built before the baseline are checked too, and a CI that hasn't
been observed yet fails, so missing data shows up. `ge` accepts a
bigger machine; `eq` also flags oversized ones (licences, cost).

Limits:

- **It reports, it never sets.** Nothing builds a machine from it.
- **Lists can't be counted.** `gpus` is a list of objects (one per
  card). Attribute filters compare a list only for equality with a JSON
  literal (`internal/store/ciquery.go`), so "at least 2 GPUs" can't be
  written. `exists` only means "at least one".
- **List items can't be matched by a field.** "A GPU whose model
  contains A4000" can't be written: `contains` on a list compares whole
  elements, so it never matches an object.
- **Per type keys.** A VM has `vcpus`, a server `cpu_threads`. One
  policy covering both needs a `require_any` group or two policies.

### Option 2: a config context scoped to the role (feeds provisioning)

```yaml
name: baseline-recommendations
scope_kind: role
scope_value: recommendations
weight: 100
data:
  baseline:
    vcpus: 16
    memory_mb: 65536
    gpus: 1
    gpu_model: NVIDIA RTX A4000
```

Every host with the role gets `baseline` as an Ansible var through
`GET /api/inventory`, so the playbook that builds or resizes a VM reads
its size from ngcdb. Contexts are YAML in Git, so the baseline is
reviewed like code. A more specific context (`instance`, or a heavier
weight) overrides it for one host, and `GET /api/cis/{id}/config` shows
where each value came from.

Limits:

- **It is never compared with what runs.** A VM resized later in
  Proxmox or Azure shows up nowhere.
- **The numbers are written twice** when combined with option 1: once
  in the context, once in the policy. Nothing keeps them equal.

### Recommended today

Use both: the context is the baseline the build uses, the policy checks
that reality matches. Keep the two files side by side and change them
in the same review.

## R1. Counting lists in filters

A filter that compares the number of items in a list attribute, in the
filter language every policy, `GET /api/cis?filter=` and the policy
editor use. Generic: any list property of any type, no type-specific
code.

- Syntax to decide (open decision D1). Candidates:
  `observed.gpus:count_ge:2` (new ops), or `observed.gpus.count:ge:2`
  (a pseudo-key suffix, like `rel.` and `pkg.` are prefixes). The
  relationship filters already count (`rel.has_member:ge:2`), so the
  ops should mean the same.
- A missing list fails a comparison, as other filters do; an empty list
  counts 0.
- The server refuses (422) a count filter on a key that isn't an array
  in any covered type, as it refuses unknown keys now.

## R2. Matching list items by a field

`observed.gpus[model]:contains:A4000`: true if some item's `model`
holds the text. Same ops as scalar filters on the item field (`eq`,
`ne`, `contains`, `lt` … `ge`; `x-ngcdb-compare: version` on the item
property applies). The key inside `[…]` must be a property of the
list's `items` schema (422 otherwise). Useful beyond baselines: a host
service by state, a certificate by issuer.

Whether "some item" or "every item" is needed too is open decision D2;
packages (`pkg.`) already make `lt` … `ge` hold for every version, so
an `all` form may be expected.

## R3. Policies that read the baseline from the config context

Removes the duplication between options 1 and 2. A requirement's value
may name a config var of the CI being checked instead of a literal:

```yaml
name: baseline
types: [vm]
selector:
  - config.baseline:exists        # the CI has a baseline at all
require:
  - observed.vcpus:ge:{config.baseline.vcpus}
  - observed.memory_mb:ge:{config.baseline.memory_mb}
  - observed.gpus.count:ge:{config.baseline.gpus}   # with R1
```

- One policy covers every role: each CI is compared with the baseline
  its own contexts merge to, overrides included. A new role needs only
  a context, no policy.
- `config.<path>` in a selector key is a filter on the merged config
  (`exists`, `missing`, comparisons), dotted paths into objects.
- A failure reports the value compared **and** the context it came
  from (the provenance `GET /api/cis/{id}/config` already computes),
  so the UI can say "64 GiB, baseline 128 GiB from
  `baseline-recommendations`".
- A CI whose config lacks the referenced var fails that requirement,
  as a missing attribute does.
- Cost: evaluation needs every covered CI's merged config. The
  inventory already merges every host in a fixed number of queries
  (700 hosts ≈ 0.1 s), so compliance can reuse that path; only
  policies that use `config.` pay for it.
- The policy editor offers `config.` paths from the contexts that
  exist, like it offers attributes from the schema, and its preview
  shows the resolved values.

Open decision D3: whether `{config.…}` is allowed only in `require`
values (enough for baselines), or in selectors' values too.

## Out of scope

- Setting a CI's size from its baseline. ngcdb records and checks; the
  playbook or the cloud does the change.
- Copying a baseline into each CI's intended values (option 3 of the
  2026-12-13 discussion): every baseline change would need every CI
  edited, and drift would duplicate what R3 reports.
- A separate "baseline" object or type. Contexts already hold shared
  values by role, with merge and provenance.

## Open decisions

- D1: count syntax (new ops, or a `.count` suffix).
- D2: "some item" only, or also "every item", for R2.
- D3: where `{config.…}` values are allowed.

## Done when

- [ ] R1 and R2 in the filter language, with unit tests in
      `internal/store` and the policy editor offering them.
- [ ] R3: `config.` keys and `{config.…}` values in policies, the
      failure naming the context, an integration test with two roles
      and an override.
- [ ] `examples/policies/role-baseline.yaml` and a matching context
      in `examples/`, and `docs/modelling.md` pointing at them for
      "every server of role X should have …".
