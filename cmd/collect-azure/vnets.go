// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"slices"
	"strings"

	"github.com/soupyframe/ngcdb/ingest"
)

// Virtual networks go to IPAM, not the CI store: each VNet's address
// spaces and its subnets are prefixes Azure masters, sent whole per
// subscription to PUT /api/managed-prefixes/{source}. ngcdb shows them
// read-only and nests them under the blocks the network team keeps.
const typeVNet = "microsoft.network/virtualnetworks"

// managedPrefix is one prefix of PUT /api/managed-prefixes/{source}.
type managedPrefix struct {
	ExternalID  string  `json:"external_id"`
	Prefix      string  `json:"prefix"`
	Name        string  `json:"name"`
	Description string  `json:"description"`
	Site        string  `json:"site"`
	Gateway     *string `json:"gateway,omitempty"`
}

// prefixSet is one subscription's prefixes, as sent (and printed by -dry-run).
type prefixSet struct {
	Scope    map[string]string `json:"scope"`
	Prefixes []managedPrefix   `json:"prefixes"`
}

// vnetPrefixes turns a subscription's VNets into prefixes: each address
// space, then each subnet's prefixes. The external ID is the lower-cased
// ARM ID and the CIDR, as a VNet or subnet may have several. A space that
// is also one of its subnets is sent once, as the subnet.
func vnetPrefixes(vnets []resource, sub subscription) []managedPrefix {
	out := []managedPrefix{}
	for _, r := range vnets {
		var p struct {
			AddressSpace struct {
				AddressPrefixes []string `json:"addressPrefixes"`
			} `json:"addressSpace"`
			Subnets []struct {
				ID         string `json:"id"`
				Name       string `json:"name"`
				Properties struct {
					AddressPrefix   string   `json:"addressPrefix"`
					AddressPrefixes []string `json:"addressPrefixes"`
				} `json:"properties"`
			} `json:"subnets"`
		}
		_ = json.Unmarshal(r.Properties, &p)
		id := strings.ToLower(r.ID)
		rg := resourceGroup(r.ID)
		region := strings.ToLower(r.Location)
		var subnets []managedPrefix
		subnetCIDRs := map[string]bool{}
		for _, s := range p.Subnets {
			cidrs := s.Properties.AddressPrefixes
			if s.Properties.AddressPrefix != "" {
				cidrs = append([]string{s.Properties.AddressPrefix}, cidrs...)
			}
			for _, c := range uniqueCIDRs(cidrs) {
				subnetCIDRs[c.String()] = true
				mp := managedPrefix{ExternalID: strings.ToLower(s.ID) + "|" + c.String(), Prefix: c.String(),
					Name: r.Name + "/" + s.Name, Site: region,
					Description: fmt.Sprintf("Azure subnet of %s (%s, %s)", r.Name, rg, sub.Name)}
				if gw, ok := azureGateway(c); ok {
					mp.Gateway = &gw
				}
				subnets = append(subnets, mp)
			}
		}
		for _, c := range uniqueCIDRs(p.AddressSpace.AddressPrefixes) {
			if subnetCIDRs[c.String()] {
				continue
			}
			out = append(out, managedPrefix{ExternalID: id + "|" + c.String(), Prefix: c.String(), Name: r.Name, Site: region,
				Description: fmt.Sprintf("Azure virtual network (%s, %s)", rg, sub.Name)})
		}
		out = append(out, subnets...)
	}
	slices.SortFunc(out, func(a, b managedPrefix) int { return strings.Compare(a.ExternalID, b.ExternalID) })
	return out
}

// uniqueCIDRs parses CIDRs into canonical prefixes, dropping bad and
// repeated ones.
func uniqueCIDRs(in []string) []netip.Prefix {
	var out []netip.Prefix
	for _, s := range in {
		p, err := netip.ParsePrefix(strings.TrimSpace(s))
		if err != nil {
			continue
		}
		p = p.Masked()
		if !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}

// azureGateway is an IPv4 subnet's default gateway: Azure reserves the
// first address after the network one for it.
func azureGateway(p netip.Prefix) (string, bool) {
	if !p.Addr().Is4() || p.Bits() > 29 {
		return "", false
	}
	return p.Addr().Next().String(), true
}

// putPrefixes sends one subscription's prefixes; false if it failed.
// Prefixes whose CIDR ngcdb already holds are logged, not a failure.
func putPrefixes(ctx context.Context, l *slog.Logger, c *ingest.Client, set prefixSet) bool {
	body, err := json.Marshal(set)
	if err != nil {
		l.Error("prefixes", "err", err)
		return false
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut,
		strings.TrimRight(c.BaseURL, "/")+"/api/v1/managed-prefixes/"+c.Source, bytes.NewReader(body))
	if err != nil {
		l.Error("prefixes", "err", err)
		return false
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("Content-Type", "application/json")
	if c.UserAgent != "" {
		req.Header.Set("User-Agent", c.UserAgent)
	}
	hc := c.HTTPClient
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		l.Error("prefixes: send failed", "err", err)
		return false
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed {
		l.Error("prefixes: the server has no PUT /api/v1/managed-prefixes; upgrade it", "status", resp.StatusCode)
		return false
	}
	if resp.StatusCode != http.StatusOK {
		l.Error("prefixes: rejected", "status", resp.StatusCode, "body", strings.TrimSpace(string(data)))
		return false
	}
	var res struct {
		Created, Updated, Unchanged, Deleted int
		Conflicts                            []struct {
			ExternalID string `json:"external_id"`
			Prefix     string `json:"prefix"`
			HeldBy     string `json:"held_by"`
			ManagedBy  string `json:"managed_by"`
		}
	}
	if err := json.Unmarshal(data, &res); err != nil {
		l.Error("prefixes: decode", "err", err)
		return false
	}
	l.Info("prefixes sent", "prefixes", len(set.Prefixes), "created", res.Created, "updated", res.Updated,
		"unchanged", res.Unchanged, "deleted", res.Deleted, "conflicts", len(res.Conflicts))
	for _, cf := range res.Conflicts {
		held := "a prefix people manage"
		if cf.ManagedBy != "" {
			held = "a prefix " + cf.ManagedBy + " manages"
		}
		l.Warn("prefix not written: ngcdb already has its CIDR", "prefix", cf.Prefix, "external_id", cf.ExternalID,
			"held_by", cf.HeldBy, "as", held)
	}
	return true
}
