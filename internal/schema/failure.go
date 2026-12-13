// SPDX-License-Identifier: AGPL-3.0-only

package schema

import (
	"encoding/json"
	"fmt"
	"slices"
)

// KeywordFailure, set at the top level of a type's attribute schema to
// {"of": R, "on": S} (two relationship types from this type), says what a
// failure of a CI of this type also is: a failure of the CI it
// has relationship R to, as it runs on the CI it has S to. The endpoint
// type sets of: exposed_by, on: listens_on, so a closed port counts as its
// application being down on that one host (a member of the application's
// group), without taking the host down.
const KeywordFailure = "x-ngcdb-failure"

// checkFailure checks x-ngcdb-failure: an object of exactly of and on,
// each a relationship type name.
func checkFailure(id string, v any) []string {
	m, ok := v.(map[string]any)
	if !ok || len(m) != 2 || !slices.Equal(sortedKeys(m), []string{"of", "on"}) {
		return []string{fmt.Sprintf(`%s: %s must be {"of": …, "on": …}, two relationship type names`, id, KeywordFailure)}
	}
	var errs []string
	for _, k := range []string{"of", "on"} {
		errs = append(errs, checkRelationshipKeyword(id, KeywordFailure+" "+k, m[k])...)
	}
	return errs
}

// FailureRule returns the relationship types a schema names with
// x-ngcdb-failure, or "" if it sets none.
func FailureRule(attributeSchema json.RawMessage) (of, on string) {
	var top struct {
		Failure struct {
			Of string `json:"of"`
			On string `json:"on"`
		} `json:"x-ngcdb-failure"`
	}
	if json.Unmarshal(attributeSchema, &top) != nil {
		return "", ""
	}
	return top.Failure.Of, top.Failure.On
}
