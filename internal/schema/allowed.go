// SPDX-License-Identifier: AGPL-3.0-only

package schema

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Allowed describes which scalar values a type's attribute may hold, for
// checking a config context's scope value against the schema.
type Allowed struct {
	// Declared is true if the type declares the attribute, or accepts
	// undeclared attributes (additionalProperties), so it may hold it.
	Declared bool
	// Values lists the allowed values as text (numbers and booleans as their
	// JSON text, as scope values are compared) when the attribute is limited
	// to an enum or const, itself or per item for an array. Nil means any
	// value.
	Values []string
}

// AllowedValues reads which values key may take under a type's attribute
// schema. Local $refs ("#/$defs/...") are followed.
func AllowedValues(raw json.RawMessage, key string) Allowed {
	var root map[string]any
	if json.Unmarshal(raw, &root) != nil {
		return Allowed{}
	}
	props, _ := root["properties"].(map[string]any)
	prop, ok := props[key].(map[string]any)
	if !ok {
		ap := root["additionalProperties"]
		return Allowed{Declared: ap == true || isObject(ap)}
	}
	prop = deref(root, prop, 0)
	if prop["type"] == "array" {
		if items, ok := prop["items"].(map[string]any); ok {
			prop = deref(root, items, 0)
		}
	}
	var vals []any
	if e, ok := prop["enum"].([]any); ok {
		vals = e
	} else if c, ok := prop["const"]; ok {
		vals = []any{c}
	} else {
		return Allowed{Declared: true}
	}
	out := Allowed{Declared: true, Values: []string{}}
	for _, v := range vals {
		switch x := v.(type) {
		case string:
			out.Values = append(out.Values, x)
		case float64, bool:
			out.Values = append(out.Values, fmt.Sprint(x))
		}
	}
	return out
}

func isObject(v any) bool { _, ok := v.(map[string]any); return ok }

// deref follows a local $ref, keeping the referring object's own keywords.
func deref(root, node map[string]any, depth int) map[string]any {
	ref, ok := node["$ref"].(string)
	if !ok || !strings.HasPrefix(ref, "#/") || depth > 10 {
		return node
	}
	var target any = root
	for _, seg := range strings.Split(ref[2:], "/") {
		m, ok := target.(map[string]any)
		if !ok {
			return node
		}
		target = m[strings.NewReplacer("~1", "/", "~0", "~").Replace(seg)]
	}
	t, ok := target.(map[string]any)
	if !ok {
		return node
	}
	out := map[string]any{}
	for k, v := range deref(root, t, depth+1) {
		out[k] = v
	}
	for k, v := range node {
		if k != "$ref" {
			out[k] = v
		}
	}
	return out
}
