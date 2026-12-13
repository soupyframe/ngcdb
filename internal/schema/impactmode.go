// SPDX-License-Identifier: AGPL-3.0-only

package schema

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
)

// KeywordImpactMode, set to true on one property of a relationship type's
// attribute schema, makes that edge attribute override the type's impact
// mode for the one edge that sets it. depends_on is degraded,
// but "shop-web depends_on payment-api" with impact: full says
// the web app can't take orders without its payment API. The property must
// be an enum of impact modes; the impact direction stays the type's.
const KeywordImpactMode = "x-ngcdb-impact-mode"

// ImpactModeKey returns the property of a relationship type's attribute
// schema marked with x-ngcdb-impact-mode, or "" if none is.
func ImpactModeKey(attributeSchema json.RawMessage) string {
	keys, _ := impactModeKeys(attributeSchema)
	if len(keys) == 1 {
		return keys[0]
	}
	return ""
}

// impactModeKeys lists the marked properties, and problems with them.
func impactModeKeys(attributeSchema json.RawMessage) (keys []string, errs []string) {
	var top struct {
		Properties map[string]map[string]any `json:"properties"`
	}
	if json.Unmarshal(attributeSchema, &top) != nil {
		return nil, nil
	}
	names := make([]string, 0, len(top.Properties))
	for k := range top.Properties {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		p := top.Properties[k]
		v, ok := p[KeywordImpactMode]
		if !ok {
			continue
		}
		if v != true {
			errs = append(errs, fmt.Sprintf("attribute_schema.properties.%s: %s must be true", k, KeywordImpactMode))
			continue
		}
		keys = append(keys, k)
		enum, _ := p["enum"].([]any)
		if len(enum) == 0 {
			errs = append(errs, fmt.Sprintf("attribute_schema.properties.%s: %s needs an enum of impact modes %v", k, KeywordImpactMode, impactModes))
		}
		for _, e := range enum {
			if s, ok := e.(string); !ok || !slices.Contains(impactModes, s) {
				errs = append(errs, fmt.Sprintf("attribute_schema.properties.%s: enum value %q is not an impact mode %v", k, fmt.Sprint(e), impactModes))
			}
		}
	}
	if len(keys) > 1 {
		errs = append(errs, fmt.Sprintf("attribute_schema: only one property may set %s, found %v", KeywordImpactMode, keys))
	}
	return keys, errs
}
