// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"encoding/json"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/soupyframe/ngcdb/ingest"
)

// Logic Apps (Consumption) and the API connections they use, as Resource
// Graph spells them. Logic Apps Standard are App Service sites
// (siteKind).
const (
	typeWorkflow   = "microsoft.logic/workflows"
	typeConnection = "microsoft.web/connections"
)

// known is what this run collects, by lower-cased ARM ID, so an edge is
// only sent to a CI that exists by the time it is resolved (an edge by
// identity to no CI fails its item). A target in the same subscription
// is named by identity; one in another by name, which is skipped if no
// CI has it yet rather than failing.
type known struct {
	sub         map[string]string   // ARM ID → its subscription, lower-cased
	byRef       map[string]string   // database_ref, lower-cased → database ARM ID
	acct        map[string]string   // storage or Cosmos DB account name, lower-cased → ARM ID
	sbNamespace map[string]string   // Service Bus host → namespace ARM ID
	sbEntity    map[string]string   // sbEntityKey → queue or topic ARM ID
	connNS      map[string]string   // API connection ARM ID → the Service Bus namespace it connects to
	typeOf      map[string]string   // ARM ID → its CI type, for a system topic's source
	eventTopics map[string][]string // handler ARM ID → the Event Grid topics it takes events from
}

func newKnown() known {
	return known{sub: map[string]string{}, byRef: map[string]string{}, acct: map[string]string{},
		sbNamespace: map[string]string{}, sbEntity: map[string]string{}, connNS: map[string]string{}, typeOf: map[string]string{},
		eventTopics: map[string][]string{}}
}

// typed records rows as CIs of ciType a system topic's source may be.
func (k known) typed(ciType string, rows ...resource) {
	k.add(rows...)
	for _, r := range rows {
		k.typeOf[strings.ToLower(r.ID)] = ciType
	}
}

func (k known) add(rows ...resource) {
	for _, r := range rows {
		k.sub[strings.ToLower(r.ID)] = strings.ToLower(r.SubscriptionID)
	}
}

// addDatabase records an Azure SQL database by its database_ref, as a
// connection or an action names it (server host and database).
func (k known) addDatabase(r resource, host string) {
	k.add(r)
	if host != "" {
		k.byRef[strings.ToLower(host+"/"+r.Name)] = strings.ToLower(r.ID)
	}
}

// ref names a collected CI for an edge from an item in sub; false if the
// run doesn't collect it.
func (k known) ref(ciType, id, sub string) (ingest.Ref, bool) {
	id = strings.ToLower(id)
	s, ok := k.sub[id]
	if !ok {
		return ingest.Ref{}, false
	}
	if s == strings.ToLower(sub) {
		return ingest.Ref{Type: ciType, Identity: map[string]json.RawMessage{"azure_resource_id": jsonValue(id)}}, true
	}
	return ingest.Ref{Type: ciType, Name: lastSegment(id)}, true
}

func lastSegment(id string) string {
	return id[strings.LastIndex(id, "/")+1:]
}

// dependsOn is a depends_on edge; full says the dependent can't run
// without the target.
func dependsOn(to ingest.Ref, full bool) ingest.Edge {
	e := ingest.Edge{Type: "depends_on", To: to}
	if full {
		e.Attributes = json.RawMessage(`{"impact":"full"}`)
	}
	return e
}

// --- API connections ----------------------------------------------------

// connectionParams are the parameterValues read from a connection: the
// ones naming what it connects to. Nothing else is decoded, as other
// parameters may be credentials.
type connectionParams struct {
	Server            string `json:"server"`
	Database          string `json:"database"`
	AccountName       string `json:"accountName"`
	DatabaseAccount   string `json:"databaseAccount"`
	NamespaceEndpoint string `json:"namespaceEndpoint"`
}

// realValue is a parameter that names something, not the connector's
// "default" placeholder (the action's path names the database then).
func realValue(s string) string {
	s = strings.TrimSpace(s)
	if strings.EqualFold(s, "default") {
		return ""
	}
	return s
}

func connectionItem(r resource, sub subscription, k known) ingest.Item {
	item, obs := baseItem("api_connection", r, sub)
	var p struct {
		DisplayName   string `json:"displayName"`
		OverallStatus string `json:"overallStatus"`
		Statuses      []struct {
			Status string `json:"status"`
		} `json:"statuses"`
		API struct {
			Name        string `json:"name"`
			DisplayName string `json:"displayName"`
			ID          string `json:"id"`
		} `json:"api"`
		ParameterValues connectionParams `json:"parameterValues"`
		// A managed identity connection's values, each {"value": …}.
		ParameterValueSet *struct {
			Values struct {
				NamespaceEndpoint *struct {
					Value string `json:"value"`
				} `json:"namespaceEndpoint"`
			} `json:"values"`
		} `json:"parameterValueSet"`
	}
	_ = json.Unmarshal(r.Properties, &p)
	api := strings.ToLower(p.API.Name)
	if api == "" {
		api = strings.ToLower(lastSegment(p.API.ID))
	}
	obs.str("api_name", api)
	obs.str("api_display_name", p.API.DisplayName)
	obs.str("display_name", p.DisplayName)
	status := p.OverallStatus
	if status == "" && len(p.Statuses) > 0 {
		status = p.Statuses[0].Status
	}
	obs.str("status", status)

	// What it connects to, and the edge to it when this run has it.
	pv := p.ParameterValues
	var target string
	var to ingest.Ref
	var ok bool
	switch api {
	case "sql":
		server, db := strings.ToLower(realValue(pv.Server)), realValue(pv.Database)
		if server != "" && db != "" {
			target = server + "/" + db
			if id, found := k.byRef[strings.ToLower(target)]; found {
				to, ok = k.ref("database", id, sub.ID)
			}
		} else if server != "" {
			target = server
		}
	case "azureblob", "azuretables", "azurequeues", "azurefile":
		if a := strings.ToLower(realValue(pv.AccountName)); a != "" {
			target = a
			if id, found := k.acct[a]; found {
				to, ok = k.ref("storage_account", id, sub.ID)
			}
		}
	case "servicebus":
		// A connection string is a secret, never returned; a managed
		// identity connection names its namespace.
		ep := pv.NamespaceEndpoint
		if ep == "" && p.ParameterValueSet != nil && p.ParameterValueSet.Values.NamespaceEndpoint != nil {
			ep = p.ParameterValueSet.Values.NamespaceEndpoint.Value
		}
		if h := sbHost(ep); h != "" {
			target = h
			if id, found := k.sbNamespace[h]; found {
				k.connNS[strings.ToLower(r.ID)] = id
				to, ok = k.ref("servicebus_namespace", id, sub.ID)
			}
		}
	case "documentdb":
		if a := strings.ToLower(realValue(pv.DatabaseAccount)); a != "" {
			target = a
			if id, found := k.acct[a]; found {
				to, ok = k.ref("cosmosdb_account", id, sub.ID)
			}
		}
	}
	obs.str("target", target)
	if ok {
		// A connection is no use without what it connects to.
		item.Relationships = append(item.Relationships, dependsOn(to, true))
	}
	return item
}

// --- workflows ----------------------------------------------------------

// connectionKey reads the $connections entry an ApiConnection action or
// trigger names: "@parameters('$connections')['sql']['connectionId']".
var connectionKey = regexp.MustCompile(`\(\s*'\$connections'\s*\)\s*\['([^']+)'\]`)

// datasetPath reads the server and database a SQL action names in its
// path when the connection says "default":
// "/v2/datasets/@{encodeURIComponent(encodeURIComponent('sql-shop.database.windows.net'))},@{encodeURIComponent(encodeURIComponent('shopdb'))}/tables/…".
var datasetPath = regexp.MustCompile(`/datasets/@\{encodeURIComponent\(encodeURIComponent\('([^']+)'\)\)\},@\{encodeURIComponent\(encodeURIComponent\('([^']+)'\)\)\}`)

// armID is a resource ID written out, not an expression.
var armID = regexp.MustCompile(`(?i)^/subscriptions/[^/@]+/resourcegroups/[^/@]+/providers/[^@]+$`)

// workflowUses is what a workflow's definition names.
type workflowUses struct {
	triggerConns []string // $connections keys its triggers use
	actionConns  []string // … and its actions
	sites        []string // function apps it calls (Function actions), lower-cased site IDs
	workflows    []string // child workflows (Workflow actions), lower-cased
	databases    []string // "<server>/<database>" from SQL action paths, lower-cased
	triggerTypes []string
	queues       []queueUse // queues and topics Service Bus actions and triggers name
}

// queueUse is a queue or topic a workflow's action or trigger names in
// its path, through one of its $connections.
type queueUse struct {
	key, name string
	trigger   bool
}

// readDefinition walks a workflow definition: triggers, then every action
// however deeply nested in scopes, conditions, switches and loops.
func readDefinition(def json.RawMessage) workflowUses {
	var d struct {
		Triggers map[string]json.RawMessage `json:"triggers"`
		Actions  map[string]json.RawMessage `json:"actions"`
	}
	var u workflowUses
	if json.Unmarshal(def, &d) != nil {
		return u
	}
	for _, raw := range d.Triggers {
		var t struct {
			Type   string          `json:"type"`
			Inputs json.RawMessage `json:"inputs"`
		}
		if json.Unmarshal(raw, &t) != nil {
			continue
		}
		if t.Type != "" && !slices.Contains(u.triggerTypes, t.Type) {
			u.triggerTypes = append(u.triggerTypes, t.Type)
		}
		keys := connectionKeys(t.Inputs)
		u.triggerConns = appendNew(u.triggerConns, keys...)
		u.queues = append(u.queues, queuesNamed(t.Inputs, keys, true)...)
	}
	walkActions(d.Actions, &u)
	slices.Sort(u.triggerTypes)
	for _, l := range []*[]string{&u.triggerConns, &u.actionConns, &u.sites, &u.workflows, &u.databases} {
		slices.Sort(*l)
	}
	return u
}

func walkActions(actions map[string]json.RawMessage, u *workflowUses) {
	for _, raw := range actions {
		var a struct {
			Type    string                     `json:"type"`
			Inputs  json.RawMessage            `json:"inputs"`
			Actions map[string]json.RawMessage `json:"actions"`
			Else    *struct {
				Actions map[string]json.RawMessage `json:"actions"`
			} `json:"else"`
			Cases map[string]struct {
				Actions map[string]json.RawMessage `json:"actions"`
			} `json:"cases"`
			Default *struct {
				Actions map[string]json.RawMessage `json:"actions"`
			} `json:"default"`
		}
		if json.Unmarshal(raw, &a) != nil {
			continue
		}
		switch strings.ToLower(a.Type) {
		case "apiconnection", "apiconnectionwebhook":
			keys := connectionKeys(a.Inputs)
			u.actionConns = appendNew(u.actionConns, keys...)
			u.queues = append(u.queues, queuesNamed(a.Inputs, keys, false)...)
			var in struct {
				Path string `json:"path"`
			}
			if json.Unmarshal(a.Inputs, &in) == nil {
				if m := datasetPath.FindStringSubmatch(in.Path); m != nil {
					server, _ := url.PathUnescape(m[1])
					db, _ := url.PathUnescape(m[2])
					if realValue(server) != "" && realValue(db) != "" {
						u.databases = appendNew(u.databases, strings.ToLower(server+"/"+db))
					}
				}
			}
		case "function":
			var in struct {
				Function struct {
					ID string `json:"id"`
				} `json:"function"`
			}
			if json.Unmarshal(a.Inputs, &in) == nil && armID.MatchString(in.Function.ID) {
				// ".../sites/<app>/functions/<function>": the app is the CI.
				id := strings.ToLower(in.Function.ID)
				if i := strings.Index(id, "/functions/"); i > 0 {
					id = id[:i]
				}
				u.sites = appendNew(u.sites, id)
			}
		case "workflow":
			var in struct {
				Host struct {
					Workflow struct {
						ID string `json:"id"`
					} `json:"workflow"`
				} `json:"host"`
			}
			if json.Unmarshal(a.Inputs, &in) == nil && armID.MatchString(in.Host.Workflow.ID) {
				u.workflows = appendNew(u.workflows, strings.ToLower(in.Host.Workflow.ID))
			}
		}
		walkActions(a.Actions, u)
		if a.Else != nil {
			walkActions(a.Else.Actions, u)
		}
		for _, c := range a.Cases {
			walkActions(c.Actions, u)
		}
		if a.Default != nil {
			walkActions(a.Default.Actions, u)
		}
	}
}

// queuesNamed is the queue or topic a Service Bus path in inputs names,
// once per connection key; nothing for other paths.
func queuesNamed(inputs json.RawMessage, keys []string, trigger bool) []queueUse {
	var in struct {
		Path string `json:"path"`
	}
	if json.Unmarshal(inputs, &in) != nil {
		return nil
	}
	name := sbEntityName(in.Path)
	if name == "" {
		return nil
	}
	out := make([]queueUse, 0, len(keys))
	for _, k := range keys {
		out = append(out, queueUse{key: k, name: name, trigger: trigger})
	}
	return out
}

// connectionKeys reads the $connections keys an action's or trigger's
// inputs name (host.connection.name, or referenceName in newer designers).
func connectionKeys(inputs json.RawMessage) []string {
	var in struct {
		Host struct {
			Connection struct {
				Name          string `json:"name"`
				ReferenceName string `json:"referenceName"`
			} `json:"connection"`
		} `json:"host"`
	}
	if json.Unmarshal(inputs, &in) != nil {
		return nil
	}
	var out []string
	if m := connectionKey.FindStringSubmatch(in.Host.Connection.Name); m != nil {
		out = append(out, m[1])
	}
	if rn := in.Host.Connection.ReferenceName; rn != "" {
		out = append(out, rn)
	}
	return out
}

func appendNew(list []string, vals ...string) []string {
	for _, v := range vals {
		if v != "" && !slices.Contains(list, v) {
			list = append(list, v)
		}
	}
	return list
}

func workflowItem(r resource, sub subscription, k known) ingest.Item {
	item, obs := baseItem("logic_app_workflow", r, sub)
	var sku struct {
		Name string `json:"name"`
	}
	_ = json.Unmarshal(r.SKU, &sku)
	var p struct {
		State              string          `json:"state"`
		Version            string          `json:"version"`
		ChangedTime        string          `json:"changedTime"`
		Definition         json.RawMessage `json:"definition"`
		IntegrationAccount *struct {
			ID string `json:"id"`
		} `json:"integrationAccount"`
		SKU *struct {
			Name string `json:"name"`
		} `json:"sku"`
		// Only $connections is read: other parameters may hold secrets.
		Parameters struct {
			Connections struct {
				Value map[string]struct {
					ConnectionID string `json:"connectionId"`
					ID           string `json:"id"`
				} `json:"value"`
			} `json:"$connections"`
		} `json:"parameters"`
	}
	_ = json.Unmarshal(r.Properties, &p)
	if s := lowerState(p.State, "enabled", "disabled", "suspended"); s != "" {
		obs["state"] = jsonValue(s)
	}
	if p.SKU != nil && sku.Name == "" {
		sku.Name = p.SKU.Name
	}
	obs.str("sku_name", sku.Name)
	obs.str("changed_at", p.ChangedTime)
	if p.IntegrationAccount != nil {
		obs.str("integration_account_id", strings.ToLower(p.IntegrationAccount.ID))
	}
	uses := readDefinition(p.Definition)
	if len(uses.triggerTypes) > 0 {
		obs["trigger_types"] = jsonValue(uses.triggerTypes)
	}

	// Its connections: one its trigger uses is a hard dependency (no
	// trigger, no run); one only actions use, a soft one.
	// Two keys may name one connection: one edge, hard if either is.
	var apis, conns []string
	hard := map[string]bool{}
	connOf := map[string]string{} // $connections key → connection ARM ID
	for key, c := range p.Parameters.Connections.Value {
		apis = appendNew(apis, strings.ToLower(lastSegment(c.ID)))
		if !armID.MatchString(c.ConnectionID) {
			continue
		}
		id := strings.ToLower(c.ConnectionID)
		connOf[key] = id
		conns = appendNew(conns, id)
		hard[id] = hard[id] || slices.Contains(uses.triggerConns, key)
	}
	slices.Sort(conns)
	for _, id := range conns {
		if to, ok := k.ref("api_connection", id, sub.ID); ok {
			item.Relationships = append(item.Relationships, dependsOn(to, hard[id]))
		}
	}
	slices.Sort(apis)
	if len(apis) > 0 {
		obs["connector_apis"] = jsonValue(apis)
	}
	for _, id := range uses.sites {
		if to, ok := k.ref("app_service_site", id, sub.ID); ok {
			item.Relationships = append(item.Relationships, dependsOn(to, false))
		}
	}
	for _, id := range uses.workflows {
		if id == strings.ToLower(r.ID) {
			continue
		}
		if to, ok := k.ref("logic_app_workflow", id, sub.ID); ok {
			item.Relationships = append(item.Relationships, dependsOn(to, false))
		}
	}
	// The queues and topics its Service Bus actions and triggers name, in
	// the namespace their connection names: hard when a trigger reads one.
	var queues []string
	queueHard := map[string]bool{}
	for _, q := range uses.queues {
		ns, ok := k.connNS[connOf[q.key]]
		if !ok {
			continue
		}
		id, ok := k.sbEntity[sbEntityKey(ns, q.name)]
		if !ok {
			continue
		}
		queues = appendNew(queues, id)
		queueHard[id] = queueHard[id] || q.trigger
	}
	slices.Sort(queues)
	for _, id := range queues {
		if to, ok := k.ref("servicebus_entity", id, sub.ID); ok {
			item.Relationships = append(item.Relationships, dependsOn(to, queueHard[id]))
		}
	}
	for _, ref := range uses.databases {
		if id, found := k.byRef[ref]; found {
			if to, ok := k.ref("database", id, sub.ID); ok {
				item.Relationships = append(item.Relationships, dependsOn(to, false))
			}
		}
	}
	// The Event Grid topics whose events start it.
	item.Relationships = append(item.Relationships, k.eventEdges(r.ID, sub.ID)...)
	return item
}
