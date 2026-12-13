// SPDX-License-Identifier: AGPL-3.0-only

package schema

import (
	"encoding/json"
	"fmt"
)

// KeywordAddressVia, set at the top level of a type's attribute schema to a
// relationship type name, lets an ingest edge find a CI of this type by an
// IP address instead of identity: the target is the CI of this
// type that has that relationship to a CI using the address. The endpoint
// type sets "listens_on", so an agent that sees only "this process connects
// to 192.0.2.21:5432" names the endpoint listening on the host at that
// address. The relationship must run from this type to the address's CI.
const KeywordAddressVia = "x-ngcdb-address-via"

// AddressVia returns the relationship type a schema names with
// x-ngcdb-address-via, or "" if it sets none.
func AddressVia(attributeSchema json.RawMessage) string {
	return topString(attributeSchema, KeywordAddressVia)
}

// KeywordPlacedVia, set at the top level of a type's attribute schema to a
// relationship type name, says where a CI of this type runs, for ingest
// edges that find it by name: when several CIs share the name,
// the one with that relationship to a CI the sending item also links to
// wins. The application type sets "deployed_on", so an agent's endpoint
// that listens_on db01 is exposed_by the "postgres" deployed_on db01, not
// another "postgres" elsewhere.
const KeywordPlacedVia = "x-ngcdb-placed-via"

// PlacedVia returns the relationship type a schema names with
// x-ngcdb-placed-via, or "" if it sets none.
func PlacedVia(attributeSchema json.RawMessage) string {
	return topString(attributeSchema, KeywordPlacedVia)
}

func topString(attributeSchema json.RawMessage, keyword string) string {
	var top map[string]json.RawMessage
	if json.Unmarshal(attributeSchema, &top) != nil {
		return ""
	}
	var v string
	_ = json.Unmarshal(top[keyword], &v)
	return v
}

// checkRelationshipKeyword checks a top-level keyword whose value is a
// relationship type name.
func checkRelationshipKeyword(id, keyword string, v any) []string {
	s, ok := v.(string)
	if !ok || !NamePattern.MatchString(s) {
		return []string{fmt.Sprintf("%s: %s must be a relationship type name (%s)", id, keyword, NamePattern)}
	}
	return nil
}
