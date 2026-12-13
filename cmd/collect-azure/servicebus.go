// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/soupyframe/ngcdb/ingest"
)

// Azure Service Bus namespaces, as Resource Graph spells them. Their
// queues, topics and topic subscriptions are not in Resource Graph: they
// are listed per namespace over ARM (Reader may).
const typeSBNamespace = "microsoft.servicebus/namespaces"

// sbHost reads a Service Bus namespace's host out of an endpoint
// ("https://ns.servicebus.windows.net:443/", "sb://ns.servicebus.windows.net/"),
// a connection string or a bare host; "" if there is none.
var sbHostPattern = regexp.MustCompile(`(?i)([a-z0-9][a-z0-9-]*\.servicebus\.(?:windows\.net|usgovcloudapi\.net|chinacloudapi\.cn))`)

func sbHost(s string) string {
	if m := sbHostPattern.FindStringSubmatch(s); m != nil {
		return strings.ToLower(m[1])
	}
	return ""
}

func sbNamespaceItem(r resource, sub subscription) ingest.Item {
	item, obs := baseItem("servicebus_namespace", r, sub)
	var sku struct {
		Name     string `json:"name"`
		Tier     string `json:"tier"`
		Capacity *int   `json:"capacity"`
	}
	_ = json.Unmarshal(r.SKU, &sku)
	var p struct {
		Endpoint            string `json:"serviceBusEndpoint"`
		Status              string `json:"status"`
		ZoneRedundant       *bool  `json:"zoneRedundant"`
		DisableLocalAuth    *bool  `json:"disableLocalAuth"`
		MinimumTLSVersion   string `json:"minimumTlsVersion"`
		PublicNetworkAccess string `json:"publicNetworkAccess"`
	}
	_ = json.Unmarshal(r.Properties, &p)
	obs.str("sku_name", cmp.Or(sku.Tier, sku.Name))
	obs.intp("sku_capacity", sku.Capacity)
	obs.str("hostname", sbHost(p.Endpoint))
	obs.str("status", p.Status)
	obs.boolp("zone_redundant", p.ZoneRedundant)
	obs.boolp("local_auth_disabled", p.DisableLocalAuth)
	obs.str("minimum_tls_version", p.MinimumTLSVersion)
	obs.str("public_network_access", p.PublicNetworkAccess)
	return item
}

// sbNamespace is one namespace's queues and topics, each topic's
// subscriptions, or why they couldn't be listed.
type sbNamespace struct {
	queues, topics []resource
	subs           map[string][]resource // lower-cased topic ID → its subscriptions
	err            error
}

// serviceBus lists every namespace's queues and topics, then each topic's
// subscriptions, a namespace at a time and namespaces in parallel.
func (c *collector) serviceBus(ctx context.Context, namespaces []resource) map[string]sbNamespace {
	out := map[string]sbNamespace{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, max(c.concurrency, 1))
	for _, ns := range namespaces {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			id := strings.ToLower(ns.ID)
			got := sbNamespace{subs: map[string][]resource{}}
			got.queues, got.err = c.arm.list(ctx, id+"/queues?api-version="+serviceBusAPI)
			if got.err == nil {
				got.topics, got.err = c.arm.list(ctx, id+"/topics?api-version="+serviceBusAPI)
			}
			for _, t := range got.topics {
				if got.err != nil {
					break
				}
				tid := strings.ToLower(t.ID)
				var rows []resource
				rows, got.err = c.arm.list(ctx, tid+"/subscriptions?api-version="+serviceBusAPI)
				got.subs[tid] = rows
			}
			mu.Lock()
			out[id] = got
			mu.Unlock()
		}()
	}
	wg.Wait()
	return out
}

// sbProps is the part of a queue's, topic's or subscription's properties
// read. Counts, sizes and access times are left out: they change all the
// time and are monitoring, not configuration.
type sbProps struct {
	Status                    string `json:"status"`
	MaxSizeInMegabytes        *int   `json:"maxSizeInMegabytes"`
	EnablePartitioning        *bool  `json:"enablePartitioning"`
	RequiresSession           *bool  `json:"requiresSession"`
	RequiresDuplicateDetect   *bool  `json:"requiresDuplicateDetection"`
	MaxDeliveryCount          *int   `json:"maxDeliveryCount"`
	DeadLetteringOnExpiration *bool  `json:"deadLetteringOnMessageExpiration"`
	DefaultMessageTimeToLive  string `json:"defaultMessageTimeToLive"`
	ForwardTo                 string `json:"forwardTo"`
	ForwardDeadLetteredTo     string `json:"forwardDeadLetteredMessagesTo"`
}

func decodeSB(r resource) sbProps {
	var p sbProps
	_ = json.Unmarshal(r.Properties, &p)
	return p
}

// forwards are the entities in the same namespace a queue or
// subscription forwards to, lower-cased; a target in another namespace
// (a URL) is not followed.
func (p sbProps) forwards() []string {
	var out []string
	for _, f := range []string{p.ForwardTo, p.ForwardDeadLetteredTo} {
		if f = strings.ToLower(strings.TrimSpace(f)); f != "" && !strings.ContainsAny(f, ":/") {
			out = appendNew(out, f)
		}
	}
	return out
}

// sbEntityKey keys an entity by its namespace and name, lower-cased.
func sbEntityKey(namespaceID, name string) string {
	return strings.ToLower(namespaceID) + "|" + strings.ToLower(name)
}

func sbEntityItem(r resource, kind string, ns resource, subs []resource, sub subscription, k known) ingest.Item {
	// A queue or topic row carries neither the namespace's region nor its tags.
	if r.Location == "" {
		r.Location = ns.Location
	}
	if r.SubscriptionID == "" {
		r.SubscriptionID = ns.SubscriptionID
	}
	item, obs := baseItem("servicebus_entity", r, sub)
	p := decodeSB(r)
	obs.str("entity_kind", kind)
	obs.str("status", p.Status)
	obs.intp("max_size_mb", p.MaxSizeInMegabytes)
	obs.boolp("partitioned", p.EnablePartitioning)
	obs.boolp("duplicate_detection", p.RequiresDuplicateDetect)
	obs.str("default_message_ttl", p.DefaultMessageTimeToLive)
	if kind == "queue" {
		obs.boolp("requires_session", p.RequiresSession)
		obs.intp("max_delivery_count", p.MaxDeliveryCount)
		obs.boolp("dead_letter_on_expiry", p.DeadLetteringOnExpiration)
	}
	forwards := p.forwards()
	if kind == "topic" {
		list := []map[string]any{}
		for _, s := range subs {
			sp := decodeSB(s)
			e := map[string]any{"name": s.Name}
			if sp.Status != "" {
				e["status"] = sp.Status
			}
			if sp.RequiresSession != nil {
				e["requires_session"] = *sp.RequiresSession
			}
			if sp.MaxDeliveryCount != nil && *sp.MaxDeliveryCount >= 0 {
				e["max_delivery_count"] = *sp.MaxDeliveryCount
			}
			if sp.DeadLetteringOnExpiration != nil {
				e["dead_letter_on_expiry"] = *sp.DeadLetteringOnExpiration
			}
			list = append(list, e)
			forwards = appendNew(forwards, sp.forwards()...)
		}
		slices.SortFunc(list, func(a, b map[string]any) int {
			return strings.Compare(strings.ToLower(a["name"].(string)), strings.ToLower(b["name"].(string)))
		})
		obs["subscriptions"] = jsonValue(list)
	}

	item.Relationships = append(item.Relationships, ingest.Edge{Type: "in_namespace",
		To: ingest.Ref{Type: "servicebus_namespace",
			Identity: map[string]json.RawMessage{"azure_resource_id": jsonValue(strings.ToLower(ns.ID))}}})
	// Forwarding fails, and messages pile up here, when the target does.
	slices.Sort(forwards)
	self := strings.ToLower(r.Name)
	for _, f := range forwards {
		if f == self {
			continue
		}
		if id, ok := k.sbEntity[sbEntityKey(ns.ID, f)]; ok {
			if to, ok := k.ref("servicebus_entity", id, sub.ID); ok {
				item.Relationships = append(item.Relationships, dependsOn(to, false))
			}
		}
	}
	// The Event Grid topics delivering to it.
	item.Relationships = append(item.Relationships, k.eventEdges(r.ID, sub.ID)...)
	return item
}

// addServiceBus records what Logic Apps, connections and function apps
// may point to: namespaces by host, entities by namespace and name.
func (k known) addServiceBus(namespaces []resource, listed map[string]sbNamespace) {
	k.typed("servicebus_namespace", namespaces...)
	for _, ns := range namespaces {
		var p struct {
			Endpoint string `json:"serviceBusEndpoint"`
		}
		_ = json.Unmarshal(ns.Properties, &p)
		if h := sbHost(p.Endpoint); h != "" {
			k.sbNamespace[h] = strings.ToLower(ns.ID)
		}
		got := listed[strings.ToLower(ns.ID)]
		if got.err != nil {
			continue
		}
		for _, e := range append(slices.Clone(got.queues), got.topics...) {
			// ARM's rows carry no subscription: the namespace's.
			k.sub[strings.ToLower(e.ID)] = strings.ToLower(ns.SubscriptionID)
			k.sbEntity[sbEntityKey(ns.ID, e.Name)] = strings.ToLower(e.ID)
		}
	}
}

// addServiceBusItems adds every namespace's queues and topics to its
// subscription's request; a namespace that couldn't be listed makes that
// subscription a delta, leaving its entities as they were.
func addServiceBusItems(namespaces []resource, listed map[string]sbNamespace, bySub map[string]*result, k known) {
	for _, ns := range sortedByID(namespaces) {
		res := bySub[strings.ToLower(ns.SubscriptionID)]
		if res == nil {
			continue
		}
		got := listed[strings.ToLower(ns.ID)]
		if got.err != nil {
			res.Degraded = true
			res.Warnings = append(res.Warnings, fmt.Sprintf("service bus %s: queues and topics: %v", ns.Name, got.err))
			continue
		}
		for _, q := range sortedByID(got.queues) {
			res.Request.Items = append(res.Request.Items, sbEntityItem(q, "queue", ns, nil, res.Sub, k))
		}
		for _, t := range sortedByID(got.topics) {
			res.Request.Items = append(res.Request.Items, sbEntityItem(t, "topic", ns, got.subs[strings.ToLower(t.ID)], res.Sub, k))
		}
	}
}

func sortedByID(rows []resource) []resource {
	rows = slices.Clone(rows)
	slices.SortFunc(rows, func(a, b resource) int { return strings.Compare(strings.ToLower(a.ID), strings.ToLower(b.ID)) })
	return rows
}

// sbPath reads the queue or topic a Service Bus connector action or
// trigger names in its path:
// "/@{encodeURIComponent(encodeURIComponent('orders'))}/messages" or
// "/@{encodeURIComponent(encodeURIComponent('events'))}/subscriptions/…".
var sbPath = regexp.MustCompile(`^/@\{encodeURIComponent\(encodeURIComponent\('([^']+)'\)\)\}/(?:messages|subscriptions)`)

func sbEntityName(path string) string {
	m := sbPath.FindStringSubmatch(path)
	if m == nil {
		return ""
	}
	name, err := url.PathUnescape(m[1])
	if err != nil {
		return ""
	}
	return strings.ToLower(name)
}
