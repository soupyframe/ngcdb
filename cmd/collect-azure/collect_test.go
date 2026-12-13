// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/soupyframe/ngcdb/ingest"
)

// dryRun runs the collector against the fake with -dry-run and returns
// the exit code, the requests it printed and its log.
func dryRun(t *testing.T, f *fakeAzure, env map[string]string, args ...string) (int, []ingest.Request, string) {
	t.Helper()
	code, reqs, _, log := dryRunAll(t, f, env, args...)
	return code, reqs, log
}

// dryRunAll is dryRun with the prefix sets it printed too.
func dryRunAll(t *testing.T, f *fakeAzure, env map[string]string, args ...string) (int, []ingest.Request, []prefixSet, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), f.args(append([]string{"-dry-run"}, args...)...), f.env(env), &stdout, &stderr)
	var reqs []ingest.Request
	var sets []prefixSet
	dec := json.NewDecoder(&stdout)
	for dec.More() {
		var raw map[string]json.RawMessage
		require.NoError(t, dec.Decode(&raw))
		b, err := json.Marshal(raw)
		require.NoError(t, err)
		if _, ok := raw["prefixes"]; ok {
			var ps prefixSet
			require.NoError(t, json.Unmarshal(b, &ps))
			sets = append(sets, ps)
			continue
		}
		var r ingest.Request
		require.NoError(t, json.Unmarshal(b, &r))
		reqs = append(reqs, r)
	}
	return code, reqs, sets, stderr.String()
}

// item finds the item of a type and name in a request.
func item(t *testing.T, req ingest.Request, typ, name string) ingest.Item {
	t.Helper()
	for _, it := range req.Items {
		if it.Type == typ && it.Name == name {
			return it
		}
	}
	t.Fatalf("no %s %s in the request", typ, name)
	return ingest.Item{}
}

// value decodes one observed attribute.
func value[T any](t *testing.T, it ingest.Item, key string) T {
	t.Helper()
	raw, ok := it.Observed[key]
	require.True(t, ok, "%s %s has no %s", it.Type, it.Name, key)
	var v T
	require.NoError(t, json.Unmarshal(raw, &v))
	return v
}

func rid(rest string) string {
	return rid2("rg-shop", rest)
}

// rid2 is rid in another resource group.
func rid2(rg, rest string) string {
	return "/subscriptions/" + subA + "/resourcegroups/" + rg + "/providers/" + rest
}

func TestCollectOneSnapshotPerSubscription(t *testing.T) {
	f := newFakeAzure(t)
	code, reqs, log := dryRun(t, f, nil)
	require.Equal(t, 0, code, log)
	require.Len(t, reqs, 2)

	a, b := reqs[0], reqs[1]
	assert.Equal(t, "snapshot", a.Mode)
	assert.Equal(t, map[string]string{"subscription": subA}, a.Scope)
	// An empty subscription is still a snapshot, so what was deleted there goes stale.
	assert.Equal(t, map[string]string{"subscription": subB}, b.Scope)
	assert.Equal(t, "snapshot", b.Mode)
	assert.Empty(t, b.Items)
	assert.NotNil(t, b.Items, "items is [], not null")

	var order []string
	for _, it := range a.Items {
		order = append(order, it.Type+"/"+it.Name)
	}
	// Plans before the sites that run on them, servers and accounts before
	// their databases; sorted by ID within a type. No master database.
	assert.Equal(t, []string{"app_service_plan/plan-shop", "storage_account/stshop01", "aks_cluster/aks-shop",
		"servicebus_namespace/sb-shop", "servicebus_entity/audit", "servicebus_entity/invoices", "servicebus_entity/events",
		"event_grid_topic/orders-events", "event_grid_topic/stshop01-events",
		"azure_sql_server/sql-shop", "azure_sql_server/sqlmi-shop", "cosmosdb_account/cosmos-sessions", "cosmosdb_account/cosmos-shop",
		"database/orders", "database/shopdb", "database/ledger", "database/sessions", "database/carts", "database/catalog",
		"vm/app01", "vm/app02", "app_service_site/shop-func", "app_service_site/shop-web",
		"api_connection/conn-blob", "api_connection/conn-o365", "api_connection/conn-sb", "api_connection/conn-sql",
		"logic_app_workflow/wf-archive", "logic_app_workflow/wf-billing", "logic_app_workflow/wf-orders",
		"api_management_service/apim-shop", "api_management_api/intake", "api_management_api/legacy-soap", "api_management_api/orders"}, order)
	// Every graph query is paged (3 a page here) and asked once per type.
	assert.Equal(t, 1, f.tokens, "the token is cached")

	plan := item(t, a, "app_service_plan", "plan-shop")
	assert.JSONEq(t, `"`+rid("microsoft.web/serverfarms/plan-shop")+`"`, string(plan.Identity["azure_resource_id"]))
	assert.Equal(t, rid("microsoft.web/serverfarms/plan-shop"), value[string](t, plan, "azure_resource_id"))
	assert.Equal(t, subA, value[string](t, plan, "azure_subscription_id"))
	assert.Equal(t, "dev-a", value[string](t, plan, "azure_subscription_name"))
	assert.Equal(t, "rg-shop", value[string](t, plan, "azure_resource_group"))
	assert.Equal(t, "westeurope", value[string](t, plan, "azure_location"))
	assert.Equal(t, map[string]string{"env": "dev", "owner": "team-a"}, value[map[string]string](t, plan, "azure_tags"))
	assert.Equal(t, "P1v3", value[string](t, plan, "sku_name"))
	assert.Equal(t, 2, value[int](t, plan, "worker_count"))
	assert.Equal(t, "linux", value[string](t, plan, "os"))
	assert.Equal(t, 2, value[int](t, plan, "site_count"))

	web := item(t, a, "app_service_site", "shop-web")
	assert.Equal(t, "web_app", value[string](t, web, "site_kind"))
	assert.Equal(t, "linux", value[string](t, web, "os"))
	assert.False(t, value[bool](t, web, "container"))
	assert.Equal(t, "running", value[string](t, web, "power_state"))
	assert.Equal(t, []string{"shop-web.azurewebsites.net", "shop.example.com"}, value[[]string](t, web, "hostnames"))
	assert.Equal(t, "PYTHON|3.11", value[string](t, web, "runtime"))
	assert.Contains(t, value[string](t, web, "vnet_subnet_id"), "/subnets/appintegration")
	assert.NotContains(t, web.Observed, "azure_tags", "no tags, no key")
	// The plan's ID is spelt differently on the site: lower-cased, it matches.
	require.Len(t, web.Relationships, 1)
	assert.Equal(t, "runs_on", web.Relationships[0].Type)
	assert.Equal(t, "app_service_plan", web.Relationships[0].To.Type)
	assert.JSONEq(t, `"`+rid("microsoft.web/serverfarms/plan-shop")+`"`, string(web.Relationships[0].To.Identity["azure_resource_id"]))

	fn := item(t, a, "app_service_site", "shop-func")
	assert.Equal(t, "function_app", value[string](t, fn, "site_kind"))
	assert.Equal(t, "DOTNET-ISOLATED|8.0", value[string](t, fn, "runtime"), "from siteProperties when siteConfig is null")
	// Its plan and the Event Grid topic delivering to one of its functions.
	require.Len(t, fn.Relationships, 2, "no storage edge without -app-settings")

	aks := item(t, a, "aks_cluster", "aks-shop")
	assert.Equal(t, "1.30.4", value[string](t, aks, "kubernetes_version"))
	assert.Equal(t, "running", value[string](t, aks, "power_state"))
	assert.False(t, value[bool](t, aks, "private_cluster"))
	assert.Equal(t, "aks-shop-dns-00000000.hcp.westeurope.azmk8s.io", value[string](t, aks, "api_server_fqdn"))
	pools := value[[]map[string]any](t, aks, "node_pools")
	require.Len(t, pools, 2)
	assert.Equal(t, "system", pools[0]["name"], "sorted by name")
	assert.Equal(t, []any{"1", "2", "3"}, pools[0]["zones"])
	assert.Equal(t, "1.30.4", pools[0]["kubernetes_version"], "the running version")
	assert.EqualValues(t, 0, pools[1]["count"], "a pool scaled to zero says so")
	assert.NotContains(t, pools[1], "min_count")

	st := item(t, a, "storage_account", "stshop01")
	assert.Equal(t, "StorageV2", value[string](t, st, "account_kind"))
	assert.Equal(t, "Standard_LRS", value[string](t, st, "sku_name"))
	assert.False(t, value[bool](t, st, "allow_blob_public_access"))
	assert.NotContains(t, st.Observed, "allow_shared_key_access", "unset in Azure, unset here")
	assert.NotContains(t, st.Observed, "azure_tags", "empty tags are no tags")

	app01 := item(t, a, "vm", "app01")
	assert.Equal(t, "11111111-2222-3333-4444-555555555555", value[string](t, app01, "azure_vm_id"))
	assert.JSONEq(t, `"11111111-2222-3333-4444-555555555555"`, string(app01.Identity["smbios_uuid"]), "vmId is the SMBIOS UUID")
	assert.Equal(t, "Standard_D2s_v5", value[string](t, app01, "vm_size"))
	assert.Equal(t, "running", value[string](t, app01, "power_state"))
	// The primary NIC first, whatever case its VM ID is in.
	assert.Equal(t, []string{"00:0d:3a:00:00:01", "00:0d:3a:00:00:02"}, value[[]string](t, app01, "mac_addresses"))
	assert.Equal(t, []string{"192.0.2.10", "192.0.2.11", "192.0.2.20"}, value[[]string](t, app01, "ip_addresses"))
	assert.Empty(t, app01.Keep)

	app02 := item(t, a, "vm", "app02")
	assert.Equal(t, "66666666-7777-8888-9999-aaaaaaaaaaaa", value[string](t, app02, "azure_vm_id"))
	assert.JSONEq(t, `"66666666-7777-8888-9999-aaaaaaaaaaaa"`, string(app02.Identity["smbios_uuid"]), "lower-cased, as the agent sends it")
	assert.NotContains(t, app02.Observed, "power_state", "deallocating is no state of its own")
	assert.Equal(t, []string{"power_state"}, app02.Keep, "the last state stays")
}

func TestCollectSubscriptionFilter(t *testing.T) {
	f := newFakeAzure(t)
	code, reqs, log := dryRun(t, f, nil, "-subscription", strings.ToUpper(subB))
	require.Equal(t, 0, code, log)
	require.Len(t, reqs, 1)
	assert.Equal(t, subB, reqs[0].Scope["subscription"])

	code, reqs, log = dryRun(t, f, nil, "-subscription", subA, "-subscription", "00000000-0000-0000-0000-0000000000ff")
	assert.Equal(t, 1, code, "a subscription the principal can't see is a failure")
	assert.Contains(t, log, "not visible")
	require.Len(t, reqs, 1, "the visible one is still sent")
}

func TestCollectAppSettings(t *testing.T) {
	f := newFakeAzure(t)
	code, reqs, log := dryRun(t, f, nil, "-app-settings")
	require.Equal(t, 0, code, log)
	fn := item(t, reqs[0], "app_service_site", "shop-func")
	require.Len(t, fn.Relationships, 4, "its plan, its event topic, storage and Service Bus")
	dep := fn.Relationships[2]
	assert.Equal(t, "depends_on", dep.Type)
	assert.Equal(t, "storage_account", dep.To.Type)
	assert.JSONEq(t, `"`+rid("microsoft.storage/storageaccounts/stshop01")+`"`, string(dep.To.Identity["azure_resource_id"]))
	assert.JSONEq(t, `{"impact":"full"}`, string(dep.Attributes), "a function app can't run without its storage")
	// The Service Bus namespace a connection string names: soft, as the
	// app may do more than read it; only the host is kept.
	bus := fn.Relationships[3]
	assert.Equal(t, "servicebus_namespace", bus.To.Type)
	assert.JSONEq(t, `"`+sbShop+`"`, string(bus.To.Identity["azure_resource_id"]))
	assert.Empty(t, bus.Attributes)

	out, _ := json.Marshal(reqs)
	assert.NotContains(t, string(out), fakeSecretText, "the Service Bus key never leaves the collector")
	assert.NotContains(t, string(out), "bm90LWEta2V5", "the account key never leaves the collector")
	assert.NotContains(t, string(out), "AccountKey")
	assert.NotContains(t, log, "bm90LWEta2V5")

	web := item(t, reqs[0], "app_service_site", "shop-web")
	assert.Len(t, web.Relationships, 1, "web apps' settings are not read")
}

func TestCollectAppSettingsForbidden(t *testing.T) {
	f := newFakeAzure(t)
	f.forbidden[siteFunc] = true
	code, reqs, log := dryRun(t, f, nil, "-app-settings")
	assert.Equal(t, 1, code)
	assert.Contains(t, log, "AuthorizationFailed")
	require.Len(t, reqs, 2)
	assert.Equal(t, "delta", reqs[0].Mode, "nothing goes stale on a partial read")
	assert.Equal(t, "snapshot", reqs[1].Mode, "other subscriptions are unaffected")
	fn := item(t, reqs[0], "app_service_site", "shop-func")
	assert.Nil(t, fn.Relationships, "a delta without relationships leaves the site's edges alone")
}

func TestCollectVNets(t *testing.T) {
	f := newFakeAzure(t)
	code, reqs, sets, log := dryRunAll(t, f, nil)
	require.Equal(t, 0, code, log)
	require.Len(t, sets, 2, "one set per subscription, an empty one too")
	assert.Equal(t, map[string]string{"subscription": subB}, sets[1].Scope)
	assert.Empty(t, sets[1].Prefixes)
	assert.NotNil(t, sets[1].Prefixes, "prefixes is [], so what was deleted goes")
	for _, it := range reqs[0].Items {
		assert.NotContains(t, it.Type, "network", "VNets are prefixes, not CIs")
	}

	a := sets[0]
	assert.Equal(t, map[string]string{"subscription": subA}, a.Scope)
	byCIDR := map[string]managedPrefix{}
	var order []string
	for _, p := range a.Prefixes {
		byCIDR[p.Prefix] = p
		order = append(order, p.Prefix)
	}
	vnet := "/subscriptions/" + subA + "/resourcegroups/rg-net/providers/microsoft.network/virtualnetworks/vnet-shop"
	// Two address spaces, three subnets (one with two prefixes); the
	// IPv6 space equal to its only subnet is sent once, as the subnet.
	assert.ElementsMatch(t, []string{"198.18.0.0/16", "198.19.0.0/24", "198.18.1.0/24", "198.18.2.0/27", "198.19.0.0/26", "2001:db8:20::/64"}, order)
	space := byCIDR["198.18.0.0/16"]
	assert.Equal(t, vnet+"|198.18.0.0/16", space.ExternalID)
	assert.Equal(t, "vnet-shop", space.Name)
	assert.Equal(t, "westeurope", space.Site)
	assert.Nil(t, space.Gateway, "an address space has no gateway")
	assert.Contains(t, space.Description, "rg-net")
	app := byCIDR["198.18.1.0/24"]
	assert.Equal(t, vnet+"/subnets/app|198.18.1.0/24", app.ExternalID)
	assert.Equal(t, "vnet-shop/app", app.Name)
	require.NotNil(t, app.Gateway)
	assert.Equal(t, "198.18.1.1", *app.Gateway, "Azure's default gateway")
	assert.Equal(t, vnet+"/subnets/data|198.19.0.0/26", byCIDR["198.19.0.0/26"].ExternalID, "a subnet's second prefix")
	assert.Nil(t, byCIDR["2001:db8:20::/64"].Gateway)
}

func TestCollectEntra(t *testing.T) {
	f := newFakeAzure(t)
	code, reqs, log := dryRun(t, f, nil, "-entra")
	require.Equal(t, 0, code, log)
	require.Len(t, reqs, 3, "two subscriptions, then the tenant")
	e := reqs[2]
	assert.Equal(t, ingest.ModeSnapshot, e.Mode)
	assert.Equal(t, map[string]string{"tenant": fakeTenant}, e.Scope)
	var names []string
	for _, it := range e.Items {
		assert.Equal(t, "service_principal", it.Type)
		names = append(names, it.Name)
	}
	assert.Equal(t, []string{"shop-api", "batch-jobs", "Legacy-Report"}, names, "sorted by appId, every page")

	shop := item(t, e, "service_principal", "shop-api")
	assert.JSONEq(t, `"`+appShop+`"`, string(shop.Identity["azure_app_id"]))
	assert.Equal(t, "00000000-0000-0000-0000-0000000b0001", value[string](t, shop, "azure_object_id"))
	assert.Equal(t, "00000000-0000-0000-0000-0000000a0001", value[string](t, shop, "azure_application_object_id"))
	assert.Equal(t, fakeTenant, value[string](t, shop, "azure_tenant_id"))
	assert.Equal(t, "application", value[string](t, shop, "sp_type"))
	assert.True(t, value[bool](t, shop, "account_enabled"))
	assert.Equal(t, []string{"deploy-pipeline", "pat@example.com"}, value[[]string](t, shop, "owners"))
	creds := value[[]map[string]string](t, shop, "credentials")
	require.Len(t, creds, 4, "the app's secrets and certificate, and the principal's own certificate")
	assert.Equal(t, map[string]string{"kind": "secret", "key_id": "00000000-0000-0000-0000-00000000d001", "display_name": "old",
		"start_date": "2025-01-01T00:00:00Z", "end_date": "2026-01-01T00:00:00Z"}, creds[0], "soonest end first")
	assert.Equal(t, "certificate", creds[1]["kind"])
	assert.Equal(t, "2027-06-01T10:20:30Z", creds[2]["end_date"], "UTC, to the second")
	// The expired secret left behind after the rotation doesn't count.
	assert.Equal(t, "2027-02-01T00:00:00Z", value[string](t, shop, "credential_expires_at"))

	batch := item(t, e, "service_principal", "batch-jobs")
	assert.JSONEq(t, `"`+appBatch+`"`, string(batch.Identity["azure_app_id"]), "lower-cased")
	assert.False(t, value[bool](t, batch, "account_enabled"))
	assert.Equal(t, "2025-01-01T00:00:00Z", value[string](t, batch, "credential_expires_at"), "all expired: the latest end")
	assert.NotContains(t, batch.Observed, "owners")

	legacy := item(t, e, "service_principal", "Legacy-Report")
	assert.NotContains(t, legacy.Observed, "azure_object_id", "no principal in this tenant")
	assert.NotContains(t, legacy.Observed, "account_enabled")
	assert.NotContains(t, legacy.Observed, "credentials")
	assert.NotContains(t, legacy.Observed, "credential_expires_at")
}

// A credential's value never leaves the collector: entries hold only the
// listed keys, and neither a key nor a secret text is anywhere in the request.
func TestCollectEntraNeverSendsCredentialValues(t *testing.T) {
	f := newFakeAzure(t)
	code, reqs, log := dryRun(t, f, nil, "-entra")
	require.Equal(t, 0, code, log)
	allowed := []string{"kind", "key_id", "display_name", "start_date", "end_date"}
	for _, it := range reqs[2].Items {
		raw, ok := it.Observed["credentials"]
		if !ok {
			continue
		}
		var creds []map[string]any
		require.NoError(t, json.Unmarshal(raw, &creds))
		for _, c := range creds {
			for k := range c {
				assert.Contains(t, allowed, k, "%s: credential key %q", it.Name, k)
			}
		}
	}
	body, err := json.Marshal(reqs)
	require.NoError(t, err)
	assert.NotContains(t, string(body), fakeKeyValue)
	assert.NotContains(t, string(body), fakeSecretText)
	assert.NotContains(t, string(body), `"hint"`)
}

func TestCollectEntraPrefix(t *testing.T) {
	f := newFakeAzure(t)
	code, reqs, log := dryRun(t, f, nil, "-entra", "-entra-prefix", "SHOP-", "-entra-prefix", "legacy")
	require.Equal(t, 0, code, log)
	var names []string
	for _, it := range reqs[2].Items {
		names = append(names, it.Name)
	}
	assert.Equal(t, []string{"shop-api", "Legacy-Report"}, names)
}

func TestCollectEntraForbidden(t *testing.T) {
	f := newFakeAzure(t)
	f.graphFail = true
	code, reqs, log := dryRun(t, f, nil, "-entra")
	assert.Equal(t, 1, code)
	assert.Contains(t, log, "Authorization_RequestDenied")
	assert.Len(t, reqs, 2, "the subscriptions are still sent; the tenant is not, so nothing goes stale")
}

func TestCollectEntraOff(t *testing.T) {
	f := newFakeAzure(t)
	code, reqs, log := dryRun(t, f, nil)
	require.Equal(t, 0, code, log)
	assert.Len(t, reqs, 2)
	assert.Empty(t, f.graphHits, "Graph is read only with -entra")
}

func TestCollectDatabases(t *testing.T) {
	f := newFakeAzure(t)
	code, reqs, log := dryRun(t, f, nil)
	require.Equal(t, 0, code, log)
	a := reqs[0]
	hosted := func(it ingest.Item, typ, id string) {
		t.Helper()
		require.Len(t, it.Relationships, 1)
		assert.Equal(t, "hosted_in", it.Relationships[0].Type)
		assert.Equal(t, typ, it.Relationships[0].To.Type)
		assert.JSONEq(t, `"`+id+`"`, string(it.Relationships[0].To.Identity["azure_resource_id"]))
	}
	dataRID := func(path string) string {
		return "/subscriptions/" + subA + "/resourcegroups/rg-data/providers/" + path
	}

	srv := item(t, a, "azure_sql_server", "sql-shop")
	assert.Equal(t, "logical_server", value[string](t, srv, "server_kind"))
	assert.Equal(t, "sql-shop.database.windows.net", value[string](t, srv, "fqdn"))
	assert.Equal(t, "Disabled", value[string](t, srv, "public_network_access"))
	assert.True(t, value[bool](t, srv, "entra_only_auth"))
	for k := range srv.Observed {
		assert.NotContains(t, k, "login", "no logins")
		assert.NotContains(t, k, "admin", "no administrators")
	}

	db := item(t, a, "database", "shopdb")
	assert.JSONEq(t, `"`+dataRID("microsoft.sql/servers/sql-shop/databases/shopdb")+`"`, string(db.Identity["azure_resource_id"]))
	assert.Equal(t, "azure-sql", value[string](t, db, "product"))
	assert.Equal(t, "sql-shop.database.windows.net/shopdb", value[string](t, db, "database_ref"))
	assert.Equal(t, "GP_S_Gen5", value[string](t, db, "sku_name"))
	assert.Equal(t, 32768, value[int](t, db, "max_size_mb"))
	assert.Equal(t, "Geo", value[string](t, db, "backup_redundancy"))
	assert.Equal(t, "Online", value[string](t, db, "status"))
	hosted(db, "azure_sql_server", dataRID("microsoft.sql/servers/sql-shop"))
	assert.Equal(t, "pool-shop", value[string](t, item(t, a, "database", "orders"), "elastic_pool"))

	mi := item(t, a, "azure_sql_server", "sqlmi-shop")
	assert.Equal(t, "managed_instance", value[string](t, mi, "server_kind"))
	assert.Equal(t, 8, value[int](t, mi, "vcores"))
	assert.Equal(t, "BasePrice", value[string](t, mi, "license_type"))
	assert.Contains(t, value[string](t, mi, "vnet_subnet_id"), "/subnets/sqlmi")
	ledger := item(t, a, "database", "ledger")
	assert.Equal(t, "azure-sql-mi", value[string](t, ledger, "product"))
	assert.Equal(t, "sqlmi-shop.0000aaaa.database.windows.net/ledger", value[string](t, ledger, "database_ref"))
	hosted(ledger, "azure_sql_server", dataRID("microsoft.sql/managedinstances/sqlmi-shop"))

	acct := item(t, a, "cosmosdb_account", "cosmos-shop")
	assert.Equal(t, "nosql", value[string](t, acct, "api"))
	assert.Equal(t, "serverless", value[string](t, acct, "capacity_mode"))
	assert.Equal(t, "Session", value[string](t, acct, "consistency_level"))
	assert.Equal(t, []string{"westeurope"}, value[[]string](t, acct, "write_locations"))
	assert.Equal(t, []string{"westeurope", "northeurope"}, value[[]string](t, acct, "read_locations"), "by failover priority")
	assert.True(t, value[bool](t, acct, "local_auth_disabled"))
	assert.Equal(t, "Continuous", value[string](t, acct, "backup_policy"))
	sess := item(t, a, "cosmosdb_account", "cosmos-sessions")
	assert.Equal(t, "mongodb", value[string](t, sess, "api"))
	assert.Equal(t, "provisioned", value[string](t, sess, "capacity_mode"))

	catalog := item(t, a, "database", "catalog")
	assert.Equal(t, "cosmosdb", value[string](t, catalog, "product"))
	assert.Equal(t, "cosmos-shop.documents.azure.com/catalog", value[string](t, catalog, "database_ref"))
	assert.Equal(t, "westeurope", value[string](t, catalog, "azure_location"), "the account's region")
	assert.Equal(t, "rg-data", value[string](t, catalog, "azure_resource_group"))
	hosted(catalog, "cosmosdb_account", cosmosShop)
	hosted(item(t, a, "database", "sessions"), "cosmosdb_account", cosmosSess)
}

func TestCollectLogicApps(t *testing.T) {
	f := newFakeAzure(t)
	code, reqs, log := dryRun(t, f, nil)
	require.Equal(t, 0, code, log)
	a := reqs[0]
	flowRID := func(path string) string {
		return "/subscriptions/" + subA + "/resourcegroups/rg-flow/providers/" + path
	}
	edge := func(e ingest.Edge, typ, id, attrs string) {
		t.Helper()
		assert.Equal(t, "depends_on", e.Type)
		assert.Equal(t, typ, e.To.Type)
		assert.JSONEq(t, `"`+id+`"`, string(e.To.Identity["azure_resource_id"]))
		if attrs == "" {
			assert.Empty(t, e.Attributes)
		} else {
			assert.JSONEq(t, attrs, string(e.Attributes))
		}
	}
	const hard = `{"impact":"full"}`

	// A SQL connection names its server and database: the connection
	// can't work without that database (the server's FQDN in any case).
	sqlConn := item(t, a, "api_connection", "conn-sql")
	assert.Equal(t, "sql", value[string](t, sqlConn, "api_name"))
	assert.Equal(t, "SQL Server", value[string](t, sqlConn, "api_display_name"))
	assert.Equal(t, "Connected", value[string](t, sqlConn, "status"))
	assert.Equal(t, "sql-shop.database.windows.net/shopdb", value[string](t, sqlConn, "target"))
	require.Len(t, sqlConn.Relationships, 1)
	edge(sqlConn.Relationships[0], "database", rid2("rg-data", "microsoft.sql/servers/sql-shop/databases/shopdb"), hard)
	assert.NotContains(t, sqlConn.Observed, "username", "no other parameters")

	blob := item(t, a, "api_connection", "conn-blob")
	assert.Equal(t, "stshop01", value[string](t, blob, "target"))
	require.Len(t, blob.Relationships, 1)
	edge(blob.Relationships[0], "storage_account", rid("microsoft.storage/storageaccounts/stshop01"), hard)

	// A connector to something ngcdb doesn't hold: a CI, no edge.
	o365 := item(t, a, "api_connection", "conn-o365")
	assert.Equal(t, "office365", value[string](t, o365, "api_name"))
	assert.Equal(t, "Error", value[string](t, o365, "status"), "from statuses without overallStatus")
	assert.NotContains(t, o365.Observed, "target")
	assert.Empty(t, o365.Relationships)
	assert.NotNil(t, o365.Relationships, "[] replaces earlier edges")

	wf := item(t, a, "logic_app_workflow", "wf-orders")
	assert.Equal(t, "enabled", value[string](t, wf, "state"))
	assert.Equal(t, "Standard", value[string](t, wf, "sku_name"))
	assert.Equal(t, []string{"ApiConnection"}, value[[]string](t, wf, "trigger_types"))
	assert.Equal(t, []string{"office365", "sql"}, value[[]string](t, wf, "connector_apis"))
	assert.Equal(t, "2026-11-30T09:15:02.1234567Z", value[string](t, wf, "changed_at"))
	// Its trigger's connection is hard, an action's soft; two keys for one
	// connection are one edge. Then what its actions call, however
	// nested: a function app, a child workflow (not one an expression
	// picks) and a database a SQL action's path names ("default" doesn't).
	// Last, the Event Grid topic whose webhook calls its trigger.
	require.Len(t, wf.Relationships, 6)
	edge(wf.Relationships[0], "api_connection", flowRID("microsoft.web/connections/conn-o365"), hard)
	edge(wf.Relationships[1], "api_connection", flowRID("microsoft.web/connections/conn-sql"), "")
	edge(wf.Relationships[2], "app_service_site", siteFunc, "")
	edge(wf.Relationships[3], "logic_app_workflow", flowRID("microsoft.logic/workflows/wf-archive"), "")
	edge(wf.Relationships[4], "database", rid2("rg-data", "microsoft.sql/servers/sql-shop/databases/orders"), "")
	edge(wf.Relationships[5], "event_grid_topic", rid2("rg-msg", "microsoft.eventgrid/topics/orders-events"), "")

	archive := item(t, a, "logic_app_workflow", "wf-archive")
	assert.Equal(t, "disabled", value[string](t, archive, "state"))
	assert.Equal(t, []string{"Request"}, value[[]string](t, archive, "trigger_types"))
	require.Len(t, archive.Relationships, 1)
	edge(archive.Relationships[0], "api_connection", flowRID("microsoft.web/connections/conn-blob"), "")

	// Neither the definition nor other parameters are sent: they may
	// hold secrets.
	for _, it := range a.Items {
		b, err := json.Marshal(it)
		require.NoError(t, err)
		assert.NotContains(t, string(b), fakeSecretText, it.Name)
		assert.NotContains(t, string(b), "definition", it.Name)
	}
}

func TestCollectAPIManagement(t *testing.T) {
	f := newFakeAzure(t)
	code, reqs, log := dryRun(t, f, nil)
	require.Equal(t, 0, code, log)
	a := reqs[0]
	assert.Equal(t, "snapshot", a.Mode)

	svc := item(t, a, "api_management_service", "apim-shop")
	assert.Equal(t, "Developer", value[string](t, svc, "sku_name"))
	assert.Equal(t, 1, value[int](t, svc, "sku_capacity"))
	assert.Equal(t, "https://apim-shop.azure-api.net", value[string](t, svc, "gateway_url"))
	// The gateway's own and custom host names, not the portal's.
	assert.Equal(t, []string{"apim-shop.azure-api.net", "api.example.com"}, value[[]string](t, svc, "hostnames"))
	assert.Equal(t, []string{"203.0.113.40"}, value[[]string](t, svc, "public_ip_addresses"))
	assert.Equal(t, "external", value[string](t, svc, "vnet_type"))
	assert.Contains(t, value[string](t, svc, "vnet_subnet_id"), "/subnets/apim")
	assert.Equal(t, []string{"northeurope"}, value[[]string](t, svc, "additional_locations"))
	b, err := json.Marshal(svc)
	require.NoError(t, err)
	assert.NotContains(t, string(b), "someone@example.com", "no publisher contact")

	publishedOn := func(it ingest.Item) {
		t.Helper()
		require.NotEmpty(t, it.Relationships)
		assert.Equal(t, "published_on", it.Relationships[0].Type)
		assert.JSONEq(t, `"`+apimShop+`"`, string(it.Relationships[0].To.Identity["azure_resource_id"]))
	}

	// On a function app: found by its host name, the code left out.
	orders := item(t, a, "api_management_api", "orders")
	assert.Equal(t, "Orders", value[string](t, orders, "display_name"))
	assert.Equal(t, "http", value[string](t, orders, "api_type"), "http when Azure leaves type out")
	assert.Equal(t, []string{"https"}, value[[]string](t, orders, "protocols"))
	assert.Equal(t, "https://shop-func.azurewebsites.net/api", value[string](t, orders, "backend_url"))
	assert.True(t, value[bool](t, orders, "subscription_required"))
	assert.Equal(t, "westeurope", value[string](t, orders, "azure_location"), "the instance's region")
	assert.Equal(t, "rg-api", value[string](t, orders, "azure_resource_group"))
	publishedOn(orders)
	require.Len(t, orders.Relationships, 2)
	assert.Equal(t, "depends_on", orders.Relationships[1].Type)
	assert.Equal(t, "app_service_site", orders.Relationships[1].To.Type)
	assert.JSONEq(t, `"`+siteFunc+`"`, string(orders.Relationships[1].To.Identity["azure_resource_id"]))
	assert.JSONEq(t, `{"impact":"full"}`, string(orders.Relationships[1].Attributes), "an API can't work without its backend")

	// On a Logic App: found by its access endpoint (ignoring case; the
	// path keeps its own), the sig left out.
	intake := item(t, a, "api_management_api", "intake")
	assert.Equal(t, "v2", value[string](t, intake, "api_version"))
	assert.Equal(t, "https://prod-12.westeurope.logic.azure.com/workflows/0A1B2C3D4E5F/triggers/manual/paths/invoke",
		value[string](t, intake, "backend_url"))
	require.Len(t, intake.Relationships, 2)
	assert.Equal(t, "logic_app_workflow", intake.Relationships[1].To.Type)
	assert.JSONEq(t, `"`+rid2("rg-flow", "microsoft.logic/workflows/wf-orders")+`"`, string(intake.Relationships[1].To.Identity["azure_resource_id"]))

	// A backend ngcdb doesn't hold: the URL, no edge.
	soap := item(t, a, "api_management_api", "legacy-soap")
	assert.Equal(t, "soap", value[string](t, soap, "api_type"))
	assert.Equal(t, "http://api01.example.local:8080/soap", value[string](t, soap, "backend_url"))
	publishedOn(soap)
	assert.Len(t, soap.Relationships, 1)

	for _, it := range a.Items {
		b, err := json.Marshal(it)
		require.NoError(t, err)
		assert.NotContains(t, string(b), fakeSecretText, it.Name)
		assert.NotContains(t, string(b), "rev=2", "only the current revision")
	}
}

func TestCollectAPIManagementForbidden(t *testing.T) {
	f := newFakeAzure(t)
	f.forbidden[apimShop] = true
	code, reqs, log := dryRun(t, f, nil)
	assert.Equal(t, 1, code, log)
	assert.Contains(t, log, "api management apim-shop: apis")
	// A delta: the APIs listed before are left alone, the instance is sent.
	assert.Equal(t, "delta", reqs[0].Mode)
	item(t, reqs[0], "api_management_service", "apim-shop")
	for _, it := range reqs[0].Items {
		assert.NotEqual(t, "api_management_api", it.Type)
	}
}

func TestBackendURL(t *testing.T) {
	for in, want := range map[string]string{
		"https://Host.example.com:443/a/b/?x=1#f": "https://host.example.com/a/b",
		"http://user:pw@host.example.com:8080":    "http://host.example.com:8080",
		"https://host.example.com:8443/":          "https://host.example.com:8443",
	} {
		assert.Equal(t, want, backendURL(in).String(), in)
	}
	for _, in := range []string{"", "not a url", "ftp://host.example.com", "/relative"} {
		assert.Nil(t, backendURL(in), in)
	}
}

func TestCollectServiceBus(t *testing.T) {
	f := newFakeAzure(t)
	code, reqs, log := dryRun(t, f, nil)
	require.Equal(t, 0, code, log)
	a := reqs[0]
	assert.Equal(t, "snapshot", a.Mode)
	msgRID := func(rest string) string { return rid2("rg-msg", "microsoft.servicebus/namespaces/sb-shop"+rest) }
	inNamespace := func(it ingest.Item) {
		t.Helper()
		require.NotEmpty(t, it.Relationships)
		assert.Equal(t, "in_namespace", it.Relationships[0].Type)
		assert.JSONEq(t, `"`+sbShop+`"`, string(it.Relationships[0].To.Identity["azure_resource_id"]))
	}
	dep := func(e ingest.Edge, typ, id, attrs string) {
		t.Helper()
		assert.Equal(t, "depends_on", e.Type)
		assert.Equal(t, typ, e.To.Type)
		assert.JSONEq(t, `"`+id+`"`, string(e.To.Identity["azure_resource_id"]))
		if attrs == "" {
			assert.Empty(t, e.Attributes)
		} else {
			assert.JSONEq(t, attrs, string(e.Attributes))
		}
	}

	ns := item(t, a, "servicebus_namespace", "sb-shop")
	assert.Equal(t, "Standard", value[string](t, ns, "sku_name"))
	assert.Equal(t, "sb-shop.servicebus.windows.net", value[string](t, ns, "hostname"))
	assert.Equal(t, "Active", value[string](t, ns, "status"))
	assert.False(t, value[bool](t, ns, "local_auth_disabled"))

	inv := item(t, a, "servicebus_entity", "invoices")
	assert.Equal(t, "queue", value[string](t, inv, "entity_kind"))
	assert.Equal(t, 1024, value[int](t, inv, "max_size_mb"))
	assert.Equal(t, 10, value[int](t, inv, "max_delivery_count"))
	assert.True(t, value[bool](t, inv, "dead_letter_on_expiry"))
	assert.Equal(t, "P14D", value[string](t, inv, "default_message_ttl"))
	assert.Equal(t, "westeurope", value[string](t, inv, "azure_location"), "the namespace's region")
	inNamespace(inv)
	require.Len(t, inv.Relationships, 2, "and the Event Grid topic delivering to it")
	dep(inv.Relationships[1], "event_grid_topic", rid2("rg-shop", "microsoft.eventgrid/systemtopics/stshop01-events"), "")

	// A queue that forwards its dead letters depends on where they go.
	audit := item(t, a, "servicebus_entity", "audit")
	inNamespace(audit)
	require.Len(t, audit.Relationships, 2)
	dep(audit.Relationships[1], "servicebus_entity", msgRID("/queues/invoices"), "")

	// A topic lists its subscriptions; one forwarding (whatever its case)
	// makes the topic depend on the queue, one forwarding to another
	// namespace is not followed.
	ev := item(t, a, "servicebus_entity", "events")
	assert.Equal(t, "topic", value[string](t, ev, "entity_kind"))
	assert.True(t, value[bool](t, ev, "duplicate_detection"))
	assert.NotContains(t, ev.Observed, "requires_session", "a topic's sessions are per subscription")
	subs := value[[]map[string]any](t, ev, "subscriptions")
	require.Len(t, subs, 3)
	assert.Equal(t, "billing", subs[0]["name"], "sorted by name")
	assert.Equal(t, true, subs[0]["requires_session"])
	assert.Equal(t, "Disabled", subs[1]["status"])
	assert.NotContains(t, subs[0], "forward_to", "a CI's name is an edge, not an attribute")
	require.Len(t, ev.Relationships, 2)
	dep(ev.Relationships[1], "servicebus_entity", msgRID("/queues/audit"), "")

	// A managed identity connection names its namespace.
	conn := item(t, a, "api_connection", "conn-sb")
	assert.Equal(t, "servicebus", value[string](t, conn, "api_name"))
	assert.Equal(t, "sb-shop.servicebus.windows.net", value[string](t, conn, "target"))
	require.Len(t, conn.Relationships, 1)
	dep(conn.Relationships[0], "servicebus_namespace", sbShop, `{"impact":"full"}`)

	// A workflow depends on the topic its trigger reads (hard) and the
	// queue an action sends to (soft), found through its connection's
	// namespace, whatever the name's case; a queue the namespace hasn't
	// got is skipped.
	wf := item(t, a, "logic_app_workflow", "wf-billing")
	require.Len(t, wf.Relationships, 3)
	dep(wf.Relationships[0], "api_connection", rid2("rg-flow", "microsoft.web/connections/conn-sb"), `{"impact":"full"}`)
	dep(wf.Relationships[1], "servicebus_entity", msgRID("/queues/invoices"), "")
	dep(wf.Relationships[2], "servicebus_entity", msgRID("/topics/events"), `{"impact":"full"}`)

	// Counts, sizes and access times change every run: never sent.
	for _, it := range a.Items {
		b, err := json.Marshal(it)
		require.NoError(t, err)
		for _, s := range []string{"activeMessageCount", "4096", "2026-12-04T04:00:00Z"} {
			assert.NotContains(t, string(b), s, it.Name)
		}
	}
}

func TestCollectServiceBusForbidden(t *testing.T) {
	f := newFakeAzure(t)
	f.forbidden[sbShop] = true
	code, reqs, log := dryRun(t, f, nil)
	assert.Equal(t, 1, code, log)
	assert.Contains(t, log, "service bus sb-shop: queues and topics")
	assert.Equal(t, "delta", reqs[0].Mode, "the queues and topics listed before are left alone")
	item(t, reqs[0], "servicebus_namespace", "sb-shop")
	for _, it := range reqs[0].Items {
		assert.NotEqual(t, "servicebus_entity", it.Type)
	}
	// Nothing names an entity the run couldn't list.
	wf := item(t, reqs[0], "logic_app_workflow", "wf-billing")
	for _, e := range wf.Relationships {
		assert.NotEqual(t, "servicebus_entity", e.To.Type)
	}
}

func TestCollectEventGrid(t *testing.T) {
	f := newFakeAzure(t)
	code, reqs, log := dryRun(t, f, nil)
	require.Equal(t, 0, code, log)
	a := reqs[0]
	assert.Contains(t, f.graph, typeEGTopic)
	assert.Contains(t, f.graph, typeEGSystemTopic)
	assert.Contains(t, f.graph, typeEGDomain)

	// A system topic: its source's kind, the subscriptions as a list
	// sorted by name (event types sorted too), and a soft edge to the
	// storage account whose events it publishes.
	st := item(t, a, "event_grid_topic", "stshop01-events")
	assert.Equal(t, "system", value[string](t, st, "topic_kind"))
	assert.Equal(t, "Microsoft.Storage.StorageAccounts", value[string](t, st, "source_type"))
	assert.NotContains(t, st.Observed, "endpoint")
	subs := value[[]map[string]any](t, st, "subscriptions")
	require.Len(t, subs, 3)
	assert.Equal(t, map[string]any{"name": "Archive", "endpoint_type": "StorageQueue", "status": "Succeeded"}, subs[0])
	assert.Equal(t, map[string]any{"name": "blob-to-func", "endpoint_type": "AzureFunction", "status": "Succeeded",
		"event_types": []any{"Microsoft.Storage.BlobCreated", "Microsoft.Storage.BlobDeleted"}}, subs[1])
	assert.Equal(t, "ServiceBusQueue", subs[2]["endpoint_type"], "delivered with a managed identity")
	require.Len(t, st.Relationships, 1)
	assert.Equal(t, "depends_on", st.Relationships[0].Type)
	assert.Equal(t, "storage_account", st.Relationships[0].To.Type)
	assert.JSONEq(t, `"`+rid("microsoft.storage/storageaccounts/stshop01")+`"`, string(st.Relationships[0].To.Identity["azure_resource_id"]))
	assert.Empty(t, st.Relationships[0].Attributes)

	// A custom topic: where publishers send, how, and webhook hosts only.
	ot := item(t, a, "event_grid_topic", "orders-events")
	assert.Equal(t, "custom", value[string](t, ot, "topic_kind"))
	assert.Equal(t, "https://orders-events.westeurope-1.eventgrid.azure.net/api/events", value[string](t, ot, "endpoint"))
	assert.Equal(t, "CloudEventSchemaV1_0", value[string](t, ot, "input_schema"))
	assert.True(t, value[bool](t, ot, "local_auth_disabled"))
	subs = value[[]map[string]any](t, ot, "subscriptions")
	require.Len(t, subs, 2)
	assert.Equal(t, "prod-12.westeurope.logic.azure.com", subs[0]["endpoint_host"])
	assert.Equal(t, "hooks.example.com", subs[1]["endpoint_host"])
	assert.Empty(t, ot.Relationships, "a topic's handlers carry the edges")
	assert.NotNil(t, ot.Relationships, "[] replaces earlier edges")

	// The handlers depend on the topics (asserted with each handler's
	// other edges): shop-func by its function, the invoices queue, and
	// wf-orders by its trigger URL.
	topicEdge := func(it ingest.Item, id string) {
		t.Helper()
		assert.True(t, slices.ContainsFunc(it.Relationships, func(e ingest.Edge) bool {
			return e.Type == "depends_on" && e.To.Type == "event_grid_topic" && string(e.To.Identity["azure_resource_id"]) == `"`+id+`"`
		}), "%s depends on %s", it.Name, id)
	}
	topicEdge(item(t, a, "app_service_site", "shop-func"), egStorage)
	topicEdge(item(t, a, "servicebus_entity", "invoices"), egStorage)
	topicEdge(item(t, a, "logic_app_workflow", "wf-orders"), egOrders)

	// No webhook key, user info or path is sent.
	for _, it := range a.Items {
		b, err := json.Marshal(it)
		require.NoError(t, err)
		assert.NotContains(t, string(b), fakeSecretText)
		assert.NotContains(t, string(b), "/ngcdb")
	}
}

func TestCollectEventGridForbidden(t *testing.T) {
	f := newFakeAzure(t)
	f.forbidden[egStorage] = true
	code, reqs, log := dryRun(t, f, nil)
	assert.Equal(t, 1, code, log)
	assert.Contains(t, log, "event grid stshop01-events: event subscriptions")
	assert.Equal(t, "delta", reqs[0].Mode, "nothing goes stale")
	st := item(t, reqs[0], "event_grid_topic", "stshop01-events")
	assert.NotContains(t, st.Observed, "subscriptions")
	assert.Equal(t, []string{"subscriptions"}, st.Keep, "its list is kept as it was")
	// The other topic's handler still has its edge.
	wf := item(t, reqs[0], "logic_app_workflow", "wf-orders")
	assert.Equal(t, "event_grid_topic", wf.Relationships[len(wf.Relationships)-1].To.Type)
}

func TestSBHost(t *testing.T) {
	for in, want := range map[string]string{
		"https://NS-1.servicebus.windows.net:443/":                       "ns-1.servicebus.windows.net",
		"Endpoint=sb://ns.servicebus.windows.net/;SharedAccessKeyName=x": "ns.servicebus.windows.net",
		"ns.servicebus.windows.net":                                      "ns.servicebus.windows.net",
		"https://ns.blob.core.windows.net":                               "",
		"":                                                               "",
	} {
		assert.Equal(t, want, sbHost(in), in)
	}
	assert.Equal(t, "orders", sbEntityName("/@{encodeURIComponent(encodeURIComponent('Orders'))}/messages"))
	assert.Equal(t, "", sbEntityName("/v2/datasets/x/tables"))
}

func TestReadDefinition(t *testing.T) {
	u := readDefinition(json.RawMessage(`{
	  "triggers": {"t": {"type": "ApiConnectionWebhook", "inputs": {"host": {"connection": {"referenceName": "servicebus"}}}}},
	  "actions": {"s": {"type": "Switch", "cases": {"a": {"actions": {"f": {"type": "Function",
	    "inputs": {"function": {"id": "/subscriptions/x/resourceGroups/r/providers/Microsoft.Web/sites/App/functions/F"}}}}}},
	    "default": {"actions": {"u": {"type": "Until", "actions": {"w": {"type": "Workflow",
	      "inputs": {"host": {"workflow": {"id": "[resourceId('Microsoft.Logic/workflows', 'x')]"}}}}}}}}}}}`))
	assert.Equal(t, []string{"servicebus"}, u.triggerConns)
	assert.Equal(t, []string{"ApiConnectionWebhook"}, u.triggerTypes)
	assert.Equal(t, []string{"/subscriptions/x/resourcegroups/r/providers/microsoft.web/sites/app"}, u.sites)
	assert.Empty(t, u.workflows, "a template expression is no ID")
	assert.Equal(t, workflowUses{}, readDefinition(json.RawMessage(`null`)))
}

func TestCollectCosmosForbidden(t *testing.T) {
	f := newFakeAzure(t)
	f.forbidden[cosmosShop] = true
	code, reqs, log := dryRun(t, f, nil)
	assert.Equal(t, 1, code)
	assert.Contains(t, log, "cosmos-shop")
	assert.Contains(t, log, "AuthorizationFailed")
	require.Len(t, reqs, 2)
	assert.Equal(t, "delta", reqs[0].Mode, "the account's databases don't go stale")
	assert.Equal(t, "snapshot", reqs[1].Mode)
	item(t, reqs[0], "cosmosdb_account", "cosmos-shop")
	item(t, reqs[0], "database", "sessions")
	for _, it := range reqs[0].Items {
		assert.NotEqual(t, "catalog", it.Name)
	}
}

func TestCollectQueryFailureSendsNothing(t *testing.T) {
	f := newFakeAzure(t)
	f.failType = typeStorage
	code, reqs, log := dryRun(t, f, nil)
	assert.Equal(t, 1, code)
	assert.Empty(t, reqs, "a snapshot missing a type would mark all of it stale")
	assert.Contains(t, log, "nothing sent")
}

func TestCollectBadSecret(t *testing.T) {
	f := newFakeAzure(t)
	code, reqs, log := dryRun(t, f, map[string]string{"AZURE_CLIENT_SECRET": "wrong"})
	assert.Equal(t, 1, code)
	assert.Empty(t, reqs)
	assert.Contains(t, log, "AADSTS7000215")
	assert.NotContains(t, log, "Trace ID", "only the first line of the description")
	assert.NotContains(t, log, "wrong")
}

func TestUsage(t *testing.T) {
	f := newFakeAzure(t)
	for name, tc := range map[string]struct {
		env  map[string]string
		args []string
		want string
	}{
		"no tenant":        {env: map[string]string{"AZURE_TENANT_ID": ""}, want: "AZURE_TENANT_ID"},
		"both secrets":     {env: map[string]string{"AZURE_CLIENT_CERTIFICATE_PATH": "x.pem"}, want: "one of"},
		"bad client":       {env: map[string]string{"AZURE_CLIENT_ID": "app"}, want: "GUID"},
		"bad sub":          {args: []string{"-dry-run", "-subscription", "dev-a"}, want: "not a subscription ID"},
		"no ngcdb target":  {want: "NGCDB_TOKEN"},
		"every too short":  {args: []string{"-every", "30s"}, want: "at least 1m"},
		"every in dry run": {args: []string{"-every", "1h", "-dry-run"}, want: "-dry-run"},
	} {
		t.Run(name, func(t *testing.T) {
			var stderr bytes.Buffer
			code := run(context.Background(), f.args(tc.args...), f.env(tc.env), &bytes.Buffer{}, &stderr)
			assert.Equal(t, 2, code)
			assert.Contains(t, stderr.String(), tc.want)
		})
	}
}

func TestEnvFile(t *testing.T) {
	f := newFakeAzure(t)
	path := filepath.Join(t.TempDir(), "azure.env")
	require.NoError(t, os.WriteFile(path, []byte("# dev\nexport AZURE_TENANT_ID="+fakeTenant+"\nAZURE_CLIENT_ID='"+fakeClient+"'\n\nAZURE_CLIENT_SECRET=\""+fakeSecret+"\"\n"), 0o600))
	var stdout, stderr bytes.Buffer
	none := func(string) string { return "" }
	code := run(context.Background(), f.args("-dry-run", "-env-file", path), none, &stdout, &stderr)
	assert.Equal(t, 0, code, stderr.String())

	require.NoError(t, os.WriteFile(path, []byte("AZURE_CLIENT_SECRT=x\n"), 0o600))
	code = run(context.Background(), f.args("-dry-run", "-env-file", path), none, &stdout, &stderr)
	assert.Equal(t, 2, code, "a misspelt key is an error")
	assert.Contains(t, stderr.String(), "azure.env:1")
}

func TestCertificateLogin(t *testing.T) {
	f := newFakeAzure(t)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "collect-azure-test"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	require.NoError(t, err)
	pkcs8, err := x509.MarshalPKCS8PrivateKey(key)
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "sp.pem")
	pemData := append(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8}),
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})...)
	require.NoError(t, os.WriteFile(path, pemData, 0o600))

	f.assertion = func(form map[string]string) bool {
		if form["client_secret"] != "" || form["client_assertion_type"] != "urn:ietf:params:oauth:client-assertion-type:jwt-bearer" {
			return false
		}
		parts := strings.Split(form["client_assertion"], ".")
		if len(parts) != 3 {
			return false
		}
		sig, err := base64.RawURLEncoding.DecodeString(parts[2])
		if err != nil {
			return false
		}
		digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
		if rsa.VerifyPKCS1v15(&key.PublicKey, crypto.SHA256, digest[:], sig) != nil {
			return false
		}
		var header map[string]string
		var claims map[string]any
		h, _ := base64.RawURLEncoding.DecodeString(parts[0])
		c, _ := base64.RawURLEncoding.DecodeString(parts[1])
		if json.Unmarshal(h, &header) != nil || json.Unmarshal(c, &claims) != nil {
			return false
		}
		thumb := sha256.Sum256(der)
		return header["alg"] == "RS256" && header["x5t#S256"] == base64.RawURLEncoding.EncodeToString(thumb[:]) &&
			claims["aud"] == f.srv.URL+"/"+fakeTenant+"/oauth2/v2.0/token" && claims["iss"] == fakeClient && claims["sub"] == fakeClient
	}
	code, reqs, log := dryRun(t, f, map[string]string{"AZURE_CLIENT_SECRET": "", "AZURE_CLIENT_CERTIFICATE_PATH": path})
	require.Equal(t, 0, code, log)
	assert.Len(t, reqs, 2)

	// A key that isn't the certificate's is refused when it is loaded.
	other, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	bad := append(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(other)}),
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})...)
	require.NoError(t, os.WriteFile(path, bad, 0o600))
	_, _, err = loadCertificate(path)
	assert.ErrorContains(t, err, "does not belong")
}

func TestQueryRetriesThrottling(t *testing.T) {
	f := newFakeAzure(t)
	f.throttle = 2
	var waits []time.Duration
	a := &armClient{BaseURL: f.srv.URL, HTTP: http.DefaultClient,
		Creds: &credential{LoginURL: f.srv.URL, Tenant: fakeTenant, ClientID: fakeClient, Secret: fakeSecret,
			Scope: f.srv.URL + "/.default", HTTP: http.DefaultClient},
		sleep: func(_ context.Context, d time.Duration) error { waits = append(waits, d); return nil }}
	rows, err := query[resource](context.Background(), a, graphQuery(typeVM), []string{subA})
	require.NoError(t, err)
	assert.Len(t, rows, 2)
	assert.Equal(t, []time.Duration{time.Second, time.Second}, waits, "Retry-After: 0, at least a second")

	f.throttle = 10
	_, err = query[resource](context.Background(), a, graphQuery(typeVM), []string{subA})
	assert.ErrorContains(t, err, "429")
}

func TestRetryAfter(t *testing.T) {
	h := http.Header{}
	assert.Equal(t, 4*time.Second, retryAfter(h, 2))
	h.Set("x-ms-user-quota-resets-after", "00:00:07")
	assert.Equal(t, 7*time.Second, retryAfter(h, 1))
	h.Set("Retry-After", "300")
	assert.Equal(t, time.Minute, retryAfter(h, 1), "capped")
}

func TestStorageAccountFromSettings(t *testing.T) {
	for want, settings := range map[string]map[string]string{
		"stconn":  {"AzureWebJobsStorage": "DefaultEndpointsProtocol=https;AccountName=StConn;AccountKey=eA==;EndpointSuffix=core.windows.net"},
		"stident": {"AzureWebJobsStorage__accountName": "stident"},
		"sturi":   {"azurewebjobsstorage__blobServiceUri": "https://sturi.blob.core.windows.net"},
		"":        {"AzureWebJobsStorage": "UseDevelopmentStorage=true"},
	} {
		assert.Equal(t, want, storageAccountFromSettings(settings), settings)
	}
	assert.Equal(t, "", storageAccountFromSettings(nil))
}

func TestHelpers(t *testing.T) {
	assert.Equal(t, "00:0d:3a:aa:bb:cc", normaliseMAC("00-0D-3A-AA-BB-CC"))
	assert.Equal(t, "", normaliseMAC("00-0D-3A"))
	assert.Equal(t, "", normaliseMAC("zz-0D-3A-AA-BB-CC"))
	assert.Equal(t, "logic_app", siteKind("functionapp,workflowapp"))
	assert.Equal(t, "function_app", siteKind("functionapp,linux,container"))
	assert.Equal(t, "web_app", siteKind("app,linux"))
	assert.Equal(t, "web_app", siteKind("api"))
	assert.Equal(t, "RG-Mixed", resourceGroup("/subscriptions/x/resourceGroups/RG-Mixed/providers/a/b/c"))
	assert.Equal(t, "deallocated", lowerState("PowerState/deallocated", "running", "deallocated"))
	assert.Equal(t, "", lowerState("PowerState/starting", "running"))
}
