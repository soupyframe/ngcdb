// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/soupyframe/ngcdb/impact"
	"github.com/soupyframe/ngcdb/ingest"
	"github.com/soupyframe/ngcdb/internal/api"
	"github.com/soupyframe/ngcdb/internal/schema"
	"github.com/soupyframe/ngcdb/internal/store"
	"github.com/soupyframe/ngcdb/internal/store/storetest"
)

func TestMain(m *testing.M) { storetest.Main(m) }

const adminToken = "ngcdb_collect_azure_test_token_not_secret"

// ngcdbEnv is a real ngcdb server (API + Postgres) with the infra pack,
// its Azure types included.
type ngcdbEnv struct {
	t     *testing.T
	url   string
	token string // the collector's own token, as the docs say to make it
	dsn   string
}

func newNgcdb(t *testing.T) *ngcdbEnv {
	t.Helper()
	ctx := context.Background()
	st, dsn := storetest.New(t)
	_, err := st.EnsureBootstrapToken(ctx, adminToken)
	require.NoError(t, err)
	a := store.Actor{Name: "token:admin", Source: "api"}
	token, err := st.IssueToken(ctx, a, store.TokenSpec{Name: "collector", Scopes: []string{store.ScopeCollect},
		Grant: &store.Grant{Source: "azure"}})
	require.NoError(t, err)
	pack, err := schema.LoadPaths(filepath.Join("..", "..", "schema-packs", "infra"))
	require.NoError(t, err)
	for _, ct := range pack.CITypes {
		_, _, err := st.PutCIType(ctx, a, ct, false)
		require.NoError(t, err)
	}
	for _, rt := range pack.RelationshipTypes {
		_, _, err := st.PutRelationshipType(ctx, a, rt, false)
		require.NoError(t, err)
	}
	srv := httptest.NewServer(api.New(st, nil, api.WithStaleAfterRuns(1)))
	t.Cleanup(srv.Close)
	return &ngcdbEnv{t: t, url: srv.URL, token: token, dsn: dsn}
}

func (n *ngcdbEnv) get(path string, out any) {
	n.t.Helper()
	req, err := http.NewRequest(http.MethodGet, n.url+path, nil)
	require.NoError(n.t, err)
	req.Header.Set("Authorization", "Bearer "+adminToken)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(n.t, err)
	defer resp.Body.Close()
	require.Equal(n.t, http.StatusOK, resp.StatusCode, path)
	require.NoError(n.t, json.NewDecoder(resp.Body).Decode(out))
}

func (n *ngcdbEnv) ci(typ, name string) store.CI {
	n.t.Helper()
	var cis []store.CI
	n.get("/api/v1/cis?type="+typ+"&name="+url.QueryEscape(name), &cis)
	require.Len(n.t, cis, 1, "%s %s", typ, name)
	var full store.CI
	n.get("/api/v1/cis/"+cis[0].ID, &full)
	return full
}

func (n *ngcdbEnv) changeLogRows() int {
	n.t.Helper()
	conn, err := pgx.Connect(context.Background(), n.dsn)
	require.NoError(n.t, err)
	defer conn.Close(context.Background())
	var count int
	require.NoError(n.t, conn.QueryRow(context.Background(), `SELECT count(*) FROM change_log`).Scan(&count))
	return count
}

// collect runs the command against the fake and the real server.
func (n *ngcdbEnv) collect(f *fakeAzure, args ...string) (int, string) {
	n.t.Helper()
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), f.args(args...), f.env(map[string]string{"NGCDB_URL": n.url, "NGCDB_TOKEN": n.token}), &stdout, &stderr)
	return code, stderr.String()
}

func observedValue(t *testing.T, c store.CI, key string) string {
	t.Helper()
	av, ok := c.Attributes[key]
	require.True(t, ok, "%s has no %s", c.Name, key)
	require.NotNil(t, av.Observed, "%s.%s observed", c.Name, key)
	assert.Equal(t, "azure", av.Observed.Source)
	return string(av.Observed.Value)
}

func impactOf(n *ngcdbEnv, id string) map[string]string {
	n.t.Helper()
	var ans impact.Response
	n.get("/api/v1/impact?ci="+id, &ans)
	out := map[string]string{}
	for _, a := range ans.Impacted {
		out[a.CI.Type+"/"+a.CI.Name] = a.Impact
	}
	return out
}

func TestCollectorAgainstNgcdb(t *testing.T) {
	n := newNgcdb(t)
	f := newFakeAzure(t)

	// 0. ngcdb-agent on app01 reported it first, by its SMBIOS UUID.
	agent := ingest.NewClient(n.url, adminToken, "agent")
	resp, err := agent.Send(context.Background(), ingest.Request{Mode: ingest.ModeDelta,
		Scope: map[string]string{"host": "app01.example.local"},
		Items: []ingest.Item{{Type: "vm", Name: "app01", Identity: map[string]json.RawMessage{
			"smbios_uuid": json.RawMessage(`"11111111-2222-3333-4444-555555555555"`),
			"fqdn":        json.RawMessage(`"app01.example.local"`),
		}}}})
	require.NoError(t, err)
	require.True(t, resp.OK())
	agentVM := n.ci("vm", "app01")

	// 1. Every type the pack defines takes what the collector sends; the
	// VM the agent made is found by its vmId, not made again.
	code, log := n.collect(f, "-app-settings")
	require.Zero(t, code, log)
	assert.Contains(t, log, "created=33")
	assert.Contains(t, log, "updated=1")
	assert.Contains(t, log, "edges_created=36")

	fn := n.ci("app_service_site", "shop-func")
	assert.JSONEq(t, `"function_app"`, observedValue(t, fn, "site_kind"))
	web := n.ci("app_service_site", "shop-web")
	plan := n.ci("app_service_plan", "plan-shop")
	st := n.ci("storage_account", "stshop01")
	vm := n.ci("vm", "app01")
	assert.Equal(t, agentVM.ID, vm.ID, "one CI for the agent and Azure")
	assert.JSONEq(t, `"`+rid("microsoft.compute/virtualmachines/app01")+`"`, observedValue(t, vm, "azure_resource_id"))
	assert.JSONEq(t, `{"env":"dev"}`, observedValue(t, vm, "azure_tags"))
	n.ci("aks_cluster", "aks-shop")

	var rels []store.Relationship
	n.get("/api/v1/cis/"+fn.ID+"/relationships", &rels)
	require.Len(t, rels, 6, "its plan, its storage account, Service Bus namespace and event topic, the Logic App calling it and the API in front of it")

	// 2. Impact follows the edges: the plan takes both sites down (and
	// degrades the Logic App calling the function app), the storage
	// account the function app (a hard dependency) and the connection to
	// it, which degrades the workflow using it.
	// APIs in API Management follow their backends.
	assert.Equal(t, map[string]string{"app_service_site/shop-web": "full", "app_service_site/shop-func": "full",
		"api_management_api/orders": "full", "logic_app_workflow/wf-orders": "degraded", "api_management_api/intake": "degraded"},
		impactOf(n, plan.ID))
	// Its blob events stop too: the system topic, and the queue it
	// delivers to (and on along the queue's forwarding) are degraded.
	assert.Equal(t, map[string]string{"app_service_site/shop-func": "full", "api_connection/conn-blob": "full",
		"api_management_api/orders": "full", "logic_app_workflow/wf-archive": "degraded",
		"logic_app_workflow/wf-orders": "degraded", "api_management_api/intake": "degraded",
		"event_grid_topic/stshop01-events": "degraded", "servicebus_entity/invoices": "degraded",
		"servicebus_entity/audit": "degraded", "servicebus_entity/events": "degraded",
		"logic_app_workflow/wf-billing": "degraded"}, impactOf(n, st.ID))
	// A custom topic failing degrades the Logic App its webhook triggers.
	assert.Equal(t, map[string]string{"logic_app_workflow/wf-orders": "degraded", "api_management_api/intake": "degraded"},
		impactOf(n, n.ci("event_grid_topic", "orders-events").ID))
	// The connection a workflow's trigger uses is a hard dependency, and
	// the API in front of the workflow goes with it.
	assert.Equal(t, map[string]string{"logic_app_workflow/wf-orders": "full", "api_management_api/intake": "full"},
		impactOf(n, n.ci("api_connection", "conn-o365").ID))
	// The gateway takes every API on it down; one is found by a custom
	// host name, as a monitoring check names it.
	apim := n.ci("api_management_service", "apim-shop")
	assert.Equal(t, map[string]string{"api_management_api/orders": "full", "api_management_api/intake": "full",
		"api_management_api/legacy-soap": "full"}, impactOf(n, apim.ID))
	// A Service Bus namespace failing takes its queues and topics down,
	// the connection to it and the workflow its topic triggers, and
	// degrades the function app using it and what depends on that.
	assert.Equal(t, map[string]string{"servicebus_entity/invoices": "full", "servicebus_entity/audit": "full",
		"servicebus_entity/events": "full", "api_connection/conn-sb": "full", "logic_app_workflow/wf-billing": "full",
		"app_service_site/shop-func": "degraded", "api_management_api/orders": "degraded",
		"logic_app_workflow/wf-orders": "degraded", "api_management_api/intake": "degraded"},
		impactOf(n, n.ci("servicebus_namespace", "sb-shop").ID))
	var gw impact.Response
	n.get("/api/v1/impact?name=api.example.com", &gw)
	require.Len(t, gw.Start, 1)
	assert.Equal(t, apim.ID, gw.Start[0].ID)

	// A monitoring check that names the site by its custom host name finds it.
	var ans impact.Response
	n.get("/api/v1/impact?name=shop.example.com", &ans)
	require.Len(t, ans.Start, 1)
	assert.Equal(t, web.ID, ans.Start[0].ID)

	// VNets are read-only prefixes in IPAM, nested by CIDR.
	var prefixes []store.Prefix
	n.get("/api/v1/prefixes?within=198.18.0.0/16", &prefixes)
	require.Len(t, prefixes, 3, "the address space and two subnets")
	for _, p := range prefixes {
		assert.Equal(t, "azure", p.ManagedBy, p.Prefix)
	}
	assert.Equal(t, "vnet-shop", prefixes[0].Name)
	assert.Contains(t, log, "prefixes sent")

	// Databases are the generic type, hosted_in their server or account:
	// losing the server takes its databases down, not the other server's.
	sqlSrv := n.ci("azure_sql_server", "sql-shop")
	shopdb := n.ci("database", "shopdb")
	assert.JSONEq(t, `"sql-shop.database.windows.net/shopdb"`, observedValue(t, shopdb, "database_ref"))
	assert.Equal(t, map[string]string{"database/shopdb": "full", "database/orders": "full",
		"api_connection/conn-sql": "full", "logic_app_workflow/wf-orders": "degraded", "api_management_api/intake": "degraded"},
		impactOf(n, sqlSrv.ID))
	assert.Equal(t, map[string]string{"database/catalog": "full", "database/carts": "full"},
		impactOf(n, n.ci("cosmosdb_account", "cosmos-shop").ID))
	// A monitoring check that names the database as clients do finds it.
	n.get("/api/v1/impact?name=sql-shop.database.windows.net/shopdb", &ans)
	require.Len(t, ans.Start, 1)
	assert.Equal(t, shopdb.ID, ans.Start[0].ID)

	// 3. The same Azure state writes nothing.
	before := n.changeLogRows()
	code, log = n.collect(f, "-app-settings")
	require.Zero(t, code, log)
	assert.Contains(t, log, "unchanged=34")
	assert.Equal(t, before, n.changeLogRows())

	// 4. App settings that can't be read: a delta, and the storage edge stays.
	f.forbidden[siteFunc] = true
	code, log = n.collect(f, "-app-settings")
	assert.Equal(t, 1, code, log)
	n.get("/api/v1/cis/"+fn.ID+"/relationships", &rels)
	assert.Len(t, rels, 6)
	delete(f.forbidden, siteFunc)

	// 5. A deleted resource goes stale (after one run here); the rest stay.
	f.rows = f.rows[1:] // the plan
	code, log = n.collect(f, "-app-settings")
	assert.Zero(t, code, log)
	assert.Equal(t, store.StatusStale, n.ci("app_service_plan", "plan-shop").Status)
	assert.Equal(t, store.StatusActive, n.ci("vm", "app01").Status)
}

func (n *ngcdbEnv) post(path string, body any) {
	n.t.Helper()
	b, err := json.Marshal(body)
	require.NoError(n.t, err)
	req, err := http.NewRequest(http.MethodPost, n.url+path, bytes.NewReader(b))
	require.NoError(n.t, err)
	req.Header.Set("Authorization", "Bearer "+adminToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(n.t, err)
	defer resp.Body.Close()
	require.Less(n.t, resp.StatusCode, 300, path)
}

func TestEntraAgainstNgcdb(t *testing.T) {
	n := newNgcdb(t)
	f := newFakeAzure(t)

	// 1. The tenant's app registrations are service principals, valid for
	// the type (credentials as metadata only).
	code, log := n.collect(f, "-entra")
	require.Zero(t, code, log)
	assert.Contains(t, log, "created=3")
	shop := n.ci("service_principal", "shop-api")
	assert.JSONEq(t, `"2027-02-01T00:00:00Z"`, observedValue(t, shop, "credential_expires_at"))

	// 2. Someone declares that the function app can't run without it:
	// impact answers "what breaks when this expires".
	fn := n.ci("app_service_site", "shop-func")
	n.post("/api/v1/relationships", map[string]any{"type": "depends_on", "from_ci": fn.ID, "to_ci": shop.ID,
		"kind": "intended", "attributes": map[string]any{"impact": "full"}})
	assert.Equal(t, map[string]string{"app_service_site/shop-func": "full", "api_management_api/orders": "full",
		"logic_app_workflow/wf-orders": "degraded", "api_management_api/intake": "degraded"}, impactOf(n, shop.ID))

	// 3. The expiry policy (examples/policies) fails batch-jobs, whose only
	// secret ran out, and not shop-api.
	var cis []store.CI
	n.get("/api/v1/cis?type=service_principal&filter="+url.QueryEscape("observed.credential_expires_at:lt:now+30d"), &cis)
	require.Len(t, cis, 1)
	assert.Equal(t, "batch-jobs", cis[0].Name)

	// 4. The same tenant writes nothing; a deleted registration goes stale.
	before := n.changeLogRows()
	code, log = n.collect(f, "-entra")
	require.Zero(t, code, log)
	assert.Equal(t, before, n.changeLogRows())
	f.graphFail = true
	code, _ = n.collect(f, "-entra")
	assert.Equal(t, 1, code)
	assert.Equal(t, store.StatusActive, n.ci("service_principal", "Legacy-Report").Status, "a failed read marks nothing stale")
}
