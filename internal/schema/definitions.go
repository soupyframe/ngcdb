// SPDX-License-Identifier: AGPL-3.0-only

package schema

import (
	"fmt"
	"slices"
	"sort"
	"strings"
)

// Shared definitions
//
// A schema pack may hold documents of kind "definitions": named JSON Schema
// fragments that several types use, so a value list such as the allowed
// roles is written once:
//
//	kind: definitions
//	definitions:
//	  role:
//	    type: string
//	    enum: [web, db, hypervisor]
//
// A property (or any schema object inside a type's attribute_schema, such as
// an array's items) refers to one with x-ngcdb-use:
//
//	role:
//	  x-ngcdb-use: role
//	  description: What the server is for.
//
// Loading the pack replaces the reference with a copy of the definition, with
// the referring object's own keywords laid over it (so a type can add a
// description, or narrow the definition with keywords of its own). The
// resolved schema is what ngcdbctl sends, so types stay self-contained on
// the server and the server never sees x-ngcdb-use (it rejects it: see
// Compile). A definition may use other definitions; cycles are an error.

// KeywordUse refers to a shared definition from a schema pack.
const KeywordUse = "x-ngcdb-use"

// resolveUses returns node with every x-ngcdb-use replaced by its
// definition. stack holds the definitions being resolved, for cycle checks.
func resolveUses(node any, defs map[string]any, stack []string) (any, error) {
	switch n := node.(type) {
	case map[string]any:
		out := map[string]any{}
		if v, ok := n[KeywordUse]; ok {
			name, _ := v.(string)
			def, found := defs[name]
			switch {
			case name == "":
				return nil, fmt.Errorf("%s must be the name of a definition", KeywordUse)
			case !found:
				return nil, fmt.Errorf("%s: no definition named %q (known: %s)", KeywordUse, name, knownNames(defs))
			case slices.Contains(stack, name):
				return nil, fmt.Errorf("%s: definitions refer to each other in a cycle: %s", KeywordUse, strings.Join(append(stack, name), " → "))
			}
			resolved, err := resolveUses(def, defs, append(slices.Clone(stack), name))
			if err != nil {
				return nil, err
			}
			base, ok := resolved.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("%s: definition %q must be a schema object", KeywordUse, name)
			}
			for k, v := range base {
				out[k] = v
			}
		}
		for k, v := range n {
			if k == KeywordUse {
				continue
			}
			r, err := resolveUses(v, defs, stack)
			if err != nil {
				return nil, err
			}
			out[k] = r
		}
		return out, nil
	case []any:
		out := make([]any, len(n))
		for i, v := range n {
			r, err := resolveUses(v, defs, stack)
			if err != nil {
				return nil, err
			}
			out[i] = r
		}
		return out, nil
	default:
		return node, nil
	}
}

func knownNames(defs map[string]any) string {
	if len(defs) == 0 {
		return "none; add a document of kind definitions"
	}
	names := make([]string, 0, len(defs))
	for k := range defs {
		names = append(names, k)
	}
	sort.Strings(names)
	return strings.Join(names, ", ")
}

// findUse reports whether node contains x-ngcdb-use anywhere.
func findUse(node any) bool {
	switch n := node.(type) {
	case map[string]any:
		if _, ok := n[KeywordUse]; ok {
			return true
		}
		for _, v := range n {
			if findUse(v) {
				return true
			}
		}
	case []any:
		for _, v := range n {
			if findUse(v) {
				return true
			}
		}
	}
	return false
}
