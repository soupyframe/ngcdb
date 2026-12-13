// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/soupyframe/ngcdb/impact"
	"github.com/soupyframe/ngcdb/internal/graph"
	"github.com/soupyframe/ngcdb/internal/schema"
)

// EdgesTouching implements graph.Source: the edges touching any of ids,
// merged over kinds and sources, with their type's impact rule. An edge
// whose type marks an attribute x-ngcdb-impact-mode and that sets it uses
// that mode instead; rows of one edge with different modes (an intended
// full, an observed one without) are separate edges, so the most severe
// counts. Edges to
// or from a retired CI are left out, so traversal never passes through one.
func (s *Store) EdgesTouching(ctx context.Context, ids []string, f graph.Filter) ([]graph.Edge, error) {
	rows, err := s.db.Query(ctx,
		`SELECT DISTINCT r.type, rt.inverse_name, r.from_ci::text, r.to_ci::text, rt.impact_direction,
		        CASE WHEN r.attributes ->> m.key IN ('full', 'degraded', 'redundant', 'none')
		             THEN r.attributes ->> m.key ELSE rt.impact_mode END
		   FROM relationship r
		   JOIN relationship_type rt ON rt.name = r.type
		   LEFT JOIN LATERAL (
		        SELECT p.key FROM jsonb_each(CASE WHEN jsonb_typeof(rt.attribute_schema -> 'properties') = 'object'
		                                          THEN rt.attribute_schema -> 'properties' ELSE '{}' END) AS p
		         WHERE p.value -> 'x-ngcdb-impact-mode' = 'true'::jsonb
		         LIMIT 1) m ON true
		   JOIN ci a ON a.id = r.from_ci AND a.status <> 'retired'
		   JOIN ci b ON b.id = r.to_ci AND b.status <> 'retired'
		  WHERE (r.from_ci = ANY ($1::uuid[]) OR r.to_ci = ANY ($1::uuid[]))
		    AND (cardinality($2::text[]) = 0 OR r.kind = ANY ($2))
		    AND (cardinality($3::text[]) = 0 OR rt.layer = ANY ($3))`,
		ids, nonNil(f.Kinds), nonNil(f.Layers))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []graph.Edge
	for rows.Next() {
		var e graph.Edge
		if err := rows.Scan(&e.Type, &e.InverseName, &e.From, &e.To, &e.Direction, &e.Mode); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// GraphCI is a CI as traversal results show it.
type GraphCI = impact.CI

// ImpactedCI is one CI an impact traversal reached.
type ImpactedCI = impact.Affected

// ImpactSummary counts the impacted CIs, for alert tags and quick reads.
type ImpactSummary = impact.Summary

// ImpactResult is the impact of a failure or change of the start CIs: the
// public impact contract (package impact).
type ImpactResult = impact.Response

// PathHop is one step of a path between CIs.
type PathHop struct {
	From         GraphCI `json:"from"`
	Relationship string  `json:"relationship"`
	To           GraphCI `json:"to"`
}

// GraphQuery holds the options shared by Impact and Path.
type GraphQuery struct {
	Filter graph.Filter
	Depth  int // 0: graph.DefaultMaxDepth
	// IgnoreFailures leaves reported failures out of an impact answer
	// (the failure as if everything else were up).
	IgnoreFailures bool
	// Details keeps the affected CIs of x-ngcdb-detail types (a host's
	// ports) in an impact answer. By default they are left out: they go
	// down with the CI they hang off, so listing them only buries what
	// matters.
	Details bool
}

// FailurePoint is a CI that failed or, with On, a CI that failed only as
// it runs on that one (an application on one of its hosts).
type FailurePoint struct{ CI, On string }

// Impact lists what a failure or change of the start CIs affects, following
// each relationship type's impact rule (graph.Impact), read in one
// consistent snapshot, by depth, then type and name. A start CI that does not exist is ErrNotFound.
func (s *Store) Impact(ctx context.Context, starts []FailurePoint, q GraphQuery) (ImpactResult, error) {
	var out ImpactResult
	err := s.readSnapshot(ctx, func(tx *Store) error {
		var ids []string
		for _, p := range starts {
			ids = append(ids, p.CI)
			if p.On != "" {
				ids = append(ids, p.On)
			}
		}
		cis, err := tx.graphCIs(ctx, ids)
		if err != nil {
			return err
		}
		for _, id := range ids {
			if _, ok := cis[id]; !ok {
				return fmt.Errorf("ci %s: %w", id, ErrNotFound)
			}
		}
		for _, p := range starts {
			if !slices.ContainsFunc(out.Start, func(g GraphCI) bool { return g.ID == p.CI }) {
				out.Start = append(out.Start, cis[p.CI])
			}
		}
		var held []HeldFailure
		if !q.IgnoreFailures {
			if held, err = tx.heldFailures(ctx, ""); err != nil {
				return err
			}
		}
		points := slices.Clone(starts)
		for _, h := range held {
			points = append(points, h.point())
		}
		failures, err := tx.failuresOf(ctx, points, q.Filter)
		if err != nil {
			return err
		}
		failed, assumed := slices.Concat(failures[:len(starts)]...), slices.Concat(failures[len(starts):]...)
		affected, used, err := graph.ImpactAssuming(ctx, tx, failed, assumed, q.Filter, q.Depth)
		if err != nil {
			return err
		}
		if out.Members, err = tx.members(ctx, failed); err != nil {
			return err
		}
		out.Assumed = []impact.Assumed{}
		for i, h := range held {
			if slices.ContainsFunc(failures[len(starts)+i], func(f graph.Failure) bool {
				return slices.ContainsFunc(used, func(u graph.Failure) bool { return u.CI == f.CI && u.On == f.On })
			}) {
				out.Assumed = append(out.Assumed, impact.Assumed{CI: h.CI, On: h.On, Source: h.Source, Ref: h.Ref, ReportedAt: h.ReportedAt})
			}
		}
		ids = make([]string, len(affected))
		for i, a := range affected {
			ids[i] = a.CI
		}
		if cis, err = tx.graphCIs(ctx, ids); err != nil {
			return err
		}
		named, err := tx.typesWithKeyword(ctx, schema.KeywordImpactSummary)
		if err != nil {
			return err
		}
		if !q.Details {
			detail, err := tx.typesWithKeyword(ctx, schema.KeywordDetail)
			if err != nil {
				return err
			}
			affected = leaveOutDetails(affected, func(id string) bool { return detail[cis[id].Type] })
		}
		out.Impacted = make([]ImpactedCI, 0, len(affected))
		out.Summary = ImpactSummary{ByType: map[string]int{}, Owners: []string{}, Named: []impact.Named{}}
		for _, a := range affected {
			c := cis[a.CI]
			out.Impacted = append(out.Impacted, ImpactedCI{CI: c, Impact: a.Impact, Depth: a.Depth, Via: a.Via, Groups: a.Groups, AlreadyDown: a.AlreadyDown})
			if named[c.Type] {
				out.Summary.Named = append(out.Summary.Named, impact.Named{ID: c.ID, Type: c.Type, Name: c.Name, Impact: a.Impact, AlreadyDown: a.AlreadyDown})
			}
			if a.AlreadyDown {
				out.Summary.AlreadyDown++
			}
			out.Summary.Total++
			if a.Impact == graph.ModeFull {
				out.Summary.Full++
			} else {
				out.Summary.Degraded++
			}
			out.Summary.ByType[c.Type]++
			if c.Owner != "" && !slices.Contains(out.Summary.Owners, c.Owner) {
				out.Summary.Owners = append(out.Summary.Owners, c.Owner)
			}
		}
		slices.SortStableFunc(out.Impacted, func(a, b ImpactedCI) int {
			return cmp.Or(cmp.Compare(a.Depth, b.Depth), cmp.Compare(a.CI.Type, b.CI.Type), cmp.Compare(a.CI.Name, b.CI.Name))
		})
		slices.Sort(out.Summary.Owners)
		slices.SortFunc(out.Summary.Named, func(a, b impact.Named) int {
			return cmp.Or(cmp.Compare(a.Type, b.Type), cmp.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID))
		})
		return nil
	})
	return out, err
}

func (h HeldFailure) point() FailurePoint {
	p := FailurePoint{CI: h.CI.ID}
	if h.On != nil {
		p.On = h.On.ID
	}
	return p
}

// failuresOf says what each point failing means to the graph: itself, and
// for a CI whose type sets x-ngcdb-failure {of, on}, also the CIs it has
// the of relationship to, as they run on those it has the on one to. The
// filter limits which of edges are followed, as it does in the traversal.
func (s *Store) failuresOf(ctx context.Context, points []FailurePoint, f graph.Filter) ([][]graph.Failure, error) {
	out := make([][]graph.Failure, len(points))
	var whole, owners []string
	for i, p := range points {
		out[i] = []graph.Failure{{CI: p.CI, On: p.On}}
		if p.On == "" {
			whole = append(whole, p.CI)
		} else {
			owners = append(owners, p.CI)
		}
	}
	rows, err := s.db.Query(ctx,
		`SELECT DISTINCT c.id::text, o.to_ci::text, n.to_ci::text, ot.inverse_name
		   FROM ci c
		   JOIN ci_type t ON t.name = c.type
		   JOIN relationship o ON o.from_ci = c.id AND o.type = t.attribute_schema #>> '{x-ngcdb-failure,of}'
		   JOIN relationship_type ot ON ot.name = o.type
		   JOIN relationship n ON n.from_ci = c.id AND n.type = t.attribute_schema #>> '{x-ngcdb-failure,on}'
		   JOIN ci a ON a.id = o.to_ci AND a.status <> 'retired'
		   JOIN ci b ON b.id = n.to_ci AND b.status <> 'retired'
		  WHERE c.id = ANY ($1::uuid[])
		    AND (cardinality($2::text[]) = 0 OR (o.kind = ANY ($2) AND n.kind = ANY ($2)))
		    AND (cardinality($3::text[]) = 0 OR ot.layer = ANY ($3))
		  ORDER BY 1, 2, 3`, nonNil(whole), nonNil(f.Kinds), nonNil(f.Layers))
	if err != nil {
		return nil, err
	}
	counts := map[string][]graph.Failure{}
	var ci, of, on, rel string
	if _, err := pgx.ForEachRow(rows, []any{&ci, &of, &on, &rel}, func() error {
		counts[ci] = append(counts[ci], graph.Failure{CI: of, On: on, Via: graph.Via{Relationship: rel, CI: ci}})
		owners = append(owners, of)
		return nil
	}); err != nil {
		return nil, err
	}
	for i, p := range points {
		if p.On == "" {
			out[i] = append(out[i], counts[p.CI]...)
		}
	}
	// Which relationship places each of them, and whether it is placed.
	rows, err = s.db.Query(ctx,
		`SELECT c.id::text, coalesce(t.attribute_schema ->> 'x-ngcdb-placed-via', ''),
		        EXISTS (SELECT 1 FROM relationship r JOIN ci b ON b.id = r.to_ci AND b.status <> 'retired'
		                 WHERE r.from_ci = c.id AND r.type = t.attribute_schema ->> 'x-ngcdb-placed-via')
		   FROM ci c JOIN ci_type t ON t.name = c.type
		  WHERE c.id = ANY ($1::uuid[])`, nonNil(owners))
	if err != nil {
		return nil, err
	}
	type placing struct {
		via    string
		placed bool
	}
	placings := map[string]placing{}
	var p placing
	if _, err := pgx.ForEachRow(rows, []any{&ci, &p.via, &p.placed}, func() error {
		placings[ci] = p
		return nil
	}); err != nil {
		return nil, err
	}
	for i := range out {
		for j := range out[i] {
			f := &out[i][j]
			if f.On == "" {
				continue
			}
			f.Sole = !placings[f.CI].placed
			if f.Via.CI == "" {
				f.Via = graph.Via{Relationship: placings[f.CI].via, CI: f.On}
			}
		}
	}
	return out, nil
}

// members lists the failures on another CI among failed, for the answer.
func (s *Store) members(ctx context.Context, failed []graph.Failure) ([]impact.Member, error) {
	var ids []string
	var pairs []FailurePoint
	for _, f := range failed {
		if p := (FailurePoint{f.CI, f.On}); f.On != "" && !slices.Contains(pairs, p) {
			pairs = append(pairs, p)
			ids = append(ids, f.CI, f.On)
		}
	}
	cis, err := s.graphCIs(ctx, ids)
	if err != nil {
		return nil, err
	}
	var out []impact.Member
	for _, p := range pairs {
		out = append(out, impact.Member{CI: cis[p.CI], On: cis[p.On]})
	}
	return out, nil
}

// Path finds a shortest chain of relationships from one CI to another
// (graph.Path), either way along each edge. found is false when none is
// within reach. A CI that does not exist is ErrNotFound.
func (s *Store) Path(ctx context.Context, from, to string, q GraphQuery) (hops []PathHop, found bool, err error) {
	err = s.readSnapshot(ctx, func(tx *Store) error {
		cis, err := tx.graphCIs(ctx, []string{from, to})
		if err != nil {
			return err
		}
		for _, id := range []string{from, to} {
			if _, ok := cis[id]; !ok {
				return fmt.Errorf("ci %s: %w", id, ErrNotFound)
			}
		}
		path, err := graph.Path(ctx, tx, from, to, q.Filter, q.Depth)
		if err != nil || path == nil {
			return err
		}
		found = true
		var ids []string
		for _, h := range path {
			ids = append(ids, h.To)
		}
		more, err := tx.graphCIs(ctx, ids)
		if err != nil {
			return err
		}
		hops = make([]PathHop, len(path))
		for i, h := range path {
			hops[i] = PathHop{From: more[h.From], Relationship: h.Relationship, To: more[h.To]}
			if i == 0 {
				hops[i].From = cis[from]
			}
		}
		return nil
	})
	return hops, found, err
}

// leaveOutDetails drops the affected CIs isDetail says are details of
// another CI (x-ngcdb-detail), except one another kept CI was reached
// through, so every kept CI's via still names a CI in the answer (or a
// start).
func leaveOutDetails(affected []graph.Affected, isDetail func(id string) bool) []graph.Affected {
	byID := make(map[string]graph.Affected, len(affected))
	for _, a := range affected {
		byID[a.CI] = a
	}
	keep := make(map[string]bool, len(affected))
	for _, a := range affected {
		if isDetail(a.CI) {
			continue
		}
		keep[a.CI] = true
		// Keep the details this CI was reached through, nearest first.
		for up, ok := byID[a.Via.CI]; ok && !keep[up.CI]; up, ok = byID[up.Via.CI] {
			keep[up.CI] = true
		}
	}
	out := affected[:0:0]
	for _, a := range affected {
		if keep[a.CI] {
			out = append(out, a)
		}
	}
	return out
}

// typesWithKeyword lists the CI types whose schema sets keyword to true
// at the top level (x-ngcdb-impact-summary, x-ngcdb-detail).
func (s *Store) typesWithKeyword(ctx context.Context, keyword string) (map[string]bool, error) {
	rows, err := s.db.Query(ctx, `SELECT name FROM ci_type WHERE attribute_schema -> $1 = 'true'::jsonb`, keyword)
	if err != nil {
		return nil, err
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	out := make(map[string]bool, len(names))
	for _, n := range names {
		out[n] = true
	}
	return out, err
}

// graphCIs loads the CIs with the given IDs, keyed by ID. Missing IDs are
// simply absent.
func (s *Store) graphCIs(ctx context.Context, ids []string) (map[string]GraphCI, error) {
	out := map[string]GraphCI{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.db.Query(ctx, `SELECT id::text, type, name, status, owner FROM ci WHERE id = ANY ($1::uuid[])`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var c GraphCI
		if err := rows.Scan(&c.ID, &c.Type, &c.Name, &c.Status, &c.Owner); err != nil {
			return nil, err
		}
		out[c.ID] = c
	}
	return out, rows.Err()
}

// readSnapshot runs fn in one read-only repeatable-read transaction, or in
// the current one if s already is a transaction.
func (s *Store) readSnapshot(ctx context.Context, fn func(tx *Store) error) error {
	if _, inTx := s.db.(pgx.Tx); inTx {
		return fn(s)
	}
	return pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly},
		func(tx pgx.Tx) error { return fn(&Store{pool: s.pool, db: tx, schemas: s.schemas}) })
}
