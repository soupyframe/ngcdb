# Requirement: Azure service principals

**Status: built (2026-12-03), `collect-azure -entra`.** Decided with it:
`Application.Read.All` is acceptable (user, 2026-12-03); R4's scope is the
tenant's own app registrations, narrowed with `-entra-prefix`; user-assigned
managed identities (R5) are not collected yet; `credential_expires_at` skips
credentials already expired unless all are. Proposed 2026-12-01. This page records what ngcdb
should hold about Microsoft Entra ID service principals (SPNs), why, and
what has to be decided before the collector reads them. It follows
`docs/modelling.md`. It belongs with the Azure collector work.

## Why they are CIs

A service principal that something depends on passes the modelling guide's
test for a thing in its own right:

- **Identity:** an appId, stable across tenants, and an objectId per tenant.
- **Lifecycle and owner:** it is created, its credentials are rotated and
  expire, and it is retired. It has owners in Entra ID.
- **"What breaks if it goes away?":** when its client secret or
  certificate expires, or it is deleted, every app that signs in with it
  stops working.

This is the same reasoning that made `certificate` a CI type in the infra
pack. An expiring credential works like an expiring certificate. The value
for ngcdb is the impact answer: "this secret expires on Friday" leads to
the services that will go down.

## R1. A `service_principal` CI type

A plain type in `schema-packs/infra/azure` (not `x-ngcdb-inventory`: Ansible
does not log in to it).

- `identity_keys: [azure_app_id]`. The appId comes first because the
  objectId differs in each tenant.
- Observed attributes, all `x-ngcdb-kinds: [observed]`:
  - `azure_app_id`, `azure_object_id`, `azure_tenant_id`
  - `sp_type`: enum (`application`, `managed_identity`, `legacy`, …) with
    `x-ngcdb-labels`
  - `account_enabled`
  - `owners`: who owns it in Entra ID (display names or UPNs). The CI's own
    `owner` stays the person or team responsible in ngcdb.
  - `credentials`: a list of objects, one per secret or certificate:
    `kind` (`secret`, `certificate`), `key_id`, `display_name`,
    `start_date`, `end_date` (`format: date-time`), with `x-ngcdb-columns`.
  - `credential_expires_at`: the soonest `end_date` of the credentials, a
    scalar, so a filter or policy can compare it with a time.
- `environment` from the shared definitions, intended, so people can say
  which environment a principal serves.
- `x-ngcdb-facts`: for example `[environment, credential_expires_at,
  observed]`.

**Hard rule: never store a credential's value.** Only metadata about a
credential (its key ID, name and dates) is stored. Collectors never send
secret values or private keys, and the schema has no property that could
hold one.

## R2. Relationships, so impact works

- An `application`, `app_service_site`, `vm` or `aks_cluster` `depends_on`
  the `service_principal` it signs in as. The existing `depends_on` type
  gets `service_principal` in its `to_types`, and `vm` and `aks_cluster`
  in its `from_types` (today it allows only `application`, `service` and
  `app_service_site` there). No new relationship type is needed.
- People set `impact: full` on the edge where the app cannot run without
  it (the usual case), so a principal that fails takes its dependants down.
- These edges are mostly **intended** (declared by people): Azure does not
  say which app uses which principal. Where a collector can see it (for
  example, a site's app settings naming a client ID, like `-app-settings`
  does for storage accounts), it may send the edge as observed.
- With these edges in place, impact needs no code change:
  `GET /api/impact?ci=<service principal>` answers "what breaks when this
  expires".

## R3. Expiry is a compliance policy

No code checks expiry. It is a policy in `examples/policies/`, for example:

```yaml
name: service-principal-credentials
type: service_principal
selector: ["observed.account_enabled:eq:true"]
require: ["observed.credential_expires_at:ge:now+30d"]
```

The policy fails principals whose soonest credential expires within 30
days. A principal with no credentials (a managed identity) has no
`credential_expires_at` and fails a comparison, so the selector should
also leave those out, by `sp_type` or by
`observed.credential_expires_at:exists`.

A second, optional policy can flag principals that nothing depends on:
`rel.depended_on_by:missing`.

## R4. Scope: not the whole tenant

A tenant holds hundreds or thousands of service principals, most of them
Microsoft first-party or third-party enterprise applications. ngcdb must
not turn all of them into CIs. Collect **the organisation's own app
registrations only**: read `applications` (owned by the tenant) and their
service principals, not every `servicePrincipal`. If that is still too
many, add a filter for the app registrations the collector is told about
(a tag or a name prefix).

Collecting "only principals something depends on" with `when_linked`, as
the agent does for endpoints, does not work here. The `depends_on` edges
are declared by people, and nobody can declare an edge to a principal
that is not a CI yet, so no item would ever be written.

## R5. Managed identities

- **System-assigned:** these live and die with their resource and have no
  credential to expire. They are not CIs. At most, the resource gets an
  observed attribute `azure_principal_id`.
- **User-assigned:** these are separate ARM resources
  (`Microsoft.ManagedIdentity/userAssignedIdentities`) that several
  resources can share, but they have no credential to expire either.
  Make them `service_principal` CIs (`sp_type: managed_identity`) only if
  impact should follow "which resources use this identity". Resource
  Graph can read them and the resources' `identity` blocks with the
  collector's existing Reader access.

## R6. Collection: needs a decision

`collect-azure` uses Azure Resource Graph with a Reader service principal.
**Resource Graph does not cover Entra ID**, so app registrations, service
principals and their credentials cannot be read that way.

- Reading them needs **Microsoft Graph** (`graph.microsoft.com`) with the
  application permission **`Application.Read.All`**, granted with admin
  consent. This is a new, tenant-wide read permission for the collector.
  Some organisations restrict it, so it must be an explicit choice by
  whoever runs the collector.
- The collector should read Entra ID only when a flag enables it (for
  example `-entra`), so the Reader-only setup stays the default.
- Entra ID is per tenant, not per subscription, so the principals go in
  their own snapshot with scope `{"tenant": "<id>"}`, beside the existing
  per-subscription snapshots.
- It uses plain HTTPS and no SDK, like the rest of the collector, and the
  same client-credentials token flow with the Graph scope
  (`https://graph.microsoft.com/.default`).
- The Graph host has to be allowed in the deployment's outbound network.

## Out of scope

- **Kerberos service principal names** (`setspn`, `HTTP/app01.example.local`)
  are a different thing. If needed, they are a list attribute on the
  account or host that holds them, not CIs.
- Rotating or renewing credentials. ngcdb reports and answers impact
  questions. It does not act on Entra ID.
- Directory roles, group memberships and API permissions granted to a
  principal. These can be added later as attributes if a policy needs them.

## Done when

- [x] `service_principal` type in `schema-packs/infra/azure`, and
      `depends_on` allows it as a target (and `vm` and `aks_cluster` as
      sources).
- [x] `collect-azure -entra` sends the tenant's app registrations as one
      snapshot per tenant, credentials as metadata only. The README
      documents the Graph permission.
- [x] An example expiry policy in `examples/policies/`.
- [x] A test that no collector payload property can carry a secret value
      (the item's `credentials` entries hold only the listed keys).
- [x] `docs/modelling.md` mentions service principals next to certificates.
