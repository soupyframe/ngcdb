// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"sync"

	"github.com/soupyframe/ngcdb/ingest"
)

// Azure resource types collected, as Resource Graph spells them.
const (
	typeVM      = "microsoft.compute/virtualmachines"
	typeNIC     = "microsoft.network/networkinterfaces"
	typeSite    = "microsoft.web/sites"
	typePlan    = "microsoft.web/serverfarms"
	typeAKS     = "microsoft.containerservice/managedclusters"
	typeStorage = "microsoft.storage/storageaccounts"
)

// resource is one Resource Graph row; properties and sku are decoded per type.
type resource struct {
	ID             string            `json:"id"`
	Name           string            `json:"name"`
	Type           string            `json:"type"`
	Kind           string            `json:"kind"`
	Location       string            `json:"location"`
	SubscriptionID string            `json:"subscriptionId"`
	Tags           map[string]string `json:"tags"`
	SKU            json.RawMessage   `json:"sku"`
	Properties     json.RawMessage   `json:"properties"`
}

// graphQuery is the one query shape: every resource of one type.
func graphQuery(typ string) string {
	return "resources | where type =~ '" + typ + "' | project id, name, type, kind, location, subscriptionId, tags, sku, properties | order by id asc"
}

// collector turns what Resource Graph returns into one snapshot per subscription.
type collector struct {
	arm         *armClient
	appSettings bool // read function apps' app settings for their storage account
	concurrency int
}

// result is what is sent for one subscription.
type result struct {
	Sub      subscription
	Request  ingest.Request
	Degraded bool      // something could not be read: sent as a delta, nothing goes stale
	Prefixes prefixSet // its VNets' address spaces and subnets, for IPAM
	Warnings []string
}

// collect queries every resource type over the subscriptions. Any query
// failing fails the whole run: a snapshot without one type would mark
// all of that type stale.
func (c *collector) collect(ctx context.Context, subs []subscription) ([]result, error) {
	ids := make([]string, len(subs))
	for i, s := range subs {
		ids[i] = s.ID
	}
	byType := map[string][]resource{}
	for _, typ := range []string{typeVM, typeNIC, typeSite, typePlan, typeAKS, typeStorage,
		typeSQLServer, typeSQLDB, typeSQLMI, typeSQLMIDB, typeCosmos, typeVNet, typeConnection, typeWorkflow, typeAPIM, typeSBNamespace,
		typeEGTopic, typeEGSystemTopic, typeEGDomain} {
		rows, err := query[resource](ctx, c.arm, graphQuery(typ), ids)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", typ, err)
		}
		byType[typ] = rows
	}

	// Storage accounts by name, in every subscription: a function app
	// may use one in another.
	storageByName := map[string]string{}
	for _, r := range byType[typeStorage] {
		storageByName[strings.ToLower(r.Name)] = strings.ToLower(r.ID)
	}
	nics := nicsByVM(byType[typeNIC])
	storage := c.siteStorage(ctx, byType[typeSite])
	cosmosDBs := c.cosmosDatabases(ctx, byType[typeCosmos])
	apis := c.apimAPIs(ctx, byType[typeAPIM])
	queues := c.serviceBus(ctx, byType[typeSBNamespace])
	apiBackends := newBackends(byType[typeSite], byType[typeWorkflow])
	topics := slices.Concat(byType[typeEGTopic], byType[typeEGSystemTopic], byType[typeEGDomain])
	eventSubs := c.eventSubscriptions(ctx, topics)
	// The host clients connect to, per server or account, for database_ref.
	hosts := map[string]string{}
	// What Logic Apps' edges may point to.
	k := newKnown()
	k.typed("storage_account", byType[typeStorage]...)
	k.typed("cosmosdb_account", byType[typeCosmos]...)
	k.typed("app_service_site", byType[typeSite]...)
	k.add(byType[typeConnection]...)
	k.typed("logic_app_workflow", byType[typeWorkflow]...)
	k.add(topics...)
	for _, r := range append(slices.Clone(byType[typeStorage]), byType[typeCosmos]...) {
		k.acct[strings.ToLower(r.Name)] = strings.ToLower(r.ID)
	}
	k.addServiceBus(byType[typeSBNamespace], queues)
	// Every handler's topics, before the handlers' items are built.
	k.addEventHandlers(topics, eventSubs, apiBackends)

	results := make([]*result, len(subs))
	bySub := map[string]*result{}
	for i, s := range subs {
		results[i] = &result{Sub: s, Request: ingest.Request{Mode: "snapshot",
			Scope: map[string]string{"subscription": s.ID}, Items: []ingest.Item{}}}
		bySub[s.ID] = results[i]
		var vnets []resource
		for _, r := range byType[typeVNet] {
			if strings.EqualFold(r.SubscriptionID, s.ID) {
				vnets = append(vnets, r)
			}
		}
		slices.SortFunc(vnets, func(a, b resource) int { return cmp.Compare(strings.ToLower(a.ID), strings.ToLower(b.ID)) })
		results[i].Prefixes = prefixSet{Scope: map[string]string{"subscription": s.ID}, Prefixes: vnetPrefixes(vnets, s)}
	}
	// Plans before sites and storage accounts before function apps, so an
	// edge's target is written first.
	add := func(typ string, build func(r resource, res *result) (ingest.Item, bool)) {
		rows := slices.Clone(byType[typ])
		slices.SortFunc(rows, func(a, b resource) int { return cmp.Compare(strings.ToLower(a.ID), strings.ToLower(b.ID)) })
		for _, r := range rows {
			res := bySub[strings.ToLower(r.SubscriptionID)]
			if res == nil {
				continue // a subscription not asked for
			}
			if item, ok := build(r, res); ok {
				res.Request.Items = append(res.Request.Items, item)
			}
		}
	}
	add(typePlan, func(r resource, res *result) (ingest.Item, bool) { return planItem(r, res.Sub), true })
	add(typeStorage, func(r resource, res *result) (ingest.Item, bool) { return storageItem(r, res.Sub), true })
	add(typeAKS, func(r resource, res *result) (ingest.Item, bool) { return aksItem(r, res.Sub), true })
	// Service Bus namespaces, then their queues and topics (listed per namespace).
	add(typeSBNamespace, func(r resource, res *result) (ingest.Item, bool) { return sbNamespaceItem(r, res.Sub), true })
	addServiceBusItems(byType[typeSBNamespace], queues, bySub, k)
	// Event Grid topics; their handlers carry the edges to them.
	for _, typ := range []string{typeEGTopic, typeEGSystemTopic, typeEGDomain} {
		add(typ, func(r resource, res *result) (ingest.Item, bool) {
			item, err := egTopicItem(r, res.Sub, eventSubs[strings.ToLower(r.ID)], k, apiBackends)
			if err != nil {
				// A delta: the topic's list is kept as it was.
				res.Degraded = true
				res.Warnings = append(res.Warnings, err.Error())
			}
			return item, true
		})
	}
	// Servers and accounts before their databases.
	add(typeSQLServer, func(r resource, res *result) (ingest.Item, bool) {
		item, host := sqlServerItem(r, res.Sub)
		hosts[strings.ToLower(r.ID)] = host
		return item, true
	})
	add(typeSQLMI, func(r resource, res *result) (ingest.Item, bool) {
		item, host := sqlMIItem(r, res.Sub)
		hosts[strings.ToLower(r.ID)] = host
		return item, true
	})
	add(typeCosmos, func(r resource, res *result) (ingest.Item, bool) {
		item, host := cosmosItem(r, res.Sub)
		hosts[strings.ToLower(r.ID)] = host
		return item, true
	})
	add(typeSQLDB, func(r resource, res *result) (ingest.Item, bool) {
		if systemDatabase(r) {
			return ingest.Item{}, false
		}
		k.addDatabase(r, hosts[parentID(r.ID)])
		return sqlDatabaseItem(r, res.Sub, hosts[parentID(r.ID)]), true
	})
	add(typeSQLMIDB, func(r resource, res *result) (ingest.Item, bool) {
		k.addDatabase(r, hosts[parentID(r.ID)])
		return sqlMIDatabaseItem(r, res.Sub, hosts[parentID(r.ID)]), true
	})
	// Cosmos DB databases come from each account, not Resource Graph.
	accounts := slices.Clone(byType[typeCosmos])
	slices.SortFunc(accounts, func(a, b resource) int { return cmp.Compare(strings.ToLower(a.ID), strings.ToLower(b.ID)) })
	for _, acct := range accounts {
		res := bySub[strings.ToLower(acct.SubscriptionID)]
		if res == nil {
			continue
		}
		dbs := cosmosDBs[strings.ToLower(acct.ID)]
		if dbs.err != nil {
			// A delta: the account's databases are left as they were.
			res.Degraded = true
			res.Warnings = append(res.Warnings, fmt.Sprintf("cosmos db account %s: databases: %v", acct.Name, dbs.err))
			continue
		}
		rows := slices.Clone(dbs.rows)
		slices.SortFunc(rows, func(a, b resource) int { return cmp.Compare(strings.ToLower(a.ID), strings.ToLower(b.ID)) })
		for _, db := range rows {
			res.Request.Items = append(res.Request.Items, cosmosDatabaseItem(db, acct, res.Sub, hosts[strings.ToLower(acct.ID)]))
		}
	}
	add(typeVM, func(r resource, res *result) (ingest.Item, bool) {
		return vmItem(r, res.Sub, nics[strings.ToLower(r.ID)]), true
	})
	add(typeSite, func(r resource, res *result) (ingest.Item, bool) {
		item := siteItem(r, res.Sub)
		// The Event Grid topics whose events it handles.
		item.Relationships = append(item.Relationships, k.eventEdges(r.ID, res.Sub.ID)...)
		if !c.appSettings || siteKind(r.Kind) == "web_app" {
			return item, true
		}
		st := storage[strings.ToLower(r.ID)]
		switch {
		case st.err != nil:
			res.Degraded = true
			res.Warnings = append(res.Warnings, fmt.Sprintf("site %s: app settings: %v", r.Name, st.err))
			// A delta leaves the site's edges as they were.
			item.Relationships = nil
			return item, true
		case st.account != "":
			to := ingest.Ref{Type: "storage_account", Name: st.account}
			if id, ok := storageByName[st.account]; ok {
				to = ingest.Ref{Type: "storage_account", Identity: map[string]json.RawMessage{"azure_resource_id": jsonValue(id)}}
			}
			item.Relationships = append(item.Relationships, ingest.Edge{Type: "depends_on", To: to,
				Attributes: json.RawMessage(`{"impact":"full"}`)})
		}
		// The Service Bus namespaces its settings name (a trigger's or
		// output's connection), when the run has them.
		if st.err == nil {
			for _, h := range st.serviceBus {
				if id, ok := k.sbNamespace[h]; ok {
					if to, ok := k.ref("servicebus_namespace", id, res.Sub.ID); ok {
						item.Relationships = append(item.Relationships, dependsOn(to, false))
					}
				}
			}
		}
		return item, true
	})
	// Logic Apps last, as their edges point at nearly everything above.
	add(typeConnection, func(r resource, res *result) (ingest.Item, bool) { return connectionItem(r, res.Sub, k), true })
	add(typeWorkflow, func(r resource, res *result) (ingest.Item, bool) { return workflowItem(r, res.Sub, k), true })
	// API Management instances, then their APIs (listed per instance).
	add(typeAPIM, func(r resource, res *result) (ingest.Item, bool) { return apimServiceItem(r, res.Sub), true })
	services := slices.Clone(byType[typeAPIM])
	slices.SortFunc(services, func(a, b resource) int { return cmp.Compare(strings.ToLower(a.ID), strings.ToLower(b.ID)) })
	for _, svc := range services {
		res := bySub[strings.ToLower(svc.SubscriptionID)]
		if res == nil {
			continue
		}
		list := apis[strings.ToLower(svc.ID)]
		if list.err != nil {
			// A delta: the instance's APIs are left as they were.
			res.Degraded = true
			res.Warnings = append(res.Warnings, fmt.Sprintf("api management %s: apis: %v", svc.Name, list.err))
			continue
		}
		rows := slices.Clone(list.rows)
		slices.SortFunc(rows, func(a, b resource) int { return cmp.Compare(strings.ToLower(a.ID), strings.ToLower(b.ID)) })
		for _, api := range rows {
			if currentRevision(api) {
				res.Request.Items = append(res.Request.Items, apimAPIItem(api, svc, res.Sub, k, apiBackends))
			}
		}
	}

	out := make([]result, len(results))
	for i, r := range results {
		if r.Degraded {
			r.Request.Mode = "delta"
		}
		out[i] = *r
	}
	return out, nil
}

// storageRef is the storage account a function app's settings name, or
// why they couldn't be read.
type storageRef struct {
	account    string
	serviceBus []string // Service Bus hosts any setting names, sorted
	err        error
}

// siteStorage reads the app settings of every function app and Logic App
// (Standard), in parallel, and keeps only the storage account name.
func (c *collector) siteStorage(ctx context.Context, sites []resource) map[string]storageRef {
	out := map[string]storageRef{}
	if !c.appSettings {
		return out
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, max(c.concurrency, 1))
	for _, s := range sites {
		if siteKind(s.Kind) == "web_app" {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			settings, err := c.arm.appSettings(ctx, strings.ToLower(s.ID))
			ref := storageRef{err: err}
			if err == nil {
				ref.account = storageAccountFromSettings(settings)
				ref.serviceBus = serviceBusFromSettings(settings)
			}
			clear(settings) // the values hold secrets; nothing else is kept
			mu.Lock()
			out[strings.ToLower(s.ID)] = ref
			mu.Unlock()
		}()
	}
	wg.Wait()
	return out
}

// serviceBusFromSettings returns the Service Bus hosts the settings name
// (a connection string's Endpoint, a __fullyQualifiedNamespace), sorted;
// only the host is kept, never the key.
func serviceBusFromSettings(settings map[string]string) []string {
	var out []string
	for _, v := range settings {
		if h := sbHost(v); h != "" {
			out = appendNew(out, h)
		}
	}
	slices.Sort(out)
	return out
}

// storageAccountFromSettings returns the account AzureWebJobsStorage
// names: by identity (__accountName, __blobServiceUri) or in its
// connection string (AccountName=). Never the key.
func storageAccountFromSettings(settings map[string]string) string {
	get := func(key string) string {
		for k, v := range settings {
			if strings.EqualFold(k, key) {
				return strings.TrimSpace(v)
			}
		}
		return ""
	}
	if v := get("AzureWebJobsStorage__accountName"); v != "" {
		return strings.ToLower(v)
	}
	if v := get("AzureWebJobsStorage__blobServiceUri"); v != "" {
		if u, err := url.Parse(v); err == nil && u.Hostname() != "" {
			name, _, _ := strings.Cut(u.Hostname(), ".")
			return strings.ToLower(name)
		}
	}
	for _, part := range strings.Split(get("AzureWebJobsStorage"), ";") {
		k, v, ok := strings.Cut(strings.TrimSpace(part), "=")
		if ok && strings.EqualFold(k, "AccountName") && v != "" {
			return strings.ToLower(v)
		}
	}
	return ""
}

// observed builds an item's observed attributes, leaving out what Azure
// didn't say.
type observed map[string]json.RawMessage

func jsonValue(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

func (o observed) str(k, v string) {
	if v != "" {
		o[k] = jsonValue(v)
	}
}

func (o observed) boolp(k string, v *bool) {
	if v != nil {
		o[k] = jsonValue(*v)
	}
}

func (o observed) intp(k string, v *int) {
	if v != nil && *v >= 0 {
		o[k] = jsonValue(*v)
	}
}

// baseItem is what every Azure CI has: the ARM ID as identity, and its
// subscription, resource group, region and tags.
func baseItem(ciType string, r resource, sub subscription) (ingest.Item, observed) {
	id := strings.ToLower(r.ID)
	obs := observed{}
	obs["azure_resource_id"] = jsonValue(id)
	obs.str("azure_subscription_id", sub.ID)
	obs.str("azure_subscription_name", sub.Name)
	obs.str("azure_resource_group", resourceGroup(r.ID))
	obs.str("azure_location", strings.ToLower(r.Location))
	if len(r.Tags) > 0 {
		obs["azure_tags"] = jsonValue(r.Tags)
	}
	var p struct {
		ProvisioningState string `json:"provisioningState"`
	}
	_ = json.Unmarshal(r.Properties, &p)
	obs.str("azure_provisioning_state", p.ProvisioningState)
	item := ingest.Item{Type: ciType, Name: r.Name,
		Identity: map[string]json.RawMessage{"azure_resource_id": jsonValue(id)},
		Observed: obs, Relationships: []ingest.Edge{}}
	return item, obs
}

// resourceGroup is the resource group segment of an ARM ID, as spelt there.
func resourceGroup(id string) string {
	parts := strings.Split(strings.Trim(id, "/"), "/")
	for i := 0; i+1 < len(parts); i++ {
		if strings.EqualFold(parts[i], "resourceGroups") {
			return parts[i+1]
		}
	}
	return ""
}

// lowerState maps an Azure state ("Running", "PowerState/running") to one
// of want, lower-cased; "" if it is none of them.
func lowerState(s string, want ...string) string {
	s = strings.ToLower(s)
	if i := strings.LastIndex(s, "/"); i >= 0 {
		s = s[i+1:]
	}
	if slices.Contains(want, s) {
		return s
	}
	return ""
}

// --- virtual machines ---------------------------------------------------

type nicInfo struct {
	primary bool
	mac     string
	ips     []string
}

// nicsByVM groups network interfaces by the VM (lower-cased ID) they are on.
func nicsByVM(rows []resource) map[string][]nicInfo {
	out := map[string][]nicInfo{}
	for _, r := range rows {
		var p struct {
			VirtualMachine *struct {
				ID string `json:"id"`
			} `json:"virtualMachine"`
			Primary          bool   `json:"primary"`
			MACAddress       string `json:"macAddress"`
			IPConfigurations []struct {
				Properties struct {
					PrivateIPAddress string `json:"privateIPAddress"`
				} `json:"properties"`
			} `json:"ipConfigurations"`
		}
		if json.Unmarshal(r.Properties, &p) != nil || p.VirtualMachine == nil {
			continue
		}
		n := nicInfo{primary: p.Primary, mac: normaliseMAC(p.MACAddress)}
		for _, ipc := range p.IPConfigurations {
			if ip := ipc.Properties.PrivateIPAddress; ip != "" {
				n.ips = append(n.ips, ip)
			}
		}
		vm := strings.ToLower(p.VirtualMachine.ID)
		out[vm] = append(out[vm], n)
	}
	for _, list := range out {
		slices.SortStableFunc(list, func(a, b nicInfo) int {
			if a.primary != b.primary {
				if a.primary {
					return -1
				}
				return 1
			}
			return cmp.Compare(a.mac, b.mac)
		})
	}
	return out
}

// normaliseMAC turns Azure's "00-0D-3A-12-34-56" into "00:0d:3a:12:34:56";
// "" if it isn't a MAC address.
func normaliseMAC(s string) string {
	s = strings.ToLower(strings.ReplaceAll(strings.ReplaceAll(s, "-", ""), ":", ""))
	if len(s) != 12 {
		return ""
	}
	for _, ch := range s {
		if !strings.ContainsRune("0123456789abcdef", ch) {
			return ""
		}
	}
	var b strings.Builder
	for i := 0; i < 12; i += 2 {
		if i > 0 {
			b.WriteByte(':')
		}
		b.WriteString(s[i : i+2])
	}
	return b.String()
}

func vmItem(r resource, sub subscription, nics []nicInfo) ingest.Item {
	item, obs := baseItem("vm", r, sub)
	var p struct {
		VMID            string `json:"vmId"`
		HardwareProfile struct {
			VMSize string `json:"vmSize"`
		} `json:"hardwareProfile"`
		OSProfile struct {
			ComputerName string `json:"computerName"`
		} `json:"osProfile"`
		Extended struct {
			InstanceView struct {
				PowerState struct {
					Code string `json:"code"`
				} `json:"powerState"`
			} `json:"instanceView"`
		} `json:"extended"`
	}
	_ = json.Unmarshal(r.Properties, &p)
	vmID := strings.ToLower(p.VMID)
	obs.str("azure_vm_id", vmID)
	// vmId is the guest's SMBIOS UUID as ngcdb-agent reads it (checked on
	// a Linux VM), so an agent's report and Azure's are one CI.
	if guidPattern.MatchString(vmID) {
		item.Identity["smbios_uuid"] = jsonValue(vmID)
	}
	obs.str("vm_size", p.HardwareProfile.VMSize)
	obs.str("computer_name", p.OSProfile.ComputerName)
	if s := lowerState(p.Extended.InstanceView.PowerState.Code, "running", "stopped", "deallocated"); s != "" {
		obs["power_state"] = jsonValue(s)
	} else {
		// Starting, stopping, deallocating or unknown: keep the last state.
		item.Keep = append(item.Keep, "power_state")
	}
	var macs, ips []string
	for _, n := range nics {
		if n.mac != "" && !slices.Contains(macs, n.mac) {
			macs = append(macs, n.mac)
		}
		for _, ip := range n.ips {
			if !slices.Contains(ips, ip) {
				ips = append(ips, ip)
			}
		}
	}
	if len(macs) > 0 {
		obs["mac_addresses"] = jsonValue(macs)
	}
	if len(ips) > 0 {
		obs["ip_addresses"] = jsonValue(ips)
	}
	return item
}

// --- App Service --------------------------------------------------------

// siteKind reads a site's Azure kind ("functionapp,linux", "app",
// "functionapp,workflowapp").
func siteKind(kind string) string {
	parts := strings.Split(strings.ToLower(kind), ",")
	switch {
	case slices.Contains(parts, "workflowapp"):
		return "logic_app"
	case slices.Contains(parts, "functionapp"):
		return "function_app"
	default:
		return "web_app"
	}
}

func siteItem(r resource, sub subscription) ingest.Item {
	item, obs := baseItem("app_service_site", r, sub)
	var p struct {
		State                  string   `json:"state"`
		Enabled                *bool    `json:"enabled"`
		DefaultHostName        string   `json:"defaultHostName"`
		HostNames              []string `json:"hostNames"`
		HTTPSOnly              *bool    `json:"httpsOnly"`
		PublicNetworkAccess    string   `json:"publicNetworkAccess"`
		ServerFarmID           string   `json:"serverFarmId"`
		VirtualNetworkSubnetID string   `json:"virtualNetworkSubnetId"`
		SiteConfig             *struct {
			LinuxFxVersion   string `json:"linuxFxVersion"`
			WindowsFxVersion string `json:"windowsFxVersion"`
		} `json:"siteConfig"`
		SiteProperties *struct {
			Properties []struct {
				Name  string  `json:"name"`
				Value *string `json:"value"`
			} `json:"properties"`
		} `json:"siteProperties"`
	}
	_ = json.Unmarshal(r.Properties, &p)
	kind := strings.ToLower(r.Kind)
	parts := strings.Split(kind, ",")
	obs.str("site_kind", siteKind(kind))
	obs.str("azure_kind", kind)
	if slices.Contains(parts, "linux") {
		obs.str("os", "linux")
	} else {
		obs.str("os", "windows")
	}
	obs["container"] = jsonValue(slices.Contains(parts, "container"))
	if s := lowerState(p.State, "running", "stopped"); s != "" {
		obs["power_state"] = jsonValue(s)
	} else {
		item.Keep = append(item.Keep, "power_state")
	}
	obs.boolp("enabled", p.Enabled)
	obs.str("default_hostname", strings.ToLower(p.DefaultHostName))
	var hosts []string
	for _, h := range p.HostNames {
		if h = strings.ToLower(h); h != "" && !slices.Contains(hosts, h) {
			hosts = append(hosts, h)
		}
	}
	slices.Sort(hosts)
	if len(hosts) > 0 {
		obs["hostnames"] = jsonValue(hosts)
	}
	obs.boolp("https_only", p.HTTPSOnly)
	obs.str("public_network_access", p.PublicNetworkAccess)
	obs.str("vnet_subnet_id", strings.ToLower(p.VirtualNetworkSubnetID))
	runtime := ""
	if p.SiteConfig != nil {
		runtime = cmp.Or(p.SiteConfig.LinuxFxVersion, p.SiteConfig.WindowsFxVersion)
	}
	if runtime == "" && p.SiteProperties != nil {
		for _, kv := range p.SiteProperties.Properties {
			if kv.Value != nil && *kv.Value != "" && (strings.EqualFold(kv.Name, "LinuxFxVersion") || strings.EqualFold(kv.Name, "WindowsFxVersion")) {
				runtime = *kv.Value
				break
			}
		}
	}
	obs.str("runtime", runtime)
	if p.ServerFarmID != "" {
		item.Relationships = append(item.Relationships, ingest.Edge{Type: "runs_on", To: ingest.Ref{Type: "app_service_plan",
			Identity: map[string]json.RawMessage{"azure_resource_id": jsonValue(strings.ToLower(p.ServerFarmID))}}})
	}
	return item
}

func planItem(r resource, sub subscription) ingest.Item {
	item, obs := baseItem("app_service_plan", r, sub)
	var sku struct {
		Name     string `json:"name"`
		Tier     string `json:"tier"`
		Capacity *int   `json:"capacity"`
	}
	_ = json.Unmarshal(r.SKU, &sku)
	var p struct {
		Reserved         *bool  `json:"reserved"`
		ZoneRedundant    *bool  `json:"zoneRedundant"`
		NumberOfSites    *int   `json:"numberOfSites"`
		NumberOfWorkers  *int   `json:"numberOfWorkers"`
		MaxElasticWorker *int   `json:"maximumElasticWorkerCount"`
		Status           string `json:"status"`
	}
	_ = json.Unmarshal(r.Properties, &p)
	obs.str("sku_name", sku.Name)
	obs.str("sku_tier", sku.Tier)
	obs.intp("worker_count", cmp.Or(p.NumberOfWorkers, sku.Capacity))
	obs.intp("max_elastic_worker_count", p.MaxElasticWorker)
	if (p.Reserved != nil && *p.Reserved) || slices.Contains(strings.Split(strings.ToLower(r.Kind), ","), "linux") {
		obs.str("os", "linux")
	} else {
		obs.str("os", "windows")
	}
	obs.boolp("zone_redundant", p.ZoneRedundant)
	obs.intp("site_count", p.NumberOfSites)
	obs.str("status", p.Status)
	return item
}

// --- AKS ----------------------------------------------------------------

func aksItem(r resource, sub subscription) ingest.Item {
	item, obs := baseItem("aks_cluster", r, sub)
	var sku struct {
		Tier string `json:"tier"`
	}
	_ = json.Unmarshal(r.SKU, &sku)
	type powerState struct {
		Code string `json:"code"`
	}
	var p struct {
		KubernetesVersion        string     `json:"kubernetesVersion"`
		CurrentKubernetesVersion string     `json:"currentKubernetesVersion"`
		PowerState               powerState `json:"powerState"`
		FQDN                     string     `json:"fqdn"`
		PrivateFQDN              string     `json:"privateFQDN"`
		NodeResourceGroup        string     `json:"nodeResourceGroup"`
		APIServerAccessProfile   *struct {
			EnablePrivateCluster *bool `json:"enablePrivateCluster"`
		} `json:"apiServerAccessProfile"`
		NetworkProfile struct {
			NetworkPlugin string `json:"networkPlugin"`
			NetworkPolicy string `json:"networkPolicy"`
		} `json:"networkProfile"`
		AgentPoolProfiles []struct {
			Name                       string     `json:"name"`
			Mode                       string     `json:"mode"`
			VMSize                     string     `json:"vmSize"`
			Count                      *int       `json:"count"`
			MinCount                   *int       `json:"minCount"`
			MaxCount                   *int       `json:"maxCount"`
			EnableAutoScaling          *bool      `json:"enableAutoScaling"`
			OSType                     string     `json:"osType"`
			OSSKU                      string     `json:"osSKU"`
			OrchestratorVersion        string     `json:"orchestratorVersion"`
			CurrentOrchestratorVersion string     `json:"currentOrchestratorVersion"`
			AvailabilityZones          []string   `json:"availabilityZones"`
			PowerState                 powerState `json:"powerState"`
			VNetSubnetID               string     `json:"vnetSubnetID"`
		} `json:"agentPoolProfiles"`
	}
	_ = json.Unmarshal(r.Properties, &p)
	obs.str("kubernetes_version", cmp.Or(p.CurrentKubernetesVersion, p.KubernetesVersion))
	if s := lowerState(p.PowerState.Code, "running", "stopped"); s != "" {
		obs["power_state"] = jsonValue(s)
	} else {
		item.Keep = append(item.Keep, "power_state")
	}
	obs.str("sku_tier", sku.Tier)
	private := p.APIServerAccessProfile != nil && p.APIServerAccessProfile.EnablePrivateCluster != nil && *p.APIServerAccessProfile.EnablePrivateCluster
	obs["private_cluster"] = jsonValue(private)
	if private {
		obs.str("api_server_fqdn", strings.ToLower(cmp.Or(p.PrivateFQDN, p.FQDN)))
	} else {
		obs.str("api_server_fqdn", strings.ToLower(p.FQDN))
	}
	obs.str("node_resource_group", p.NodeResourceGroup)
	obs.str("network_plugin", p.NetworkProfile.NetworkPlugin)
	obs.str("network_policy", p.NetworkProfile.NetworkPolicy)
	pools := make([]map[string]any, 0, len(p.AgentPoolProfiles))
	for _, ap := range p.AgentPoolProfiles {
		pool := map[string]any{"name": ap.Name}
		put := func(k string, v any, ok bool) {
			if ok {
				pool[k] = v
			}
		}
		put("mode", ap.Mode, ap.Mode != "")
		put("vm_size", ap.VMSize, ap.VMSize != "")
		put("count", derefInt(ap.Count), ap.Count != nil)
		put("min_count", derefInt(ap.MinCount), ap.MinCount != nil)
		put("max_count", derefInt(ap.MaxCount), ap.MaxCount != nil)
		put("autoscaling", ap.EnableAutoScaling != nil && *ap.EnableAutoScaling, ap.EnableAutoScaling != nil)
		put("os_type", ap.OSType, ap.OSType != "")
		put("os_sku", ap.OSSKU, ap.OSSKU != "")
		v := cmp.Or(ap.CurrentOrchestratorVersion, ap.OrchestratorVersion)
		put("kubernetes_version", v, v != "")
		zones := slices.Sorted(slices.Values(ap.AvailabilityZones))
		put("zones", zones, len(zones) > 0)
		put("power_state", ap.PowerState.Code, ap.PowerState.Code != "")
		put("vnet_subnet_id", strings.ToLower(ap.VNetSubnetID), ap.VNetSubnetID != "")
		pools = append(pools, pool)
	}
	slices.SortFunc(pools, func(a, b map[string]any) int { return cmp.Compare(a["name"].(string), b["name"].(string)) })
	if len(pools) > 0 {
		obs["node_pools"] = jsonValue(pools)
	}
	return item
}

func derefInt(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}

// --- storage accounts ---------------------------------------------------

func storageItem(r resource, sub subscription) ingest.Item {
	item, obs := baseItem("storage_account", r, sub)
	var sku struct {
		Name string `json:"name"`
	}
	_ = json.Unmarshal(r.SKU, &sku)
	var p struct {
		AccessTier               string `json:"accessTier"`
		IsHNSEnabled             *bool  `json:"isHnsEnabled"`
		SupportsHTTPSTrafficOnly *bool  `json:"supportsHttpsTrafficOnly"`
		MinimumTLSVersion        string `json:"minimumTlsVersion"`
		AllowBlobPublicAccess    *bool  `json:"allowBlobPublicAccess"`
		AllowSharedKeyAccess     *bool  `json:"allowSharedKeyAccess"`
		PublicNetworkAccess      string `json:"publicNetworkAccess"`
		NetworkACLs              struct {
			DefaultAction string `json:"defaultAction"`
		} `json:"networkAcls"`
		PrimaryEndpoints struct {
			Blob string `json:"blob"`
		} `json:"primaryEndpoints"`
	}
	_ = json.Unmarshal(r.Properties, &p)
	obs.str("account_kind", r.Kind)
	obs.str("sku_name", sku.Name)
	obs.str("access_tier", p.AccessTier)
	obs.boolp("hierarchical_namespace", p.IsHNSEnabled)
	obs.boolp("https_only", p.SupportsHTTPSTrafficOnly)
	obs.str("minimum_tls_version", p.MinimumTLSVersion)
	obs.boolp("allow_blob_public_access", p.AllowBlobPublicAccess)
	obs.boolp("allow_shared_key_access", p.AllowSharedKeyAccess)
	obs.str("public_network_access", p.PublicNetworkAccess)
	obs.str("network_default_action", p.NetworkACLs.DefaultAction)
	obs.str("blob_endpoint", p.PrimaryEndpoints.Blob)
	return item
}
