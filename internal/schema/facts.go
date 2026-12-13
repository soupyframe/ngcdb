// SPDX-License-Identifier: AGPL-3.0-only

package schema

import "fmt"

// KeywordFacts, set at the top level of a type's attribute schema to a list
// of keys, chooses the tiles under a CI's name on its page in the UI, in
// order: a property (its effective value) or one of
// the pseudo-keys in FactPseudoKeys. Without it the UI shows environment,
// placement and observed. The server only checks it.
const KeywordFacts = "x-ngcdb-facts"

// FactPseudoKeys are the facts that are not properties: the CI's owner,
// what it is placed on (its observed links of *_to_one relationship
// types) and when a collector last reported it.
var FactPseudoKeys = []string{"owner", "placement", "observed"}

// maxFacts is how many tiles fit on one line at 1366 px.
const maxFacts = 6

// checkFacts checks x-ngcdb-facts: 1 to 6 distinct keys, each a pseudo-key
// or a property of the type.
func checkFacts(id string, v any, c *Compiled) []string {
	arr, ok := v.([]any)
	if !ok || len(arr) == 0 || len(arr) > maxFacts {
		return []string{fmt.Sprintf("%s: %s must be an array of 1 to %d keys", id, KeywordFacts, maxFacts)}
	}
	pseudo := map[string]bool{}
	for _, k := range FactPseudoKeys {
		pseudo[k] = true
	}
	var errs []string
	seen := map[string]bool{}
	for _, e := range arr {
		s, isStr := e.(string)
		switch {
		case !isStr:
			errs = append(errs, fmt.Sprintf("%s: %s: %v is not a key", id, KeywordFacts, e))
		case seen[s]:
			errs = append(errs, fmt.Sprintf("%s: %s lists %q twice", id, KeywordFacts, s))
		case pseudo[s]:
		case !c.Has(s):
			errs = append(errs, fmt.Sprintf("%s: %s: %q is neither a property nor one of owner, placement, observed", id, KeywordFacts, s))
		}
		seen[s] = true
	}
	return errs
}
