// SPDX-License-Identifier: AGPL-3.0-only

package graph

import (
	"cmp"
	"slices"
)

// Roll-ups: a relationship type's roll-up rules name
// chains of edges that imply the relationship between the chain's two
// ends. "host connects_to endpoint, endpoint listens_on host" implies the
// first host depends_on the second. Comparing what the rules find with the
// relationship's declared (intended) edges is edge drift: dependencies seen
// but never declared, and declared ones never seen. Like impact, the rules
// are data: nothing here knows a CI type or relationship type.

// RuleObserved is the rule name given to an observed edge of the target
// relationship type itself: a collector that reports the relationship
// directly needs no roll-up rule.
const RuleObserved = "observed"

// TypedEdge is one relationship row as roll-ups read it: with the types of
// both ends and its kind (intended or observed).
type TypedEdge struct {
	Type             string
	From, To         string // CI IDs
	FromType, ToType string // CI types
	Kind             string
	Source           string // the source that wrote it (optional)
}

// Link is one way to take a step of a roll-up path: across an edge of
// Type from → to, or to → from when Inverse. Name is how the step reads
// in the direction of travel (the type name, or its inverse name).
type Link struct {
	Type    string
	Inverse bool
	Name    string
}

// Rule is a resolved roll-up rule: each step is one or more Links, and the
// chain's first and last CIs must have one of FromTypes and ToTypes (any
// type when empty).
type Rule struct {
	Name      string
	FromTypes []string
	ToTypes   []string
	Steps     [][]Link
}

// Target is the relationship type the rules roll up to.
type Target struct {
	Name      string
	FromTypes []string // the CI types it may be declared between
	ToTypes   []string
	Rules     []Rule
	// DeclaredBy are sources whose observed edges of the target type count
	// as declared: they read it from configuration, not from traffic.
	DeclaredBy []string
}

// Rolled is one pair of CIs the rules (or an observed edge of the target
// type) connect. Path is one chain that implies it, from the first rule
// that found it. Declared says an intended edge of the target type exists
// from From to To, or one of the target's DeclaredBy sources observes it
// (listed in DeclaredBy); Declarable that the target type allows those end
// types, so a missing declaration is drift. Sources are the sources that
// observe an edge of the target type itself (rule RuleObserved).
type Rolled struct {
	From, To   string
	FromType   string
	ToType     string
	Rules      []string
	Path       []Hop
	Sources    []string
	Declared   bool
	DeclaredBy []string
	Declarable bool
}

// RollupResult is everything Rollup finds for one target.
type RollupResult struct {
	Rolled []Rolled
	// Unseen are the target's declared edges between end types some rule
	// covers that no rule (and no observed edge) confirms: stale
	// documentation, or traffic no collector sees.
	Unseen []TypedEdge
}

type pairKey struct{ from, to string }

// Rollup applies the target's rules to edges, which must hold every edge of
// the types the rules step across and of the target type itself, and no
// edge touching a retired CI. Results are sorted by From, then To.
func Rollup(edges []TypedEdge, t Target) RollupResult {
	ciType := map[string]string{}
	fwd := map[string]map[string][]string{} // type → from → tos
	rev := map[string]map[string][]string{} // type → to → froms
	add := func(m map[string]map[string][]string, typ, a, b string) {
		if m[typ] == nil {
			m[typ] = map[string][]string{}
		}
		if !slices.Contains(m[typ][a], b) {
			m[typ][a] = append(m[typ][a], b)
		}
	}
	declared := map[pairKey]TypedEdge{}
	found := map[pairKey]*Rolled{}
	var order []pairKey
	note := func(from, to, rule string, path []Hop) {
		k := pairKey{from, to}
		r, ok := found[k]
		if !ok {
			r = &Rolled{From: from, To: to, FromType: ciType[from], ToType: ciType[to], Path: path}
			found[k] = r
			order = append(order, k)
		}
		if !slices.Contains(r.Rules, rule) {
			r.Rules = append(r.Rules, rule)
		}
	}
	for _, e := range edges {
		ciType[e.From], ciType[e.To] = e.FromType, e.ToType
		add(fwd, e.Type, e.From, e.To)
		add(rev, e.Type, e.To, e.From)
		if e.Type == t.Name && e.From != e.To {
			if e.Kind == "intended" {
				declared[pairKey{e.From, e.To}] = e
			}
		}
	}
	for _, m := range []map[string]map[string][]string{fwd, rev} {
		for _, byCI := range m {
			for _, ids := range byCI {
				slices.Sort(ids)
			}
		}
	}
	neighbours := func(l Link, id string) []string {
		if l.Inverse {
			return rev[l.Type][id]
		}
		return fwd[l.Type][id]
	}

	for _, e := range edges {
		if e.Type == t.Name && e.Kind == "observed" && e.From != e.To {
			note(e.From, e.To, RuleObserved, []Hop{{From: e.From, Relationship: t.Name, To: e.To}})
			if r := found[pairKey{e.From, e.To}]; e.Source != "" && !slices.Contains(r.Sources, e.Source) {
				r.Sources = append(r.Sources, e.Source)
			}
		}
	}
	for _, rule := range t.Rules {
		if len(rule.Steps) == 0 {
			continue
		}
		// Every CI the first step can leave from starts a chain.
		var starts []string
		seen := map[string]bool{}
		for _, l := range rule.Steps[0] {
			m := fwd
			if l.Inverse {
				m = rev
			}
			for id := range m[l.Type] {
				if !seen[id] && typeIn(ciType[id], rule.FromTypes) {
					seen[id] = true
					starts = append(starts, id)
				}
			}
		}
		slices.Sort(starts)
		type state struct {
			start, at string
			path      []Hop
		}
		frontier := make([]state, len(starts))
		for i, id := range starts {
			frontier[i] = state{start: id, at: id}
		}
		for _, step := range rule.Steps {
			var next []state
			reached := map[pairKey]bool{}
			for _, s := range frontier {
				for _, l := range step {
					for _, n := range neighbours(l, s.at) {
						k := pairKey{s.start, n}
						if reached[k] {
							continue
						}
						reached[k] = true
						p := append(slices.Clip(s.path), Hop{From: s.at, Relationship: l.Name, To: n})
						next = append(next, state{start: s.start, at: n, path: p})
					}
				}
			}
			frontier = next
		}
		for _, s := range frontier {
			if s.start != s.at && typeIn(ciType[s.at], rule.ToTypes) {
				note(s.start, s.at, rule.Name, s.path)
			}
		}
	}

	var out RollupResult
	for _, k := range order {
		r := found[k]
		slices.Sort(r.Sources)
		for _, s := range r.Sources {
			if slices.Contains(t.DeclaredBy, s) {
				r.DeclaredBy = append(r.DeclaredBy, s)
			}
		}
		_, r.Declared = declared[k]
		r.Declared = r.Declared || len(r.DeclaredBy) > 0
		r.Declarable = typeIn(r.FromType, nonEmpty(t.FromTypes)) && typeIn(r.ToType, nonEmpty(t.ToTypes))
		out.Rolled = append(out.Rolled, *r)
	}
	slices.SortFunc(out.Rolled, func(a, b Rolled) int { return cmp.Or(cmp.Compare(a.From, b.From), cmp.Compare(a.To, b.To)) })
	for k, e := range declared {
		if found[k] != nil {
			continue
		}
		if slices.ContainsFunc(t.Rules, func(r Rule) bool {
			return typeIn(e.FromType, r.FromTypes) && typeIn(e.ToType, r.ToTypes)
		}) {
			out.Unseen = append(out.Unseen, e)
		}
	}
	slices.SortFunc(out.Unseen, func(a, b TypedEdge) int { return cmp.Or(cmp.Compare(a.From, b.From), cmp.Compare(a.To, b.To)) })
	return out
}

// typeIn reports whether typ is in types, or types is empty (any type).
func typeIn(typ string, types []string) bool {
	return len(types) == 0 || slices.Contains(types, typ)
}

// nonEmpty turns an empty list (which typeIn reads as "any") into one
// that matches nothing: a relationship type with no end types allows none.
func nonEmpty(types []string) []string {
	if len(types) == 0 {
		return []string{""}
	}
	return types
}
