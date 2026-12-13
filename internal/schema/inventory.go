// SPDX-License-Identifier: AGPL-3.0-only

package schema

import "encoding/json"

// KeywordInventory, set to true at the top level of a type's attribute
// schema, makes the type's CIs hosts in the Ansible inventory
// (GET /api/inventory). Types without it (certificates, services, …) are
// left out unless the caller asks for them by name.
const KeywordInventory = "x-ngcdb-inventory"

// InventoryHost reports whether an attribute schema sets
// x-ngcdb-inventory: true.
func InventoryHost(attributeSchema json.RawMessage) bool {
	var top map[string]json.RawMessage
	if json.Unmarshal(attributeSchema, &top) != nil {
		return false
	}
	var v bool
	return json.Unmarshal(top[KeywordInventory], &v) == nil && v
}

// KeywordImpactSummary, set to true at the top level of a type's attribute
// schema, names the type's CIs in an impact answer's summary (impact.Named)
// when a failure reaches them, so an alert can say which services it
// affects. Set it on the few types an alert should name.
const KeywordImpactSummary = "x-ngcdb-impact-summary"

// KeywordDetail, set to true at the top level of a type's attribute
// schema, marks the type's CIs as details of another CI (a port a host
// listens on). The server only checks it is a boolean; views that draw many
// CIs at once (the UI's What if graph and its CI picker) fold such CIs into
// the CI they were reached from unless asked to show them.
const KeywordDetail = "x-ngcdb-detail"
