// SPDX-License-Identifier: AGPL-3.0-only

package graph

import (
	"cmp"
	"slices"
	"strings"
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
	// Values are the edge's attributes a rule's Match reads, by name.
	Values map[string][]string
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
	Match     *Match // optional
}

// Match narrows a rule's chains: the edge of step Step must name, in its
// attribute Attribute, the CI that step Names leaves from (Names <= Step).
// A pair of CIs whose edges of that step name nobody still counts, as a
// guess.
type Match struct {
	Step      int
	Attribute string
	Names     int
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
	// Known are the names, lower case, that CIs a rule's Match may name are
	// known by.
	Known map[string][]string
}

// Rolled is one pair of CIs the rules (or an observed edge of the target
// type) connect. Path is one chain that implies it, from the first rule
// that found it. Declared says an intended edge of the target type exists
// from From to To, or one of the target's DeclaredBy sources observes it
// (listed in DeclaredBy); Declarable that the target type allows those end
// types, so a missing declaration is drift. Sources are the sources that
// observe an edge of the target type itself (rule RuleObserved).
// Matched are the edge values that named the CI (the rule's Match), empty
// without one. Guessed says every chain found went through an edge that
// should name the CI and names nobody.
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
	Matched    []string
	Guessed    bool
}

// Unmatched is an edge a rule's Match read whose values name none of the
// CIs the rule came through, though the rest of the chain leads somewhere:
// a connection by a process no application on the host lists. From and To
// are in the direction of the step.
type Unmatched struct {
	From, To  string
	Attribute string
	Values    []string
}

// RollupResult is everything Rollup finds for one target.
type RollupResult struct {
	Rolled []Rolled
	// Unseen are the target's declared edges between end types some rule
	// covers that no rule (and no observed edge) confirms: stale
	// documentation, or traffic no collector sees.
	Unseen []TypedEdge
	// Unmatched are sorted by From, then To.
	Unmatched []Unmatched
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
	note := func(from, to, rule string, path []Hop, matched []string, guessed bool) {
		k := pairKey{from, to}
		r, ok := found[k]
		switch {
		case !ok:
			r = &Rolled{From: from, To: to, FromType: ciType[from], ToType: ciType[to], Path: path, Matched: matched, Guessed: guessed}
			found[k] = r
			order = append(order, k)
		case r.Guessed && !guessed: // better evidence
			r.Path, r.Matched, r.Guessed = path, matched, false
		}
		if !slices.Contains(r.Rules, rule) {
			r.Rules = append(r.Rules, rule)
		}
	}
	type valueKey struct{ typ, from, to, attribute string }
	values := map[valueKey][]string{}
	for _, e := range edges {
		for a, vs := range e.Values {
			k := valueKey{e.Type, e.From, e.To, a}
			for _, v := range vs {
				if !slices.Contains(values[k], v) {
					values[k] = append(values[k], v)
				}
			}
		}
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
	// named returns what the edges of a step between two CIs say in an
	// attribute, over the step's alternatives, and the first alternative
	// that says anything.
	named := func(step []Link, from, to, attribute string) (vs []string, by Link) {
		for _, l := range step {
			k := valueKey{l.Type, from, to, attribute}
			if l.Inverse {
				k.from, k.to = to, from
			}
			if len(vs) == 0 && len(values[k]) > 0 {
				by = l
			}
			for _, v := range values[k] {
				if !slices.Contains(vs, v) {
					vs = append(vs, v)
				}
			}
		}
		slices.Sort(vs)
		return vs, by
	}
	// leads says whether steps go from a CI to one of the given types.
	leads := func(id string, steps [][]Link, types []string) bool {
		at := map[string]bool{id: true}
		for _, step := range steps {
			next := map[string]bool{}
			for a := range at {
				for _, l := range step {
					for _, n := range neighbours(l, a) {
						next[n] = true
					}
				}
			}
			at = next
		}
		for a := range at {
			if typeIn(ciType[a], types) {
				return true
			}
		}
		return false
	}
	claimed := map[pairKey]bool{} // edges whose values named a CI
	unclaimed := map[pairKey]Unmatched{}

	for _, e := range edges {
		if e.Type == t.Name && e.Kind == "observed" && e.From != e.To {
			note(e.From, e.To, RuleObserved, []Hop{{From: e.From, Relationship: t.Name, To: e.To}}, nil, false)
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
			names     string // the CI the rule's Match is about, until it is checked
			matched   []string
			guessed   bool
		}
		// Chains are kept apart by the CI a later edge must name: two
		// applications of one service on one host.
		type stateKey struct{ start, at, names string }
		frontier := make([]state, len(starts))
		for i, id := range starts {
			frontier[i] = state{start: id, at: id}
		}
		for i, step := range rule.Steps {
			var next []state
			reached := map[stateKey]int{}
			for _, s := range frontier {
				if rule.Match != nil && i == rule.Match.Names {
					s.names = s.at
				}
				for _, l := range step {
					for _, n := range neighbours(l, s.at) {
						to, by := state{start: s.start, at: n, names: s.names, matched: s.matched, guessed: s.guessed}, l
						if rule.Match != nil && i == rule.Match.Step {
							to.names = ""
							edge := pairKey{s.at, n}
							vs, from := named(step, s.at, n, rule.Match.Attribute)
							if len(vs) == 0 {
								to.guessed = true
							} else {
								to.matched, by = intersect(vs, t.Known[s.names]), from
								if len(to.matched) == 0 {
									if _, ok := unclaimed[edge]; !ok && leads(n, rule.Steps[i+1:], rule.ToTypes) {
										unclaimed[edge] = Unmatched{From: s.at, To: n, Attribute: rule.Match.Attribute, Values: vs}
									}
									continue
								}
								claimed[edge] = true
							}
						}
						k := stateKey{to.start, to.at, to.names}
						j, ok := reached[k]
						if ok && (!next[j].guessed || to.guessed) {
							continue
						}
						to.path = append(slices.Clip(s.path), Hop{From: s.at, Relationship: by.Name, To: n})
						if ok {
							next[j] = to
							continue
						}
						reached[k] = len(next)
						next = append(next, to)
					}
				}
			}
			frontier = next
		}
		for _, s := range frontier {
			if s.start != s.at && typeIn(ciType[s.at], rule.ToTypes) {
				note(s.start, s.at, rule.Name, s.path, s.matched, s.guessed)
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
	for k, u := range unclaimed {
		if !claimed[k] {
			out.Unmatched = append(out.Unmatched, u)
		}
	}
	slices.SortFunc(out.Unmatched, func(a, b Unmatched) int { return cmp.Or(cmp.Compare(a.From, b.From), cmp.Compare(a.To, b.To)) })
	return out
}

// intersect returns the values that are, in lower case, one of known.
func intersect(values, known []string) []string {
	var out []string
	for _, v := range values {
		if slices.Contains(known, strings.ToLower(v)) {
			out = append(out, v)
		}
	}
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
