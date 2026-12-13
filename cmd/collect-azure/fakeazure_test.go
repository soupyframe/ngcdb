// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

const (
	fakeTenant = "00000000-0000-0000-0000-00000000aaaa"
	fakeClient = "00000000-0000-0000-0000-00000000bbbb"
	fakeSecret = "not-a-real-secret"
	subA       = "00000000-0000-0000-0000-0000000000a1"
	subB       = "00000000-0000-0000-0000-0000000000b2"
	siteFunc   = "/subscriptions/" + subA + "/resourcegroups/rg-shop/providers/microsoft.web/sites/shop-func"
	appShop    = "00000000-0000-0000-0000-00000000c001" // app registrations
	appBatch   = "00000000-0000-0000-0000-00000000c002"
	appLegacy  = "00000000-0000-0000-0000-00000000c003"
	// fakeKeyValue and fakeSecretText stand in for what must never be sent.
	fakeKeyValue   = "TUlJQ2Zha2VjZXJ0aWZpY2F0ZQ=="
	fakeSecretText = "fake~secret~text~not~real"
	cosmosShop     = "/subscriptions/" + subA + "/resourcegroups/rg-data/providers/microsoft.documentdb/databaseaccounts/cosmos-shop"
	cosmosSess     = "/subscriptions/" + subA + "/resourcegroups/rg-data/providers/microsoft.documentdb/databaseaccounts/cosmos-sessions"
	apimShop       = "/subscriptions/" + subA + "/resourcegroups/rg-api/providers/microsoft.apimanagement/service/apim-shop"
	sbShop         = "/subscriptions/" + subA + "/resourcegroups/rg-msg/providers/microsoft.servicebus/namespaces/sb-shop"
	egStorage      = "/subscriptions/" + subA + "/resourcegroups/rg-shop/providers/microsoft.eventgrid/systemtopics/stshop01-events"
	egOrders       = "/subscriptions/" + subA + "/resourcegroups/rg-msg/providers/microsoft.eventgrid/topics/orders-events"
)

// fakeAzure is Entra ID's token endpoint and the slice of ARM the
// collector calls, serving testdata/resources.json.
type fakeAzure struct {
	t   *testing.T
	srv *httptest.Server

	mu        sync.Mutex
	subs      []subscription
	rows      []map[string]any
	settings  map[string]map[string]string // lower-cased site ID → app settings
	forbidden map[string]bool              // lower-cased site or Cosmos DB account IDs whose calls are a 403
	cosmos    map[string][]map[string]any  // lower-cased account ID + "/" + collection → its databases
	apis      map[string][]map[string]any  // lower-cased API Management instance ID → its APIs
	bus       map[string][]map[string]any  // lower-cased namespace or topic ID + "/queues", "/topics" or "/subscriptions" → its rows
	events    map[string][]map[string]any  // lower-cased Event Grid topic ID → its event subscriptions
	failType  string                       // a resource type whose queries answer 400 (not retried)
	throttle  int                          // answer this many graph calls with 429 first
	pageSize  int
	tokens    int // token requests
	graph     []string
	graphHits []string                          // Microsoft Graph paths asked for
	graphFail bool                              // Graph answers 403 (no Application.Read.All)
	assertion func(form map[string]string) bool // checks a certificate login
}

func newFakeAzure(t *testing.T) *fakeAzure {
	t.Helper()
	data, err := os.ReadFile("testdata/resources.json")
	require.NoError(t, err)
	f := &fakeAzure{t: t, pageSize: 3,
		subs: []subscription{{ID: subA, Name: "dev-a", State: "Enabled"}, {ID: strings.ToUpper(subB), Name: "dev-b", State: "Enabled"}},
		settings: map[string]map[string]string{siteFunc: {
			"FUNCTIONS_WORKER_RUNTIME": "dotnet-isolated",
			"AzureWebJobsStorage":      "DefaultEndpointsProtocol=https;AccountName=stshop01;AccountKey=bm90LWEta2V5;EndpointSuffix=core.windows.net",
			"BusConnection":            "Endpoint=sb://SB-SHOP.servicebus.windows.net/;SharedAccessKeyName=listen;SharedAccessKey=" + fakeSecretText,
		}},
		forbidden: map[string]bool{},
		apis:      map[string][]map[string]any{apimShop: fakeAPIs()},
		bus:       fakeServiceBus(),
		events:    fakeEventSubscriptions(),
		cosmos: map[string][]map[string]any{
			// ARM spells the IDs as it likes; the collector lower-cases them.
			cosmosShop + "/sqlDatabases": {
				cosmosDB("Microsoft.DocumentDB/databaseAccounts/cosmos-shop/sqlDatabases/catalog", "catalog"),
				cosmosDB("Microsoft.DocumentDB/databaseAccounts/cosmos-shop/sqlDatabases/carts", "carts"),
			},
			cosmosSess + "/mongodbDatabases": {
				cosmosDB("Microsoft.DocumentDB/databaseAccounts/cosmos-sessions/mongodbDatabases/sessions", "sessions"),
			},
		}}
	require.NoError(t, json.Unmarshal(data, &f.rows))
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

// env is the environment a run against the fake needs.
func (f *fakeAzure) env(extra map[string]string) func(string) string {
	m := map[string]string{"AZURE_TENANT_ID": fakeTenant, "AZURE_CLIENT_ID": fakeClient, "AZURE_CLIENT_SECRET": fakeSecret}
	for k, v := range extra {
		m[k] = v
	}
	return func(k string) string { return m[k] }
}

// args are the flags pointing the collector at the fake.
func (f *fakeAzure) args(more ...string) []string {
	return append([]string{"-login-url", f.srv.URL, "-arm-url", f.srv.URL, "-graph-url", f.srv.URL}, more...)
}

var typeInQuery = regexp.MustCompile(`type =~ '([^']+)'`)

func (f *fakeAzure) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fail := func(status int, code string) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": code, "message": "fake " + code}})
	}
	if r.URL.Path == "/"+fakeTenant+"/oauth2/v2.0/token" {
		require.NoError(f.t, r.ParseForm())
		form := map[string]string{}
		for k := range r.PostForm {
			form[k] = r.PostForm.Get(k)
		}
		ok := form["grant_type"] == "client_credentials" && form["client_id"] == fakeClient &&
			form["scope"] == f.srv.URL+"/.default"
		if f.assertion != nil {
			ok = ok && f.assertion(form)
		} else {
			ok = ok && form["client_secret"] == fakeSecret
		}
		if !ok {
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid_client", "error_description": "AADSTS7000215: Invalid client secret provided.\r\nTrace ID: 0"})
			return
		}
		f.tokens++
		_ = json.NewEncoder(w).Encode(map[string]any{"token_type": "Bearer", "expires_in": 3599, "access_token": "fake-access-token"})
		return
	}
	if r.Header.Get("Authorization") != "Bearer fake-access-token" {
		fail(http.StatusUnauthorized, "InvalidAuthenticationToken")
		return
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/subscriptions":
		// Two pages, to follow nextLink.
		if r.URL.Query().Get("page") == "" {
			_ = json.NewEncoder(w).Encode(map[string]any{"value": f.subs[:1],
				"nextLink": "https://management.azure.com/subscriptions?api-version=" + subscriptionsAPI + "&page=2"})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"value": f.subs[1:]})
	case r.Method == http.MethodPost && r.URL.Path == "/providers/Microsoft.ResourceGraph/resources":
		var body struct {
			Subscriptions []string       `json:"subscriptions"`
			Query         string         `json:"query"`
			Options       map[string]any `json:"options"`
		}
		require.NoError(f.t, json.NewDecoder(r.Body).Decode(&body))
		m := typeInQuery.FindStringSubmatch(body.Query)
		require.NotNil(f.t, m, body.Query)
		f.graph = append(f.graph, m[1])
		if f.throttle > 0 {
			f.throttle--
			w.Header().Set("Retry-After", "0")
			fail(http.StatusTooManyRequests, "RateLimiting")
			return
		}
		if m[1] == f.failType {
			fail(http.StatusBadRequest, "BadRequest")
			return
		}
		require.Equal(f.t, "objectArray", body.Options["resultFormat"])
		var match []map[string]any
		for _, row := range f.rows {
			if strings.EqualFold(row["type"].(string), m[1]) &&
				slices.ContainsFunc(body.Subscriptions, func(s string) bool { return strings.EqualFold(s, row["subscriptionId"].(string)) }) {
				match = append(match, row)
			}
		}
		start := 0
		if tok, ok := body.Options["$skipToken"].(string); ok {
			start, _ = strconv.Atoi(tok)
		}
		end := min(start+f.pageSize, len(match))
		page := map[string]any{"totalRecords": len(match), "count": end - start, "resultTruncated": "false", "data": match[start:end]}
		if end < len(match) {
			page["$skipToken"] = strconv.Itoa(end)
			page["resultTruncated"] = "true"
		}
		if page["data"] == nil {
			page["data"] = []any{}
		}
		_ = json.NewEncoder(w).Encode(page)
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/config/appsettings/list"):
		site := strings.TrimSuffix(r.URL.Path, "/config/appsettings/list")
		if f.forbidden[site] {
			fail(http.StatusForbidden, "AuthorizationFailed")
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"id": site + "/config/appsettings", "properties": f.settings[site]})
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1.0/"):
		f.graphHits = append(f.graphHits, r.URL.Path)
		if f.graphFail {
			fail(http.StatusForbidden, "Authorization_RequestDenied")
			return
		}
		q := r.URL.Query()
		switch r.URL.Path {
		case "/v1.0/applications":
			// Two pages, to follow @odata.nextLink (which carries the query in
			// its skip token).
			if q.Get("$skiptoken") == "" {
				require.Contains(f.t, q.Get("$select"), "passwordCredentials")
				require.Contains(f.t, q.Get("$expand"), "owners")
				_ = json.NewEncoder(w).Encode(map[string]any{"value": fakeApps()[:2],
					"@odata.nextLink": "https://graph.microsoft.com/v1.0/applications?$skiptoken=2"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"value": fakeApps()[2:]})
		case "/v1.0/servicePrincipals":
			require.Equal(f.t, "appOwnerOrganizationId eq "+fakeTenant, q.Get("$filter"), "only the tenant's own")
			require.Equal(f.t, "eventual", r.Header.Get("ConsistencyLevel"))
			_ = json.NewEncoder(w).Encode(map[string]any{"value": fakeServicePrincipals()})
		default:
			fail(http.StatusNotFound, "Request_ResourceNotFound")
		}
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/apis") && strings.Contains(r.URL.Path, "/microsoft.apimanagement/service/"):
		service := strings.TrimSuffix(r.URL.Path, "/apis")
		require.Equal(f.t, apimVersion, r.URL.Query().Get("api-version"))
		if f.forbidden[service] {
			fail(http.StatusForbidden, "AuthorizationFailed")
			return
		}
		rows := f.apis[service]
		// Two pages, to follow nextLink.
		if r.URL.Query().Get("page") == "" {
			_ = json.NewEncoder(w).Encode(map[string]any{"value": rows[:2],
				"nextLink": "https://management.azure.com" + r.URL.Path + "?api-version=" + apimVersion + "&page=2"})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"value": rows[2:]})
	case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/microsoft.servicebus/namespaces/"):
		require.Equal(f.t, serviceBusAPI, r.URL.Query().Get("api-version"))
		namespace := r.URL.Path[:strings.Index(r.URL.Path, "/namespaces/")+len("/namespaces/")]
		namespace += strings.SplitN(r.URL.Path[len(namespace):], "/", 2)[0]
		if f.forbidden[namespace] {
			fail(http.StatusForbidden, "AuthorizationFailed")
			return
		}
		rows, ok := f.bus[r.URL.Path]
		if !ok {
			fail(http.StatusNotFound, "NotFound")
			return
		}
		if rows == nil {
			rows = []map[string]any{}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"value": rows})
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/eventSubscriptions"):
		topic := strings.TrimSuffix(r.URL.Path, "/eventSubscriptions")
		require.Equal(f.t, eventGridAPI, r.URL.Query().Get("api-version"))
		if f.forbidden[topic] {
			fail(http.StatusForbidden, "AuthorizationFailed")
			return
		}
		rows, ok := f.events[topic]
		if !ok {
			fail(http.StatusNotFound, "NotFound")
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"value": rows})
	case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/databaseaccounts/"):
		account := r.URL.Path[:strings.LastIndex(r.URL.Path, "/")]
		require.Equal(f.t, cosmosAPI, r.URL.Query().Get("api-version"))
		if f.forbidden[account] {
			fail(http.StatusForbidden, "AuthorizationFailed")
			return
		}
		rows, ok := f.cosmos[r.URL.Path]
		if !ok {
			fail(http.StatusNotFound, "NotFound")
			return
		}
		// Two pages when there are two, to follow nextLink.
		if len(rows) > 1 && r.URL.Query().Get("page") == "" {
			_ = json.NewEncoder(w).Encode(map[string]any{"value": rows[:1],
				"nextLink": "https://management.azure.com" + r.URL.Path + "?api-version=" + cosmosAPI + "&page=2"})
			return
		}
		if r.URL.Query().Get("page") != "" {
			rows = rows[1:]
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"value": rows})
	default:
		fail(http.StatusNotFound, "NotFound")
	}
}

// fakeAPIs are an API Management instance's APIs as ARM lists them: one
// on a function app (its code in the query), a non-current revision of
// it, one on a Logic App (its trigger URL's sig), and a SOAP API on a host
// ngcdb doesn't hold.
func fakeAPIs() []map[string]any {
	api := func(name string, props map[string]any) map[string]any {
		return map[string]any{
			"id":   "/subscriptions/" + subA + "/resourceGroups/rg-api/providers/Microsoft.ApiManagement/service/apim-shop/apis/" + name,
			"type": "Microsoft.ApiManagement/service/apis", "name": name, "properties": props,
		}
	}
	return []map[string]any{
		api("orders", map[string]any{"displayName": "Orders", "path": "orders", "protocols": []string{"HTTPS"},
			"serviceUrl": "https://SHOP-FUNC.azurewebsites.net/api/?code=" + fakeSecretText, "isCurrent": true,
			"apiRevision": "1", "subscriptionRequired": true}),
		api("orders;rev=2", map[string]any{"displayName": "Orders", "path": "orders", "isCurrent": false, "apiRevision": "2",
			"serviceUrl": "https://elsewhere.example.com"}),
		api("intake", map[string]any{"displayName": "Order intake", "path": "intake/v2", "protocols": []string{"https", "http"},
			"apiVersion": "v2", "apiRevision": "3", "isCurrent": true,
			"serviceUrl": "https://prod-12.westeurope.logic.azure.com:443/workflows/0A1B2C3D4E5F/triggers/manual/paths/invoke?api-version=2016-10-01&sp=%2Ftriggers&sv=1.0&sig=" + fakeSecretText}),
		api("legacy-soap", map[string]any{"displayName": "Legacy", "path": "legacy", "type": "soap", "isCurrent": true,
			"serviceUrl": "http://api01.example.local:8080/soap/"}),
	}
}

// fakeServiceBus is a namespace's queues, its topic and the topic's
// subscriptions as ARM lists them, with the counts and times that change
// every run and must not be sent.
func fakeServiceBus() map[string][]map[string]any {
	row := func(path, name string, props map[string]any) map[string]any {
		props["countDetails"] = map[string]any{"activeMessageCount": 17}
		props["sizeInBytes"] = 4096
		props["accessedAt"] = "2026-12-04T04:00:00Z"
		return map[string]any{
			"id":   "/subscriptions/" + subA + "/resourceGroups/rg-msg/providers/Microsoft.ServiceBus/namespaces/sb-shop/" + path,
			"name": name, "properties": props,
		}
	}
	return map[string][]map[string]any{
		sbShop + "/queues": {
			row("queues/invoices", "invoices", map[string]any{"status": "Active", "maxSizeInMegabytes": 1024, "requiresSession": false,
				"maxDeliveryCount": 10, "deadLetteringOnMessageExpiration": true, "defaultMessageTimeToLive": "P14D", "enablePartitioning": false}),
			row("queues/audit", "audit", map[string]any{"status": "Active", "maxSizeInMegabytes": 1024,
				"forwardDeadLetteredMessagesTo": "invoices"}),
		},
		sbShop + "/topics": {
			row("topics/events", "events", map[string]any{"status": "Active", "maxSizeInMegabytes": 5120, "requiresDuplicateDetection": true}),
		},
		sbShop + "/topics/events/subscriptions": {
			row("topics/events/subscriptions/shipping", "shipping", map[string]any{"status": "Active", "maxDeliveryCount": 5}),
			row("topics/events/subscriptions/billing", "billing", map[string]any{"status": "Active", "requiresSession": true,
				"maxDeliveryCount": 10, "forwardTo": "Audit"}),
			row("topics/events/subscriptions/legacy", "legacy", map[string]any{"status": "Disabled",
				"forwardTo": "sb://other.servicebus.windows.net/elsewhere"}),
		},
	}
}

// fakeEventSubscriptions are each Event Grid topic's event subscriptions
// as ARM lists them: on the storage account's system topic one to a
// function, one to a Service Bus queue with a managed identity and one to
// a storage queue; on the custom topic a webhook to a Logic App's trigger
// and one to a partner's host, each URL with a key that must not be sent.
func fakeEventSubscriptions() map[string][]map[string]any {
	sub := func(topic, name string, props map[string]any) map[string]any {
		props["provisioningState"] = "Succeeded"
		return map[string]any{"id": topic + "/eventSubscriptions/" + name, "name": name,
			"type": "Microsoft.EventGrid/eventSubscriptions", "properties": props}
	}
	dest := func(typ string, props map[string]any) map[string]any {
		return map[string]any{"endpointType": typ, "properties": props}
	}
	rg := "/subscriptions/" + subA + "/resourceGroups/"
	return map[string][]map[string]any{
		egStorage: {
			sub(egStorage, "blob-to-func", map[string]any{
				"destination": dest("AzureFunction", map[string]any{
					"resourceId": rg + "rg-shop/providers/Microsoft.Web/sites/shop-func/functions/Ingest", "maxEventsPerBatch": 1}),
				"filter": map[string]any{"includedEventTypes": []string{"Microsoft.Storage.BlobDeleted", "Microsoft.Storage.BlobCreated"}}}),
			sub(egStorage, "blob-to-invoices", map[string]any{
				"deliveryWithResourceIdentity": map[string]any{"identity": map[string]any{"type": "SystemAssigned"},
					"destination": dest("ServiceBusQueue", map[string]any{"resourceId": rg + "rg-msg/providers/Microsoft.ServiceBus/namespaces/sb-shop/queues/invoices"})},
				"filter": map[string]any{"includedEventTypes": []string{"Microsoft.Storage.BlobCreated"}}}),
			sub(egStorage, "Archive", map[string]any{
				"destination": dest("StorageQueue", map[string]any{"resourceId": rg + "rg-shop/providers/Microsoft.Storage/storageAccounts/stshop01", "queueName": "archive"})}),
		},
		egOrders: {
			sub(egOrders, "to-logic", map[string]any{
				"destination": dest("WebHook", map[string]any{
					"endpointUrl":     "https://prod-12.westeurope.logic.azure.com/workflows/0a1b2c3d4e5f/triggers/manual/paths/invoke?sig=" + fakeSecretText,
					"endpointBaseUrl": "https://prod-12.westeurope.logic.azure.com/workflows/0A1B2C3D4E5F/triggers/manual/paths/invoke"})}),
			sub(egOrders, "to-partner", map[string]any{
				"destination": dest("WebHook", map[string]any{"endpointBaseUrl": "https://user:" + fakeSecretText + "@Hooks.Example.com/ngcdb?code=" + fakeSecretText})}),
		},
	}
}

// fakeApps are three app registrations as Microsoft Graph lists them.
func fakeApps() []map[string]any {
	return []map[string]any{
		{"id": "00000000-0000-0000-0000-0000000a0001", "appId": appShop, "displayName": "shop-api",
			"passwordCredentials": []map[string]any{
				// A secret left behind after a rotation, and its successor.
				{"keyId": "00000000-0000-0000-0000-00000000d001", "displayName": "old", "hint": "abc",
					"startDateTime": "2025-01-01T00:00:00Z", "endDateTime": "2026-01-01T00:00:00Z", "secretText": fakeSecretText},
				{"keyId": "00000000-0000-0000-0000-00000000d002", "displayName": "rotated 2026-06",
					"startDateTime": "2026-06-01T00:00:00Z", "endDateTime": "2027-06-01T10:20:30.1234567Z", "secretText": nil},
			},
			"keyCredentials": []map[string]any{
				{"keyId": "00000000-0000-0000-0000-00000000d003", "displayName": "CN=shop-api", "type": "AsymmetricX509Cert",
					"usage": "Verify", "key": fakeKeyValue,
					"startDateTime": "2026-02-01T00:00:00Z", "endDateTime": "2027-02-01T00:00:00Z"},
			},
			"owners": []map[string]any{
				{"@odata.type": "#microsoft.graph.user", "displayName": "Pat Example", "userPrincipalName": "pat@example.com"},
				{"@odata.type": "#microsoft.graph.servicePrincipal", "displayName": "deploy-pipeline"},
			}},
		{"id": "00000000-0000-0000-0000-0000000a0002", "appId": strings.ToUpper(appBatch), "displayName": "batch-jobs",
			"passwordCredentials": []map[string]any{
				{"keyId": "00000000-0000-0000-0000-00000000d004", "startDateTime": "2024-01-01T00:00:00Z", "endDateTime": "2025-01-01T00:00:00Z"},
			},
			"keyCredentials": []map[string]any{}, "owners": []map[string]any{}},
		// No service principal in this tenant (not consented here).
		{"id": "00000000-0000-0000-0000-0000000a0003", "appId": appLegacy, "displayName": "Legacy-Report",
			"passwordCredentials": []map[string]any{}, "keyCredentials": []map[string]any{}, "owners": []map[string]any{}},
	}
}

func fakeServicePrincipals() []map[string]any {
	return []map[string]any{
		{"id": "00000000-0000-0000-0000-0000000b0001", "appId": appShop, "accountEnabled": true, "servicePrincipalType": "Application",
			"passwordCredentials": []map[string]any{}, "keyCredentials": []map[string]any{
				// A SAML signing certificate on the principal itself.
				{"keyId": "00000000-0000-0000-0000-00000000d005", "type": "AsymmetricX509Cert", "usage": "Sign", "key": fakeKeyValue,
					"startDateTime": "2026-01-01T00:00:00Z", "endDateTime": "2029-01-01T00:00:00Z"},
			}},
		{"id": "00000000-0000-0000-0000-0000000b0002", "appId": appBatch, "accountEnabled": false, "servicePrincipalType": "Application"},
	}
}

// cosmosDB is a Cosmos DB database as its account's list returns it.
func cosmosDB(path, name string) map[string]any {
	return map[string]any{
		"id":         "/subscriptions/" + subA + "/resourceGroups/rg-data/providers/" + path,
		"name":       name,
		"type":       "Microsoft.DocumentDB/databaseAccounts/sqlDatabases",
		"properties": map[string]any{"resource": map[string]any{"id": name}},
	}
}
