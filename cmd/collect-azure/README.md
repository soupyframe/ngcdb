# collect-azure

`collect-azure` reads Azure through
[Resource Graph](https://learn.microsoft.com/azure/governance/resource-graph/overview)
with a read-only service principal. It sends **one snapshot per
subscription** to ngcdb: `POST /api/ingest/azure` with scope
`{"subscription": "<id>"}`. Like the other collectors it is
dumb: it reports what Azure says and the server does all the matching.

It uses plain HTTPS and the standard library: an OAuth 2.0
client-credentials call to Microsoft Entra ID, then Resource Graph. There
is no Azure SDK.

## What it sends

Every CI is identified by its **ARM resource ID, lower-cased** (Azure
compares IDs ignoring case). Subscription, resource group, region and Azure
tags are attributes, not CIs: `azure_resource_id`, `azure_subscription_id`,
`azure_subscription_name`, `azure_resource_group`, `azure_location`,
`azure_tags` and `azure_provisioning_state` (`schema-packs/infra/azure`).

| Azure resource | CI type | Also observed | Edges |
|---|---|---|---|
| `Microsoft.Web/sites` (web apps, function apps, Logic Apps Standard) | `app_service_site` | `site_kind` (`web_app`, `function_app`, `logic_app`), `azure_kind`, `os`, `container`, `power_state`, `enabled`, `default_hostname`, `hostnames`, `https_only`, `public_network_access`, `runtime`, `vnet_subnet_id` | `runs_on` its plan; with `-app-settings`, `depends_on` its storage account (impact `full`) |
| `Microsoft.Web/serverfarms` | `app_service_plan` | `sku_name`, `sku_tier`, `worker_count`, `max_elastic_worker_count`, `os`, `zone_redundant`, `site_count`, `status` | |
| `Microsoft.ContainerService/managedClusters` | `aks_cluster` | `kubernetes_version`, `power_state`, `sku_tier`, `api_server_fqdn`, `private_cluster`, `node_resource_group`, `network_plugin`, `network_policy`, `node_pools` (one entry per pool) | |
| `Microsoft.Storage/storageAccounts` | `storage_account` | `account_kind`, `sku_name`, `access_tier`, `hierarchical_namespace`, `https_only`, `minimum_tls_version`, `allow_blob_public_access`, `allow_shared_key_access`, `public_network_access`, `network_default_action`, `blob_endpoint` | |
| `Microsoft.Sql/servers`, `Microsoft.Sql/managedInstances` | `azure_sql_server` | `server_kind` (`logical_server`, `managed_instance`), `fqdn`, `version`, `state`, `public_network_access`, `minimal_tls_version`, `entra_only_auth`; a managed instance also `sku_name`, `vcores`, `storage_size_gb`, `license_type`, `vnet_subnet_id` | |
| `Microsoft.DocumentDB/databaseAccounts` | `cosmosdb_account` | `api` (`nosql`, `mongodb`, `cassandra`, `gremlin`, `table`), `capacity_mode` (`provisioned`, `serverless`), `endpoint`, `consistency_level`, `write_locations`, `read_locations` (by failover priority), `multiple_write_locations`, `automatic_failover`, `public_network_access`, `local_auth_disabled`, `minimal_tls_version`, `backup_policy`, `free_tier` | |
| SQL databases (a logical server's, without `master`; a managed instance's) and Cosmos DB databases (keyspaces, tables, graphs) | `database` (the infra pack's generic type) | `product` (`azure-sql`, `azure-sql-mi`, `cosmosdb`), `db_name`, `database_ref` (`<server or account host>/<database>`), `status`, `collation`; SQL also `sku_name`, `sku_tier`, `max_size_mb`, `elastic_pool`, `zone_redundant`, `backup_redundancy` | `hosted_in` its server or account |
| `Microsoft.Compute/virtualMachines` | `vm` (the existing type) | `azure_vm_id`, `vm_size`, `computer_name`, `power_state` (`running`, `stopped`, `deallocated`), `mac_addresses` and `ip_addresses` (private, from its network interfaces) | |
| `Microsoft.Logic/workflows` (Logic Apps Consumption) | `logic_app_workflow` | `state` (`enabled`, `disabled`, `suspended`), `sku_name`, `trigger_types`, `connector_apis`, `integration_account_id`, `changed_at` | `depends_on` each API connection it uses (impact `full` when its trigger uses it), the function apps its Function actions call, the child workflows its Workflow actions call, and the Azure SQL databases its SQL actions name in their path |
| `Microsoft.Web/connections` (API connections) | `api_connection` | `api_name` (`sql`, `azureblob`, `office365`, …), `api_display_name`, `display_name`, `status`, `target` (`<server>/<database>` for SQL, the account for storage and Cosmos DB) | `depends_on` (impact `full`) the database, storage account or Cosmos DB account it connects to, when the collector has it |
| `Microsoft.ApiManagement/service` | `api_management_service` | `sku_name`, `sku_capacity`, `gateway_url`, `developer_portal_url`, `hostnames` (the gateway's own and custom ones), `public_ip_addresses`, `private_ip_addresses`, `vnet_type`, `vnet_subnet_id`, `platform_version`, `public_network_access`, `additional_locations` | |
| Its APIs (current revisions; listed per instance over ARM) | `api_management_api` | `display_name`, `path`, `api_type` (`http`, `soap`, `graphql`, `websocket`, …), `protocols`, `api_version`, `api_revision`, `subscription_required`, `backend_url` (no query string) | `published_on` its instance; `depends_on` (impact `full`) its backend when it is an App Service site (by host name) or a Logic App (by access endpoint) the collector has |
| `Microsoft.ServiceBus/namespaces` | `servicebus_namespace` | `sku_name`, `sku_capacity`, `hostname`, `status`, `zone_redundant`, `local_auth_disabled`, `minimum_tls_version`, `public_network_access` | |
| Its queues and topics (listed per namespace over ARM) | `servicebus_entity` | `entity_kind` (`queue`, `topic`), `status`, `max_size_mb`, `partitioned`, `duplicate_detection`, `default_message_ttl`; a queue also `requires_session`, `max_delivery_count`, `dead_letter_on_expiry`; a topic `subscriptions` (one entry each: `name`, `status`, `requires_session`, `max_delivery_count`, `dead_letter_on_expiry`) | `in_namespace` its namespace; `depends_on` the queue it, or a topic's subscription, forwards to in the same namespace |
| `Microsoft.EventGrid/topics`, `Microsoft.EventGrid/systemTopics`, `Microsoft.EventGrid/domains` | `event_grid_topic` | `topic_kind` (`custom`, `system`, `domain`), `source_type` (a system topic's), `endpoint`, `input_schema`, `local_auth_disabled`, `public_network_access`, `subscriptions` (its event subscriptions, listed per topic over ARM: `name`, `endpoint_type`, `endpoint_host` (a webhook's host only), `event_types`, `status`) | a system topic `depends_on` (soft) the resource whose events it publishes; each handler the collector has `depends_on` (soft) the topic |

- **Impact:** a plan failing takes every site on it down (`runs_on` is
  `full`). A storage account failing takes down the function apps that
  use it.
- **Databases:** Azure SQL and Cosmos DB databases are the generic
  `database` type, so they sit in one list with the on-premises ones and
  services `depends_on` them the same way. A server or account failing
  takes its databases down (`hosted_in` is `full`). A monitoring check can
  name one as clients do, `GET /api/impact?name=sql-shop.database.windows.net/shopdb`
  (`database_ref` is an identity key). Logins, keys and connection strings
  are never read; `entra_only_auth` and `local_auth_disabled` are, for
  compliance policies.
- **Cosmos DB databases** are not in Resource Graph: the collector lists
  each account's over ARM (`…/sqlDatabases`, `…/mongodbDatabases`, by its
  API), which Reader allows, `-concurrency` at a time.
- **Logic Apps:** a Consumption workflow is a `logic_app_workflow`; a
  Logic App Standard is an `app_service_site` (`site_kind: logic_app`), as
  it runs on a plan. The collector reads each workflow's definition only
  for what it names: the `$connections` its trigger and actions use, the
  function apps (`Function` actions) and child workflows (`Workflow`
  actions) it calls, and the server and database in a SQL action's path
  (when the connection says `default`), at any depth of scopes,
  conditions, switches and loops. An ID given by an expression is skipped.
  The definition itself, the workflow's other parameters and a
  connection's parameters other than `server`, `database`, `accountName`
  and `databaseAccount` are never sent: they may hold secrets. So a
  database failing reaches the connection to it, and the workflows using
  that connection; an Office 365 connection is a CI with no edge onwards
  (ngcdb has no such CI). A Service Bus connection made with a managed
  identity names its namespace, so it `depends_on` it, and the workflow
  `depends_on` the queues and topics its Service Bus actions and triggers
  name (hard for a trigger's); one made with a connection string doesn't
  say (the string is a secret Azure never returns), so it ends there. A connection's `status` is
  Azure's, reported, not monitored. HTTP actions are not followed.
- **API Management:** an instance failing takes every API on it down
  (`published_on` is `full`), and an API is down when its backend is, so
  a function app or Logic App failing reaches the APIs in front of it.
  The APIs are not in Resource Graph: the collector lists each instance's
  over ARM (`…/apis`), which Reader allows, `-concurrency` at a time; if
  one instance's can't be read, that subscription is sent as a delta. A
  backend is matched by its service URL: an App Service site by any of
  its host names, a Logic App by its access endpoint. A backend a policy
  sets (`set-backend-service`, backend entities) is not followed, as
  policies are not read; nor are operations, products, subscriptions or
  keys. `backend_url` drops the query string, which may hold a key (a
  Logic App trigger's `sig`, a function's `code`). A monitoring check can
  name the gateway by a custom host name
  (`GET /api/impact?name=api.example.com`).
- **Service Bus:** a namespace failing takes its queues and topics down
  (`in_namespace` is `full`). Queues, topics and topic subscriptions are
  not in Resource Graph: the collector lists each namespace's over ARM
  (`…/queues`, `…/topics`, `…/topics/{topic}/subscriptions`), which Reader
  allows; if one namespace's can't be read, that subscription is sent as
  a delta. Message counts, sizes and access times are not sent: they
  change every run and are monitoring, not configuration. Forwarding
  (`forwardTo`, `forwardDeadLetteredMessagesTo`) within the namespace is
  a soft `depends_on`; to another namespace it is not followed. With
  `-app-settings`, a function app `depends_on` (soft) every namespace its
  settings name (a connection string's `Endpoint`, a
  `__fullyQualifiedNamespace`), keeping only the host. Which queue a
  function's trigger reads is in its bindings, which are not read.
- **Event Grid:** custom topics, system topics and domains are one type,
  `event_grid_topic`. Event subscriptions are not CIs: each is an entry in
  its topic's `subscriptions`, listed over ARM
  (`…/eventSubscriptions`), which Reader allows; if one topic's can't be
  read, that subscription is sent as a delta and the topic keeps its
  list. The handler `depends_on` the topic (soft: it runs on, its
  event-driven work stops), and the edge is sent with the handler's item,
  as an item's edges replace that source's edges from it: a function app
  (by its function's ID), a Service Bus queue or topic (by its ID, also
  when delivered with a managed identity), or what a webhook's URL is (an
  App Service site by host name, a Logic App by its trigger URL). Storage
  queues, Event Hubs and hosts ngcdb doesn't hold stay list entries. A
  system topic `depends_on` (soft) its source when the collector has it
  (a storage account's blob events, a site's, a namespace's). Webhook URLs
  are never sent, only their host; ARM never returns their keys anyway.
  A domain's topics and their subscriptions are not listed, nor are
  Event Grid namespaces or subscriptions made on a resource without a
  system topic.
- **Host names:** a site can be found by any of its host names, so a
  monitoring check can ask `GET /api/impact?name=shop.example.com`
  (`x-ngcdb-name-keys`).
- **Ranking:** Azure's view of a VM ranks below the agent's, because
  `azure` is not in `vm`'s `x-ngcdb-sources`.
- **Transitional states:** a VM that is starting, stopping or
  deallocating keeps its last `power_state`. So does a site or cluster in
  such a state.
- **Not collected yet:** VM scale sets (AKS nodes among them), public IPs,
  private endpoints, Key Vault, elastic pools as CIs,
  Cosmos DB containers, PostgreSQL and MySQL flexible servers.
  Entra ID service principals come from Microsoft Graph with `-entra`
  (below).

### Virtual networks into IPAM

VNets are not CIs. Each subscription's VNet address spaces and subnets go
to ngcdb's IPAM as **read-only prefixes** that Azure masters: after the
subscription's snapshot, the collector sends them whole with
`PUT /api/v1/managed-prefixes/azure`, scope `{"subscription": "<id>"}`.
ngcdb creates, renames and deletes them to match; nobody can edit,
delete or allocate from them in ngcdb (Azure hands out their addresses),
and `ngcdbctl ipam` leaves them out of its files.

- **Key:** `<lower-cased ARM ID>|<CIDR>`, one prefix per address space
  and per subnet prefix (a subnet may have several). An address space
  equal to one of its subnets is sent once, as the subnet.
- **Fields:** name `vnet` or `vnet/subnet`, the region as `site`, the
  resource group and subscription in `description`, and for an IPv4 subnet
  its gateway, the `.1` Azure reserves.
- **Nesting:** a block the network team made by hand (say the /16 they
  handed to Azure) holds the VNets and subnets, so its usage, free
  subnets and address map count what Azure uses.
- **One prefix per CIDR:** ngcdb has no VRFs. A VNet or subnet whose CIDR
  is already a prefix (one a person made, or another subscription's
  overlapping VNet) is not written; the collector logs it as a warning
  and the rest are sent.
- The VMs' private addresses are already on the `vm` CIs, so IPAM counts
  them as used.

### An Azure VM and the agent on it

The agent identifies an Azure VM by its SMBIOS UUID (`smbios_uuid`) and
FQDN; the collector by `azure_resource_id`. Azure's `vmId` equals the
SMBIOS UUID the guest reads (checked on a Linux VM: `vmId` and
`/sys/class/dmi/id/product_uuid` match; the agent reads it on Windows the
same way, byte order included), so the collector sends it as `smbios_uuid`
too, and the two reports are one `vm` CI. `smbios_uuid` comes first in
`vm`'s identity keys, so a VM the agent made first is found by it. The
agent reports any hypervisor guest, Hyper-V (every Azure VM) included, as
`vm`; before that it made a `server` CI for an Azure VM, a second CI beside
the collector's. Retire that old `server` CI (or let it go stale).

## Setting up the service principal

**Reader** on each subscription is all Resource Graph needs. Give it on a
management group to cover every subscription under it.

```sh
az ad sp create-for-rbac --name ngcdb-collect-azure --role Reader \
  --scopes /subscriptions/<subscription-id>
# or: --scopes /providers/Microsoft.Management/managementGroups/<group>
```

This prints `appId` (the client ID), `password` (the secret) and `tenant`.
`--create-cert` makes a certificate instead of a secret. It writes one PEM
file holding the key and the certificate, which the collector reads as it
is.

If your tenant has **Conditional Access for workload identities**, the
principal must be allowed to sign in from the host that runs the collector.

### Function app → storage account (optional, `-app-settings`)

Resource Graph doesn't return app settings, and Reader may not read them.
To get the `depends_on` edge from a function app (or a Logic App Standard)
to its storage account, the principal also needs
`Microsoft.Web/sites/config/list/action`:

```json
{
  "Name": "ngcdb App Service settings reader",
  "Description": "Lets collect-azure read which storage account a function app uses.",
  "Actions": ["Microsoft.Web/sites/config/list/action"],
  "AssignableScopes": ["/subscriptions/<subscription-id>"]
}
```

```sh
az role definition create --role-definition @role.json
az role assignment create --assignee <appId> --role "ngcdb App Service settings reader" \
  --scope /subscriptions/<subscription-id>
```

**Know what this grants.** That one action lists every setting and
connection string of every site, and its publishing credentials too. The
collector reads only function apps' and Logic Apps' settings and keeps one
value: the account name from `AzureWebJobsStorage`. It reads that from the
connection string's `AccountName=`, or from `AzureWebJobsStorage__accountName`
or `__blobServiceUri`. It never logs or sends a setting, and it clears the
rest in memory. The principal could still read them all, so the token's
holder can too.

Without `-app-settings`, declare the edge in the UI instead: an intended
`depends_on` from the function app to its storage account, with impact
"Hard dependency".

### Service principals (optional, `-entra`)

With `-entra` the collector also reads Microsoft Entra ID through
Microsoft Graph: the tenant's **own app registrations** and their service
principals (not Microsoft's or other vendors' enterprise applications),
as `service_principal` CIs identified by `azure_app_id`, in **one snapshot
per tenant**, scope `{"tenant": "<id>"}`. Each has `azure_object_id`,
`azure_application_object_id`, `azure_tenant_id`, `sp_type`,
`account_enabled`, `owners` (user principal names, else display names),
`credentials` and `credential_expires_at`
(`docs/requirements/azure-service-principals.md`).

- **Never a credential's value.** `credentials` lists each client secret
  and certificate by `kind`, `key_id`, `display_name`, `start_date` and
  `end_date`, the app registration's and the principal's own (SAML signing
  certificates). The type refuses any other key.
- **Expiry is a policy:** `credential_expires_at` is when the soonest
  credential still valid expires (the latest one if all have), so an old
  secret left behind after a rotation doesn't count.
  `examples/policies/service-principal-expiry.yaml` fails principals with
  less than 30 days left.
- **Impact:** Azure doesn't say which app signs in as which principal, so
  people declare it: an `application`, `app_service_site`, `vm` or
  `aks_cluster` `depends_on` the principal (`impact: full` when it can't
  run without it). Then `GET /api/impact?ci=<principal>` answers what
  breaks when it expires.
- **Fewer:** `-entra-prefix shop-` (repeatable) keeps only app
  registrations whose name starts with one of the prefixes.
- **Not collected:** managed identities (no credential to expire),
  directory roles, group memberships and API permissions.

It needs the Microsoft Graph **application** permission
`Application.Read.All`, granted with admin consent: a tenant-wide read of
app registrations, which is why it is off by default. With the Azure CLI:

```sh
# 00000003-… is Microsoft Graph; 9a5d68dd-… is Application.Read.All (Role)
az ad app permission add --id <appId>   --api 00000003-0000-0000-c000-000000000000   --api-permissions 9a5d68dd-52b0-4cc2-bd40-abcf44ac3a30=Role
az ad app permission admin-consent --id <appId>
```

`AZURE_TENANT_ID` must be the tenant's ID (a GUID), not a domain name: it
is the snapshot's scope. Outbound HTTPS to `graph.microsoft.com` must be
allowed.

## Running it

The credential comes from the environment, or from a file passed with
`-env-file`; a variable set in the environment wins over the file:

```sh
# /etc/ngcdb/azure.env (chmod 600)
AZURE_TENANT_ID=<tenant id>
AZURE_CLIENT_ID=<appId>
AZURE_CLIENT_SECRET=<password>
# or, instead of the secret:
# AZURE_CLIENT_CERTIFICATE_PATH=/etc/ngcdb/collect-azure.pem
NGCDB_URL=https://ngcdb.example.local
NGCDB_TOKEN=<an ngcdb write token>
```

```sh
collect-azure -env-file /etc/ngcdb/azure.env -dry-run   # print the requests, send nothing
collect-azure -env-file /etc/ngcdb/azure.env            # send them
```

| Flag | Default | |
|---|---|---|
| `-subscription ID` | every subscription the principal sees | collect only these (repeatable) |
| `-app-settings` | off | read function apps' storage account (above) |
| `-entra` | off | also read the tenant's app registrations from Microsoft Graph (above) |
| `-entra-prefix PREFIX` | every app registration | with `-entra`, only those whose name starts with it (repeatable, ignoring case) |
| `-graph-url` | Microsoft Graph | another cloud's Graph endpoint |
| `-source` | `azure` | the ingest source name |
| `-ngcdb-url`, `-ngcdb-token-file` | `NGCDB_URL`, `NGCDB_TOKEN` | where to send |
| `-login-url`, `-arm-url` | Azure public cloud | another cloud's endpoints |
| `-timeout` | `1m` | per HTTP request |
| `-dry-run` | | print the requests as JSON instead of sending |
| `-every` | `0` (once) | keep running, once per interval (at least `1m`); a failed run is tried again after a minute, then doubling |

The ngcdb token needs `write`: the subnets go to
`PUT /api/v1/managed-prefixes/azure`, which a narrow `ingest` token can't
call, and the collector sends one scope per subscription (and one per
tenant with `-entra`), while an ingest token has one fixed scope. With an
ingest token (`ngcdb token create -scopes ingest -source azure -types …`,
types `vm,app_service_site,app_service_plan,aks_cluster,storage_account,azure_sql_server,cosmosdb_account,database,logic_app_workflow,api_connection,api_management_service,api_management_api,servicebus_namespace,servicebus_entity,event_grid_topic`,
ingest scope `subscription=<id>`) the CIs of that one subscription still
arrive (run it with `-subscription <id>`, without `-entra`), but every run
logs the prefixes as failed and exits 1.

Apply the infra schema pack first: it holds the Azure types in
`schema-packs/infra/azure`.

Hourly from cron is plenty. Resource Graph reflects changes within minutes,
and a deleted resource goes stale after `NGCDB_STALE_AFTER_RUNS` runs
(default 3).

```cron
17 * * * *  ngcdb  /usr/local/bin/collect-azure -env-file /etc/ngcdb/azure.env
```

Or, with no cron or other host, run it in the server's compose project:
the image holds it, and the `azure` profile starts it with `-every 1h`
and its settings from `collect-azure.env` (docs/deploy.md, "Collectors").

Exit codes: 0 when every subscription was sent; 1 when something failed
(nothing sent, a subscription read only in part, or items the server
rejected); 2 for bad usage.

### When something can't be read

| What fails | What the collector does |
|---|---|
| Signing in, or listing subscriptions | Sends nothing and exits 1. Entra ID's error (`AADSTS…`) is logged, never the secret. |
| Any Resource Graph query (after retries) | Sends nothing and exits 1. A snapshot missing a type would mark all of it stale. |
| Throttling (429) or a 5xx | Retries up to four times, waiting as long as `Retry-After` or Resource Graph's quota reset says (at most a minute). |
| A subscription given with `-subscription` that the principal can't see | Logs it, sends the others and exits 1. |
| A function app's settings (`-app-settings`) | Sends that subscription as a **delta**, so nothing goes stale this run and the site keeps its edges. Logs a warning and exits 1. |
| Listing a Cosmos DB account's databases | Sends that subscription as a **delta**, so the account's databases don't go stale this run. Logs a warning and exits 1. |
| Microsoft Graph with `-entra` (no `Application.Read.All`, or any error after retries) | Sends no tenant snapshot, so no principal goes stale; the subscriptions are still sent. Exits 1. |
| Sending a subscription's prefixes (`PUT /api/v1/managed-prefixes/azure`) | Logs it and exits 1; the subscription's snapshot is still sent. A server without the endpoint (before v0.1.41) answers 404: upgrade it. |
| A subscription with no resources | Sends an empty snapshot, so what was deleted there goes stale. |

## Tests

`go test ./cmd/collect-azure` runs against a fake Entra ID and ARM
(`fakeazure_test.go`, `testdata/resources.json`, made-up names and
all-zero IDs). `go test -tags=integration ./cmd/collect-azure` also sends
to a real ngcdb with the infra pack. That run checks impact through the
new edges, that a second run writes nothing, and that a deleted resource
goes stale.
