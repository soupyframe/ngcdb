// SPDX-License-Identifier: AGPL-3.0-only

package schema

// IP addresses in CI attributes: a property whose schema has format ipv4 or
// ipv6 (directly, on its array items, or in an anyOf / oneOf branch of
// either) holds IP addresses. IPAM reads these values to say which CI uses
// an address (GET /api/resolve), so no extra keyword is needed: the format
// a type already declares for validation is enough.

// isIPSchema reports whether a property's schema describes an IP address or
// a list of them.
func isIPSchema(m map[string]any) bool {
	if hasIPFormat(m) {
		return true
	}
	if items, ok := m["items"].(map[string]any); ok && hasIPFormat(items) {
		return true
	}
	return false
}

func hasIPFormat(m map[string]any) bool {
	if f, _ := m["format"].(string); f == "ipv4" || f == "ipv6" {
		return true
	}
	for _, k := range []string{"anyOf", "oneOf"} {
		branches, _ := m[k].([]any)
		for _, b := range branches {
			if bm, ok := b.(map[string]any); ok {
				if f, _ := bm["format"].(string); f == "ipv4" || f == "ipv6" {
					return true
				}
			}
		}
	}
	return false
}

// IPKeys returns the properties that hold IP addresses (format ipv4 or
// ipv6), sorted.
func (c *Compiled) IPKeys() []string {
	var keys []string
	for _, k := range c.Keys() {
		if c.props[k].IP {
			keys = append(keys, k)
		}
	}
	return keys
}
