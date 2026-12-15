// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/soupyframe/ngcdb/internal/graph"
	"github.com/soupyframe/ngcdb/internal/schema"
)

// RollupQuery selects roll-ups. Empty fields select all.
type RollupQuery struct {
	Relationship string // a relationship type with roll-up rules
	Rule         string // one rule's results, or graph.RuleObserved
	CI           string // only pairs with this CI at either end
}

// RolledDependency is a pair of CIs that a roll-up rule (or an observed
// edge of the relationship type itself) connects, with one chain of edges
// that implies it. Declared: an intended edge says so too, or a source the
// relationship type's declared_by lists observes it (DeclaredBy).
// Declarable: the relationship type allows these end types, so an
// undeclared one is drift. Sources observe an edge of the type itself
// (rule "observed").
// Matched are the values that name the CI the rule's match is about (the
// application's process, as the connection reports it); Guessed says
// nothing reported named any, so the rule took every candidate.
// Key names the pair in the dismissal queue QueueDependency.
type RolledDependency struct {
	Key        string    `json:"key"`
	From       GraphCI   `json:"from"`
	To         GraphCI   `json:"to"`
	Rules      []string  `json:"rules"`
	Sources    []string  `json:"sources,omitempty"`
	Declared   bool      `json:"declared"`
	DeclaredBy []string  `json:"declared_by,omitempty"`
	Declarable bool      `json:"declarable"`
	Matched    []string  `json:"matched,omitempty"`
	Guessed    bool      `json:"guessed,omitempty"`
	Path       []PathHop `json:"path"`
}

// UnmatchedEdge is an observed edge whose Attribute values name no CI a
// roll-up rule could attribute it to: a connection made by a process that
// no application on the host is named like or lists.
type UnmatchedEdge struct {
	From      GraphCI  `json:"from"`
	To        GraphCI  `json:"to"`
	Attribute string   `json:"attribute"`
	Values    []string `json:"values"`
}

// DismissedDependency is an undeclared pair a person said is not a
// dependency to declare (QueueDependency), with that dismissal.
type DismissedDependency struct {
	RolledDependency
	Dismissal Dismissal `json:"dismissal"`
}

// DeclaredDependency is an intended edge that no roll-up confirms.
type DeclaredDependency struct {
	From GraphCI `json:"from"`
	To   GraphCI `json:"to"`
}

// RollupSet is what one relationship type's roll-up rules find. Rollups
// lists every pair; Undeclared (declarable, not declared: shadow
// dependencies) and Unseen (declared between end types a rule covers, never
// seen: stale documentation, or traffic no collector reports) are the edge
// drift. An undeclared pair a person dismissed is in Dismissed instead.
// Unmatched edges imply nothing until a CI claims them; not drift.
// Warnings name rule steps that match no relationship type.
type RollupSet struct {
	Relationship string                `json:"relationship"`
	Rollups      []RolledDependency    `json:"rollups"`
	Undeclared   []RolledDependency    `json:"undeclared"`
	Dismissed    []DismissedDependency `json:"dismissed"`
	Unseen       []DeclaredDependency  `json:"unseen"`
	Unmatched    []UnmatchedEdge       `json:"unmatched"`
	Warnings     []string              `json:"warnings"`
}

// Rollups applies the roll-up rules of every relationship type that has
// some (or of q.Relationship) to the current edges, in one read-only
// snapshot. Edges touching retired CIs are left out. An unknown
// relationship type or CI is ErrNotFound; an unknown rule a 422.
func (s *Store) Rollups(ctx context.Context, q RollupQuery) ([]RollupSet, error) {
	var out []RollupSet
	err := s.readSnapshot(ctx, func(tx *Store) error {
		types, err := tx.ListRelationshipTypes(ctx)
		if err != nil {
			return err
		}
		links := map[string]graph.Link{}
		for _, t := range types {
			links[t.InverseName] = graph.Link{Type: t.Name, Inverse: true, Name: t.InverseName}
		}
		for _, t := range types { // a type's own name wins over another's inverse name
			links[t.Name] = graph.Link{Type: t.Name, Name: t.Name}
		}
		var targets []schema.RelationshipType
		for _, t := range types {
			if (q.Relationship == "" && len(t.Rollups) > 0) || t.Name == q.Relationship {
				targets = append(targets, t)
			}
		}
		if q.Relationship != "" && len(targets) == 0 {
			return fmt.Errorf("relationship_type %s: %w", q.Relationship, ErrNotFound)
		}
		if q.Rule != "" && q.Rule != graph.RuleObserved && !slices.ContainsFunc(targets, func(t schema.RelationshipType) bool {
			return slices.ContainsFunc(t.Rollups, func(r schema.Rollup) bool { return r.Name == q.Rule })
		}) {
			return schema.Problems{fmt.Sprintf("rule %q: no roll-up rule has that name (or use %q)", q.Rule, graph.RuleObserved)}
		}
		if q.CI != "" {
			cis, err := tx.graphCIs(ctx, []string{q.CI})
			if err != nil {
				return err
			}
			if _, ok := cis[q.CI]; !ok {
				return fmt.Errorf("ci %s: %w", q.CI, ErrNotFound)
			}
		}

		out = make([]RollupSet, 0, len(targets))
		var computed []graph.RollupResult
		ids := map[string]bool{}
		for _, t := range targets {
			set := RollupSet{Relationship: t.Name, Rollups: []RolledDependency{}, Undeclared: []RolledDependency{},
				Dismissed: []DismissedDependency{}, Unseen: []DeclaredDependency{}, Unmatched: []UnmatchedEdge{}, Warnings: []string{}}
			target := graph.Target{Name: t.Name, FromTypes: t.FromTypes, ToTypes: t.ToTypes, DeclaredBy: t.DeclaredBy}
			need := []string{t.Name}
			var read []string       // edge attributes the rules' matches read
			var starts []graph.Link // edges leaving the CIs those must name
			for _, r := range t.Rollups {
				rule := graph.Rule{Name: r.Name, FromTypes: r.FromTypes, ToTypes: r.ToTypes}
				for i, step := range r.Steps() {
					var alts []graph.Link
					for _, n := range step {
						l, ok := links[n]
						if !ok {
							set.Warnings = append(set.Warnings, fmt.Sprintf("rule %s: path[%d]: no relationship type or inverse name %q", r.Name, i, n))
							continue
						}
						alts = append(alts, l)
						need = append(need, l.Type)
					}
					rule.Steps = append(rule.Steps, alts)
				}
				if m := r.Match; m != nil {
					rule.Match = &graph.Match{Step: slices.Index(r.Path, m.Step), Attribute: m.Attribute, Names: slices.Index(r.Path, m.Names)}
					read = append(read, m.Attribute)
					starts = append(starts, rule.Steps[rule.Match.Names]...)
				}
				target.Rules = append(target.Rules, rule)
			}
			edges, err := tx.typedEdges(ctx, need, read)
			if err != nil {
				return err
			}
			if target.Known, err = tx.knownNames(ctx, edges, starts); err != nil {
				return err
			}
			res := graph.Rollup(edges, target)
			res.Rolled = slices.DeleteFunc(res.Rolled, func(r graph.Rolled) bool {
				return (q.CI != "" && r.From != q.CI && r.To != q.CI) || (q.Rule != "" && !slices.Contains(r.Rules, q.Rule))
			})
			res.Unseen = slices.DeleteFunc(res.Unseen, func(e graph.TypedEdge) bool {
				return q.CI != "" && e.From != q.CI && e.To != q.CI
			})
			res.Unmatched = slices.DeleteFunc(res.Unmatched, func(u graph.Unmatched) bool {
				return q.CI != "" && u.From != q.CI && u.To != q.CI
			})
			for _, u := range res.Unmatched {
				ids[u.From], ids[u.To] = true, true
			}
			for _, r := range res.Rolled {
				for _, h := range r.Path {
					ids[h.From], ids[h.To] = true, true
				}
			}
			for _, e := range res.Unseen {
				ids[e.From], ids[e.To] = true, true
			}
			out = append(out, set)
			computed = append(computed, res)
		}

		list := make([]string, 0, len(ids))
		for id := range ids {
			list = append(list, id)
		}
		cis, err := tx.graphCIs(ctx, list)
		if err != nil {
			return err
		}
		ds, err := tx.ListDismissals(ctx, QueueDependency)
		if err != nil {
			return err
		}
		dismissed := make(map[string]Dismissal, len(ds))
		for _, d := range ds {
			dismissed[d.Key] = d
		}
		for i, res := range computed {
			set := &out[i]
			for _, r := range res.Rolled {
				d := RolledDependency{Key: DependencyKey(set.Relationship, r.From, r.To), From: cis[r.From], To: cis[r.To], Rules: r.Rules, Sources: r.Sources,
					Declared: r.Declared, DeclaredBy: r.DeclaredBy, Declarable: r.Declarable, Matched: r.Matched, Guessed: r.Guessed, Path: make([]PathHop, len(r.Path))}
				for j, h := range r.Path {
					d.Path[j] = PathHop{From: cis[h.From], Relationship: h.Relationship, To: cis[h.To]}
				}
				set.Rollups = append(set.Rollups, d)
				if r.Declarable && !r.Declared {
					if dis, ok := dismissed[d.Key]; ok {
						set.Dismissed = append(set.Dismissed, DismissedDependency{RolledDependency: d, Dismissal: dis})
					} else {
						set.Undeclared = append(set.Undeclared, d)
					}
				}
			}
			for _, e := range res.Unseen {
				set.Unseen = append(set.Unseen, DeclaredDependency{From: cis[e.From], To: cis[e.To]})
			}
			for _, u := range res.Unmatched {
				set.Unmatched = append(set.Unmatched, UnmatchedEdge{From: cis[u.From], To: cis[u.To], Attribute: u.Attribute, Values: u.Values})
			}
		}
		return nil
	})
	return out, err
}

// typedEdges loads every relationship of the given types between CIs that
// are not retired, one row per kind and source, with the end types and
// what the edges say in the attributes read (a string or a list of them).
func (s *Store) typedEdges(ctx context.Context, types, read []string) ([]graph.TypedEdge, error) {
	rows, err := s.db.Query(ctx,
		`SELECT r.type, r.from_ci::text, r.to_ci::text, a.type, b.type, r.kind, r.source,
		        CASE WHEN r.attributes ?| $2::text[] THEN r.attributes END
		   FROM relationship r
		   JOIN ci a ON a.id = r.from_ci AND a.status <> 'retired'
		   JOIN ci b ON b.id = r.to_ci AND b.status <> 'retired'
		  WHERE r.type = ANY ($1)
		  ORDER BY 1, 2, 3, 6, 7`, types, append([]string{}, read...))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []graph.TypedEdge
	for rows.Next() {
		var e graph.TypedEdge
		var raw []byte
		if err := rows.Scan(&e.Type, &e.From, &e.To, &e.FromType, &e.ToType, &e.Kind, &e.Source, &raw); err != nil {
			return nil, err
		}
		if raw != nil {
			var attrs map[string]json.RawMessage
			if err := json.Unmarshal(raw, &attrs); err != nil {
				return nil, fmt.Errorf("relationship %s %s -> %s: attributes: %w", e.Type, e.From, e.To, err)
			}
			e.Values = map[string][]string{}
			for _, k := range read {
				if vs := stringsIn(attrs[k]); len(vs) > 0 {
					e.Values[k] = vs
				}
			}
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// stringsIn reads a JSON string, or the strings of a list, less empty
// ones; nil for anything else.
func stringsIn(raw json.RawMessage) []string {
	var one string
	if json.Unmarshal(raw, &one) == nil {
		if one == "" {
			return nil
		}
		return []string{one}
	}
	var list []any
	_ = json.Unmarshal(raw, &list)
	var out []string
	for _, v := range list {
		if s, ok := v.(string); ok && s != "" {
			out = append(out, s)
		}
	}
	return out
}

// knownNames returns the names, lower case, of the CIs that edges crossed
// by links leave from: what their types' x-ngcdb-name-keys list (the CI's
// name, stored values of either kind and any source).
func (s *Store) knownNames(ctx context.Context, edges []graph.TypedEdge, links []graph.Link) (map[string][]string, error) {
	out := map[string][]string{}
	for _, e := range edges {
		for _, l := range links {
			if l.Type != e.Type {
				continue
			}
			if l.Inverse {
				out[e.To] = nil
			} else {
				out[e.From] = nil
			}
		}
	}
	if len(out) == 0 {
		return out, nil
	}
	types, err := s.ListCITypes(ctx)
	if err != nil {
		return nil, err
	}
	byName := map[string]bool{}
	var pairType, pairKey []string
	for _, t := range types {
		for _, k := range schema.NameKeys(t.AttributeSchema) {
			if k == schema.IdentityName {
				byName[t.Name] = true
				continue
			}
			pairType, pairKey = append(pairType, t.Name), append(pairKey, k)
		}
	}
	ids := slices.Collect(maps.Keys(out))
	cis, err := s.graphCIs(ctx, ids)
	if err != nil {
		return nil, err
	}
	for id, c := range cis {
		if byName[c.Type] {
			out[id] = append(out[id], strings.ToLower(c.Name))
		}
	}
	rows, err := s.db.Query(ctx,
		`SELECT v.ci_id::text, v.value
		   FROM ci_attribute_value v
		   JOIN ci ON ci.id = v.ci_id
		   JOIN unnest($2::text[], $3::text[]) AS k(t, key) ON k.t = ci.type AND k.key = v.key
		  WHERE v.ci_id = ANY ($1::uuid[])`, ids, pairType, pairKey)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var raw []byte
		if err := rows.Scan(&id, &raw); err != nil {
			return nil, err
		}
		for _, n := range stringsIn(raw) {
			out[id] = append(out[id], strings.ToLower(n))
		}
	}
	return out, rows.Err()
}
