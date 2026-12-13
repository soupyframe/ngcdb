// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"encoding/json"
	"net/url"
	"slices"
	"strings"
	"sync"

	"github.com/soupyframe/ngcdb/ingest"
)

// Azure API Management instances, as Resource Graph spells them. Their
// APIs are not in Resource Graph: they are listed per instance over ARM.
const typeAPIM = "microsoft.apimanagement/service"

func apimServiceItem(r resource, sub subscription) ingest.Item {
	item, obs := baseItem("api_management_service", r, sub)
	var sku struct {
		Name     string `json:"name"`
		Capacity *int   `json:"capacity"`
	}
	_ = json.Unmarshal(r.SKU, &sku)
	var p struct {
		GatewayURL         string   `json:"gatewayUrl"`
		DeveloperPortalURL string   `json:"developerPortalUrl"`
		PublicIPs          []string `json:"publicIPAddresses"`
		PrivateIPs         []string `json:"privateIPAddresses"`
		VNetType           string   `json:"virtualNetworkType"`
		VNetConfig         *struct {
			SubnetID string `json:"subnetResourceId"`
		} `json:"virtualNetworkConfiguration"`
		PlatformVersion     string `json:"platformVersion"`
		PublicNetworkAccess string `json:"publicNetworkAccess"`
		HostnameConfigs     []struct {
			Type     string `json:"type"`
			HostName string `json:"hostName"`
		} `json:"hostnameConfigurations"`
		AdditionalLocations []struct {
			Location string `json:"location"`
		} `json:"additionalLocations"`
	}
	_ = json.Unmarshal(r.Properties, &p)
	obs.str("sku_name", sku.Name)
	obs.intp("sku_capacity", sku.Capacity)
	obs.str("gateway_url", strings.ToLower(p.GatewayURL))
	obs.str("developer_portal_url", strings.ToLower(p.DeveloperPortalURL))
	// The gateway's host names: its own and the custom ones (Proxy), so a
	// monitoring check that names the gateway by host finds it.
	var hosts []string
	if u, err := url.Parse(p.GatewayURL); err == nil && u.Hostname() != "" {
		hosts = append(hosts, strings.ToLower(u.Hostname()))
	}
	for _, h := range p.HostnameConfigs {
		if strings.EqualFold(h.Type, "Proxy") {
			hosts = appendNew(hosts, strings.ToLower(h.HostName))
		}
	}
	if len(hosts) > 0 {
		obs["hostnames"] = jsonValue(hosts)
	}
	if len(p.PublicIPs) > 0 {
		obs["public_ip_addresses"] = jsonValue(p.PublicIPs)
	}
	if len(p.PrivateIPs) > 0 {
		obs["private_ip_addresses"] = jsonValue(p.PrivateIPs)
	}
	if v := strings.ToLower(p.VNetType); v != "" {
		obs.str("vnet_type", v)
	}
	if p.VNetConfig != nil {
		obs.str("vnet_subnet_id", strings.ToLower(p.VNetConfig.SubnetID))
	}
	obs.str("platform_version", p.PlatformVersion)
	obs.str("public_network_access", p.PublicNetworkAccess)
	var locs []string
	for _, l := range p.AdditionalLocations {
		locs = appendNew(locs, regionName(l.Location))
	}
	if len(locs) > 0 {
		obs["additional_locations"] = jsonValue(locs)
	}
	return item
}

// apimAPIList is one instance's APIs, or why they couldn't be listed.
type apimAPIList struct {
	rows []resource
	err  error
}

// apimAPIs lists every instance's APIs, in parallel.
func (c *collector) apimAPIs(ctx context.Context, services []resource) map[string]apimAPIList {
	out := map[string]apimAPIList{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, max(c.concurrency, 1))
	for _, s := range services {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			rows, err := c.arm.apimAPIs(ctx, strings.ToLower(s.ID))
			mu.Lock()
			out[strings.ToLower(s.ID)] = apimAPIList{rows: rows, err: err}
			mu.Unlock()
		}()
	}
	wg.Wait()
	return out
}

// apimAPI is the part of an API's properties read.
type apimAPI struct {
	DisplayName          string   `json:"displayName"`
	Path                 string   `json:"path"`
	ServiceURL           string   `json:"serviceUrl"`
	Protocols            []string `json:"protocols"`
	APIType              string   `json:"type"`
	APIVersion           string   `json:"apiVersion"`
	APIRevision          string   `json:"apiRevision"`
	IsCurrent            *bool    `json:"isCurrent"`
	SubscriptionRequired *bool    `json:"subscriptionRequired"`
}

func decodeAPI(r resource) apimAPI {
	var p apimAPI
	_ = json.Unmarshal(r.Properties, &p)
	return p
}

// currentRevision is whether an API row is the revision callers get: the
// list holds the others too ("orders;rev=2").
func currentRevision(r resource) bool {
	if strings.Contains(r.Name, ";") {
		return false
	}
	p := decodeAPI(r)
	return p.IsCurrent == nil || *p.IsCurrent
}

// backendURL is an API's backend as scheme, host, port if not the
// default, and path; never the query (a Logic App trigger URL's sig= is
// a secret), user info or fragment. Nil if it is no absolute URL.
func backendURL(s string) *url.URL {
	u, err := url.Parse(strings.TrimSpace(s))
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil
	}
	host := strings.ToLower(u.Hostname())
	if port := u.Port(); port != "" && !(u.Scheme == "https" && port == "443") && !(u.Scheme == "http" && port == "80") {
		host += ":" + port
	}
	return &url.URL{Scheme: u.Scheme, Host: host, Path: strings.TrimRight(u.Path, "/")}
}

// backends finds the CI an API's backend URL is, among what the run
// collects: an App Service site by any of its host names, or a Logic App
// by its access endpoint (host and /workflows/<id>).
type backends struct {
	sites     map[string]string // host → site ARM ID
	workflows map[string]string // "<host>/workflows/<id>" → workflow ARM ID
}

func newBackends(sites, workflows []resource) backends {
	b := backends{sites: map[string]string{}, workflows: map[string]string{}}
	for _, r := range sites {
		var p struct {
			DefaultHostName string   `json:"defaultHostName"`
			HostNames       []string `json:"hostNames"`
		}
		_ = json.Unmarshal(r.Properties, &p)
		for _, h := range append(p.HostNames, p.DefaultHostName) {
			if h != "" {
				b.sites[strings.ToLower(h)] = strings.ToLower(r.ID)
			}
		}
	}
	for _, r := range workflows {
		var p struct {
			AccessEndpoint string `json:"accessEndpoint"`
		}
		_ = json.Unmarshal(r.Properties, &p)
		if key := workflowKey(backendURL(p.AccessEndpoint)); key != "" {
			b.workflows[key] = strings.ToLower(r.ID)
		}
	}
	return b
}

// workflowKey is a Logic App URL's host and "/workflows/<id>", "" if it
// names no workflow.
func workflowKey(u *url.URL) string {
	if u == nil {
		return ""
	}
	parts := strings.Split(strings.Trim(strings.ToLower(u.Path), "/"), "/")
	if len(parts) < 2 || parts[0] != "workflows" || parts[1] == "" {
		return ""
	}
	return u.Host + "/workflows/" + parts[1]
}

// find returns the backend's CI type and ARM ID, if the run has it.
func (b backends) find(u *url.URL) (string, string) {
	if u == nil {
		return "", ""
	}
	if id, ok := b.workflows[workflowKey(u)]; ok {
		return "logic_app_workflow", id
	}
	if id, ok := b.sites[u.Hostname()]; ok {
		return "app_service_site", id
	}
	return "", ""
}

func apimAPIItem(r resource, service resource, sub subscription, k known, b backends) ingest.Item {
	// An API row carries neither the instance's region nor its tags.
	if r.Location == "" {
		r.Location = service.Location
	}
	if r.SubscriptionID == "" {
		r.SubscriptionID = service.SubscriptionID
	}
	item, obs := baseItem("api_management_api", r, sub)
	p := decodeAPI(r)
	obs.str("display_name", p.DisplayName)
	obs.str("path", p.Path)
	apiType := strings.ToLower(p.APIType)
	if apiType == "" {
		apiType = "http"
	}
	obs.str("api_type", apiType)
	var protocols []string
	for _, pr := range p.Protocols {
		protocols = appendNew(protocols, strings.ToLower(pr))
	}
	slices.Sort(protocols)
	if len(protocols) > 0 {
		obs["protocols"] = jsonValue(protocols)
	}
	obs.str("api_version", p.APIVersion)
	obs.str("api_revision", p.APIRevision)
	obs.boolp("subscription_required", p.SubscriptionRequired)
	backend := backendURL(p.ServiceURL)
	if backend != nil {
		obs.str("backend_url", backend.String())
	}

	item.Relationships = append(item.Relationships, ingest.Edge{Type: "published_on",
		To: ingest.Ref{Type: "api_management_service",
			Identity: map[string]json.RawMessage{"azure_resource_id": jsonValue(strings.ToLower(service.ID))}}})
	// An API is no use without its backend.
	if typ, id := b.find(backend); typ != "" {
		if to, ok := k.ref(typ, id, sub.ID); ok {
			item.Relationships = append(item.Relationships, dependsOn(to, true))
		}
	}
	return item
}
