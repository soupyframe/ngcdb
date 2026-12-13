// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/soupyframe/ngcdb/ingest"
)

// Azure Event Grid custom topics, system topics and domains, as Resource
// Graph spells them. Their event subscriptions are listed per topic over
// ARM (Reader may).
const (
	typeEGTopic       = "microsoft.eventgrid/topics"
	typeEGSystemTopic = "microsoft.eventgrid/systemtopics"
	typeEGDomain      = "microsoft.eventgrid/domains"
)

var egKinds = map[string]string{typeEGTopic: "custom", typeEGSystemTopic: "system", typeEGDomain: "domain"}

// egSubscriptions is one topic's event subscriptions, or why they
// couldn't be listed.
type egSubscriptions struct {
	rows []resource
	err  error
}

// eventSubscriptions lists every topic's event subscriptions, in parallel.
// A domain's are its own (domain-level) ones; its domain topics' are not
// listed.
func (c *collector) eventSubscriptions(ctx context.Context, topics []resource) map[string]egSubscriptions {
	out := map[string]egSubscriptions{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, max(c.concurrency, 1))
	for _, t := range topics {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			id := strings.ToLower(t.ID)
			rows, err := c.arm.list(ctx, id+"/eventSubscriptions?api-version="+eventGridAPI)
			mu.Lock()
			out[id] = egSubscriptions{rows: rows, err: err}
			mu.Unlock()
		}()
	}
	wg.Wait()
	return out
}

// egDestination is where an event subscription delivers: under
// destination, or under deliveryWithResourceIdentity when it delivers
// with a managed identity.
type egDestination struct {
	EndpointType string `json:"endpointType"`
	Properties   struct {
		ResourceID      string `json:"resourceId"`
		EndpointBaseURL string `json:"endpointBaseUrl"`
	} `json:"properties"`
}

type egSubscription struct {
	ProvisioningState string         `json:"provisioningState"`
	Destination       *egDestination `json:"destination"`
	DeliveryWithIdent *struct {
		Destination *egDestination `json:"destination"`
	} `json:"deliveryWithResourceIdentity"`
	Filter struct {
		IncludedEventTypes []string `json:"includedEventTypes"`
	} `json:"filter"`
}

func decodeEGSubscription(r resource) (egSubscription, egDestination) {
	var p egSubscription
	_ = json.Unmarshal(r.Properties, &p)
	var d egDestination
	switch {
	case p.Destination != nil:
		d = *p.Destination
	case p.DeliveryWithIdent != nil && p.DeliveryWithIdent.Destination != nil:
		d = *p.DeliveryWithIdent.Destination
	}
	return p, d
}

// handler is the CI an event subscription delivers to, if the run has
// it: a function app (its function's site), a Service Bus queue or topic,
// or what a webhook's URL is (an App Service site by host, a Logic App by
// its trigger URL). Also a webhook's host, for the list on the topic.
func (k known) handler(d egDestination, b backends) (ciType, id, host string) {
	res := strings.ToLower(d.Properties.ResourceID)
	switch strings.ToLower(d.EndpointType) {
	case "azurefunction":
		if i := strings.Index(res, "/functions/"); i > 0 {
			res = res[:i]
		}
		if _, ok := k.sub[res]; ok {
			return "app_service_site", res, ""
		}
	case "servicebusqueue", "servicebustopic":
		if _, ok := k.sub[res]; ok {
			return "servicebus_entity", res, ""
		}
	case "webhook":
		u := backendURL(d.Properties.EndpointBaseURL)
		if u == nil {
			return "", "", ""
		}
		typ, id := b.find(u)
		return typ, id, u.Hostname()
	}
	return "", "", ""
}

// addEventHandlers records, for every handler the run has, the topics it
// takes events from, so the handler's own item carries the edge: an edge
// sent from the topic's item would be removed by the handler's, which
// replaces that source's edges from it. A topic whose subscriptions
// couldn't be listed adds nothing (its handlers lose the edge this run).
func (k known) addEventHandlers(topics []resource, listed map[string]egSubscriptions, b backends) {
	for _, t := range topics {
		got := listed[strings.ToLower(t.ID)]
		if got.err != nil {
			continue
		}
		for _, s := range got.rows {
			_, d := decodeEGSubscription(s)
			if _, id, _ := k.handler(d, b); id != "" {
				k.eventTopics[id] = appendNew(k.eventTopics[id], strings.ToLower(t.ID))
			}
		}
	}
}

// eventEdges are a handler's depends_on edges to the topics it takes
// events from: soft, as the handler runs on, only its event-driven work
// stops.
func (k known) eventEdges(handlerID, sub string) []ingest.Edge {
	topics := slices.Clone(k.eventTopics[strings.ToLower(handlerID)])
	slices.Sort(topics)
	var out []ingest.Edge
	for _, t := range topics {
		if to, ok := k.ref("event_grid_topic", t, sub); ok {
			out = append(out, dependsOn(to, false))
		}
	}
	return out
}

func egTopicItem(r resource, sub subscription, got egSubscriptions, k known, b backends) (ingest.Item, error) {
	item, obs := baseItem("event_grid_topic", r, sub)
	var p struct {
		Endpoint            string `json:"endpoint"`
		InputSchema         string `json:"inputSchema"`
		PublicNetworkAccess string `json:"publicNetworkAccess"`
		DisableLocalAuth    *bool  `json:"disableLocalAuth"`
		Source              string `json:"source"`
		TopicType           string `json:"topicType"`
	}
	_ = json.Unmarshal(r.Properties, &p)
	kind := egKinds[strings.ToLower(r.Type)]
	obs.str("topic_kind", kind)
	obs.str("source_type", p.TopicType)
	obs.str("endpoint", strings.ToLower(p.Endpoint))
	obs.str("input_schema", p.InputSchema)
	obs.str("public_network_access", p.PublicNetworkAccess)
	obs.boolp("local_auth_disabled", p.DisableLocalAuth)

	if got.err != nil {
		// Keep the list as it was; the run is sent as a delta.
		item.Keep = append(item.Keep, "subscriptions")
	} else {
		list := []map[string]any{}
		for _, s := range got.rows {
			sp, d := decodeEGSubscription(s)
			e := map[string]any{"name": s.Name}
			if d.EndpointType != "" {
				e["endpoint_type"] = d.EndpointType
			}
			if _, _, host := k.handler(d, b); host != "" {
				e["endpoint_host"] = host
			}
			if len(sp.Filter.IncludedEventTypes) > 0 {
				types := slices.Clone(sp.Filter.IncludedEventTypes)
				slices.Sort(types)
				e["event_types"] = types
			}
			if sp.ProvisioningState != "" {
				e["status"] = sp.ProvisioningState
			}
			list = append(list, e)
		}
		slices.SortFunc(list, func(a, b map[string]any) int {
			return strings.Compare(strings.ToLower(a["name"].(string)), strings.ToLower(b["name"].(string)))
		})
		obs["subscriptions"] = jsonValue(list)
	}

	// A system topic publishes its source's events: none when it fails.
	if kind == "system" {
		src := strings.ToLower(p.Source)
		if typ, ok := k.typeOf[src]; ok {
			if to, ok := k.ref(typ, src, sub.ID); ok {
				item.Relationships = append(item.Relationships, dependsOn(to, false))
			}
		}
	}
	if got.err != nil {
		return item, fmt.Errorf("event grid %s: event subscriptions: %w", r.Name, got.err)
	}
	return item, nil
}
