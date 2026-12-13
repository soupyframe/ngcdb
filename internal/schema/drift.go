// SPDX-License-Identifier: AGPL-3.0-only

package schema

import (
	"encoding/json"
	"reflect"
	"slices"

	"github.com/soupyframe/ngcdb/internal/pkgver"
)

// Drift is one intended attribute whose observed counterpart differs.
type Drift struct {
	Key         string          `json:"key"`
	ObservedKey string          `json:"observed_key"`
	Intended    json.RawMessage `json:"intended"`
	Observed    json.RawMessage `json:"observed"`
}

// Drift compares the effective intended and observed values of one CI
// (drift is intended ≠ observed). A key with no observed value is
// not drift: it simply hasn't been discovered yet. Keys not in the schema
// (allowed via additionalProperties) are compared exactly, key to same key.
func (c *Compiled) Drift(intended, observed map[string]json.RawMessage) []Drift {
	var out []Drift
	for _, key := range sortedKeys(intended) {
		obsKey, set, covers, version := key, false, false, false
		if p := c.props[key]; p != nil {
			if p.ObservedAs != "" {
				obsKey = p.ObservedAs
			}
			set, covers, version = p.CompareSet, p.CompareCovers, p.CompareVersion
		}
		obs, ok := observed[obsKey]
		if !ok {
			continue
		}
		same := false
		switch {
		case covers:
			same = jsonCovers(intended[key], obs)
		case version:
			same = versionEqual(intended[key], obs)
		default:
			same = jsonEqual(intended[key], obs, set)
		}
		if !same {
			out = append(out, Drift{Key: key, ObservedKey: obsKey, Intended: intended[key], Observed: obs})
		}
	}
	return out
}

// jsonEqual compares two JSON values semantically. With asSet, two arrays are
// equal when they hold the same distinct elements in any order.
func jsonEqual(a, b json.RawMessage, asSet bool) bool {
	var va, vb any
	if json.Unmarshal(a, &va) != nil || json.Unmarshal(b, &vb) != nil {
		return string(a) == string(b)
	}
	if asSet {
		aa, okA := va.([]any)
		ab, okB := vb.([]any)
		if okA && okB {
			return slices.Equal(elementSet(aa), elementSet(ab))
		}
	}
	return reflect.DeepEqual(va, vb)
}

// versionEqual compares two JSON strings as package versions ("7.10" and
// "7.010" are the same version); other values must be equal.
func versionEqual(a, b json.RawMessage) bool {
	var sa, sb string
	if json.Unmarshal(a, &sa) != nil || json.Unmarshal(b, &sb) != nil {
		return jsonEqual(a, b, false)
	}
	return pkgver.Compare(sa, sb) == 0
}

// jsonCovers reports whether intended holds every element of observed, when
// both are arrays; other values must be equal.
func jsonCovers(intended, observed json.RawMessage) bool {
	var vi, vo any
	if json.Unmarshal(intended, &vi) != nil || json.Unmarshal(observed, &vo) != nil {
		return string(intended) == string(observed)
	}
	ai, okI := vi.([]any)
	ao, okO := vo.([]any)
	if !okI || !okO {
		return reflect.DeepEqual(vi, vo)
	}
	have := elementSet(ai)
	for _, e := range elementSet(ao) {
		if _, found := slices.BinarySearch(have, e); !found {
			return false
		}
	}
	return true
}

func elementSet(arr []any) []string {
	set := make([]string, 0, len(arr))
	for _, e := range arr {
		b, _ := json.Marshal(e)
		set = append(set, string(b))
	}
	slices.Sort(set)
	return slices.Compact(set)
}

// JSONEqual reports whether two raw JSON values are semantically equal.
func JSONEqual(a, b json.RawMessage) bool { return jsonEqual(a, b, false) }
