// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
)

// DefaultGroupBy is the attributes that become inventory groups when the
// caller names none (groups from type, tags, environment, role).
var DefaultGroupBy = []string{ScopeEnvironment, ScopeRole}

// Host is one inventory host: a CI with its rendered vars.
type Host struct {
	ID   string // the CI's
	Name string // inventory_hostname: the CI name
	Type string
	// ReplacedBy is the ID of the CI that took this one's place under the
	// same name (a rebuilt host), or "".
	ReplacedBy string
	Tags       []string
	// Match holds the attribute values used for group_by groups (the same
	// values used for scope matching).
	Match map[string]json.RawMessage
	Vars  map[string]any
}

// Group is one Ansible group in the JSON inventory format.
type Group struct {
	Hosts    []string `json:"hosts,omitempty"`
	Children []string `json:"children,omitempty"`
}

// Meta is the inventory's "_meta" entry.
type Meta struct {
	HostVars map[string]map[string]any `json:"hostvars"`
	// Warnings lists CIs left out because another has their name, for the
	// inventory plugin to display.
	Warnings []string `json:"warnings,omitempty"`
}

// Inventory is Ansible's JSON inventory format (as produced by inventory
// scripts and read by ngcdb.cmdb.inventory): "_meta" plus one entry per
// group, including "all".
type Inventory struct {
	Meta   Meta
	Groups map[string]*Group
}

// MarshalJSON flattens groups next to "_meta", as Ansible expects.
func (inv Inventory) MarshalJSON() ([]byte, error) {
	out := make(map[string]any, len(inv.Groups)+1)
	for name, g := range inv.Groups {
		out[name] = g
	}
	out["_meta"] = inv.Meta
	return json.Marshal(out)
}

var unsafeGroupChars = regexp.MustCompile(`[^A-Za-z0-9_]`)

// GroupName makes a valid Ansible group name: prefix + "_" + value with every
// character outside [A-Za-z0-9_] replaced by "_".
func GroupName(prefix, value string) string {
	return unsafeGroupChars.ReplaceAllString(prefix+"_"+value, "_")
}

// BuildInventory groups hosts by type ("type_<type>"), tag ("tag_<tag>") and
// each groupBy attribute ("<key>_<value>"; list values give one group per
// element). An inventory has one host per name, so when several CIs share one
// the rest are left out with a warning: those another of them replaced first,
// then all but the first. Hosts are expected sorted, so that the same one stays.
func BuildInventory(hosts []Host, groupBy []string) Inventory {
	inv := Inventory{
		Meta:   Meta{HostVars: map[string]map[string]any{}},
		Groups: map[string]*Group{},
	}
	addTo := func(group, host string) {
		g := inv.Groups[group]
		if g == nil {
			g = &Group{}
			inv.Groups[group] = g
		}
		if !slices.Contains(g.Hosts, host) {
			g.Hosts = append(g.Hosts, host)
		}
	}
	current := map[string]bool{} // names with a CI that wasn't replaced
	for _, h := range hosts {
		if h.ReplacedBy == "" {
			current[h.Name] = true
		}
	}
	used := map[string]Host{}
	for _, h := range hosts {
		if h.ReplacedBy != "" && current[h.Name] {
			inv.Meta.Warnings = append(inv.Meta.Warnings,
				fmt.Sprintf("host %q: skipped the %s CI %s, which CI %s replaced (its collector reports that one instead); values set on the old CI are not carried over, and it can be retired",
					h.Name, h.Type, h.ID, h.ReplacedBy))
			continue
		}
		if first, dup := used[h.Name]; dup {
			inv.Meta.Warnings = append(inv.Meta.Warnings,
				fmt.Sprintf("host %q: several CIs use this name; kept the %s CI %s and skipped the %s CI %s: rename or retire one",
					h.Name, first.Type, first.ID, h.Type, h.ID))
			continue
		}
		used[h.Name] = h
		inv.Meta.HostVars[h.Name] = h.Vars
		addTo(GroupName("type", h.Type), h.Name)
		for _, t := range h.Tags {
			addTo(GroupName("tag", t), h.Name)
		}
		for _, key := range groupBy {
			for _, v := range matchValues(h.Match[key]) {
				addTo(GroupName(key, v), h.Name)
			}
		}
	}
	children := make([]string, 0, len(inv.Groups))
	for name := range inv.Groups {
		children = append(children, name)
	}
	slices.Sort(children)
	inv.Groups["all"] = &Group{Children: children}
	return inv
}
