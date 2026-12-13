// SPDX-License-Identifier: AGPL-3.0-only

package schema

import (
	"encoding/json"
	"fmt"
)

// KeywordNameKeys, set at the top level of a type's attribute schema to a
// list of keys, says what an ingest edge's name (to: {type, name}) is
// compared with: the pseudo-key "name" is the CI's name, any
// other is a property whose stored value (either kind, any source) equals
// the name or, as a list, contains it, ignoring case. Without the keyword
// only the CI's name counts. The application type sets [name, processes],
// so a port the agent sees held by "sqlservr" is exposed_by an
// application named for its purpose that lists that process.
const KeywordNameKeys = "x-ngcdb-name-keys"

// NameKeys returns the keys a schema names with x-ngcdb-name-keys, or
// ["name"] if it sets none.
func NameKeys(attributeSchema json.RawMessage) []string {
	var top map[string]json.RawMessage
	_ = json.Unmarshal(attributeSchema, &top)
	var keys []string
	if json.Unmarshal(top[KeywordNameKeys], &keys) != nil || len(keys) == 0 {
		return []string{"name"}
	}
	return keys
}

// checkNameKeys checks x-ngcdb-name-keys: a non-empty list of distinct
// keys, each "name" or a property of the type.
func checkNameKeys(id string, v any, c *Compiled) []string {
	arr, ok := v.([]any)
	if !ok || len(arr) == 0 {
		return []string{fmt.Sprintf("%s: %s must be a non-empty array of keys", id, KeywordNameKeys)}
	}
	var errs []string
	seen := map[string]bool{}
	for _, e := range arr {
		s, _ := e.(string)
		switch {
		case seen[s]:
			errs = append(errs, fmt.Sprintf("%s: %s lists %q twice", id, KeywordNameKeys, s))
		case s == "name":
		case !c.Has(s):
			errs = append(errs, fmt.Sprintf("%s: %s: %q is neither name nor a property", id, KeywordNameKeys, s))
		}
		seen[s] = true
	}
	return errs
}
