// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/soupyframe/ngcdb/internal/schema"
)

// EdgeResult is what PutRelationships did with one edge: Created, Updated or
// Unchanged, or Err, the edge's own fault (schema.Problems, ErrConflict),
// with nothing written for it.
type EdgeResult struct {
	Result string
	Err    error
}

// edgeKey tells one source's edges of one kind apart.
type edgeKey struct{ typ, from, to string }

// PutRelationships puts many edges with the rules and change_log entries of
// PutRelationship, in a fixed number of queries however many there are, so
// a host thousands of others connect to costs about as much as any other.
// An edge at fault doesn't stop the rest; a returned error means the store
// failed and nothing was written. An edge given twice is written once, as
// it was last given.
//
// Edges of a type whose cardinality limits them are put one by one, since
// whether one may be written depends on those before it. There are few: a
// CI has one of each such type at most, at one of its ends.
func (s *Store) PutRelationships(ctx context.Context, a Actor, in []NewRelationship) ([]EdgeResult, error) {
	out := make([]EdgeResult, len(in))
	if len(in) == 0 {
		return out, nil
	}
	err := s.InTx(ctx, func(tx *Store) error {
		types, err := tx.relationshipTypes(ctx, in)
		if err != nil {
			return err
		}
		var bulk []int
		for i, e := range in {
			rt, ok := types[e.Type]
			if ok && rt.Cardinality == schema.ManyToMany {
				bulk = append(bulk, i)
			} else if err := tx.putOne(ctx, a, e, &out[i]); err != nil {
				return err
			}
		}
		err = tx.InTx(ctx, func(btx *Store) error { return btx.putEdges(ctx, a, types, in, bulk, out) })
		if !isEdgeError(err) {
			return err
		}
		// The database refused a value (a confidence out of range) and the
		// whole statement with it: one by one finds the edge at fault.
		for _, i := range bulk {
			out[i] = EdgeResult{}
			if err := tx.putOne(ctx, a, in[i], &out[i]); err != nil {
				return err
			}
		}
		return nil
	})
	return out, err
}

// putOne is PutRelationship with the edge's own fault in res.
func (s *Store) putOne(ctx context.Context, a Actor, e NewRelationship, res *EdgeResult) error {
	_, result, err := s.PutRelationship(ctx, a, e, false)
	if isEdgeError(err) {
		res.Err = err
		return nil
	}
	res.Result = result
	return err
}

// isEdgeError reports whether err is an edge's fault, not the store's.
func isEdgeError(err error) bool {
	_, ok := schema.AsProblems(err)
	return ok || errors.Is(err, ErrConflict) || errors.Is(err, ErrNotFound)
}

// relationshipTypes loads the types the edges name; unknown ones are absent.
func (s *Store) relationshipTypes(ctx context.Context, in []NewRelationship) (map[string]schema.RelationshipType, error) {
	var names []string
	for _, e := range in {
		if !slices.Contains(names, e.Type) {
			names = append(names, e.Type)
		}
	}
	rows, err := s.db.Query(ctx, `SELECT `+relTypeCols+` FROM relationship_type WHERE name = ANY ($1::text[])`, names)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	types := make(map[string]schema.RelationshipType, len(names))
	for rows.Next() {
		rt, err := scanRelType(rows)
		if err != nil {
			return nil, err
		}
		types[rt.Name] = rt
	}
	return types, rows.Err()
}

// putEdges writes the edges in[i] for i of list, all of many_to_many types,
// and fills out[i].
func (s *Store) putEdges(ctx context.Context, a Actor, types map[string]schema.RelationshipType, in []NewRelationship, list []int, out []EdgeResult) error {
	// What each edge says by itself.
	edges := make(map[int]NewRelationship, len(list))
	var froms, tos []string
	for _, i := range list {
		e := in[i]
		if len(e.Attributes) == 0 || string(e.Attributes) == "null" {
			e.Attributes = json.RawMessage(`{}`)
		}
		e.Attributes = schema.CanonicalJSON(e.Attributes)
		rt := types[e.Type]
		compiled, err := s.schemas.Get("relationship_type/"+rt.Name, rt.Version, rt.AttributeSchema)
		if err != nil {
			return err
		}
		switch {
		case !e.Kind.Valid():
			out[i].Err = schema.Problems{fmt.Sprintf("kind must be %q or %q", schema.Intended, schema.Observed)}
		case e.FromCI == e.ToCI:
			out[i].Err = schema.Problems{"a relationship cannot connect a CI to itself"}
		default:
			out[i].Err = compiled.ValidateObject(e.Attributes)
		}
		if out[i].Err != nil {
			continue
		}
		edges[i] = e
		if uuidPattern.MatchString(e.FromCI) && uuidPattern.MatchString(e.ToCI) {
			froms, tos = append(froms, e.FromCI), append(tos, e.ToCI)
		}
	}

	// Lock the from CIs, in id order, as PutRelationship does; the to CIs
	// are only read, so writers don't queue on a CI many have edges to.
	ends, err := s.ciRows(ctx, distinct(froms), true)
	if err != nil {
		return err
	}
	more, err := s.ciRows(ctx, distinct(tos), false)
	if err != nil {
		return err
	}
	for id, c := range more {
		if _, ok := ends[id]; !ok {
			ends[id] = c
		}
	}
	last := map[edgeKey]int{} // the last valid edge given for each key
	var keys []edgeKey        // in the order first given
	for _, i := range list {
		e, ok := edges[i]
		if !ok {
			continue
		}
		rt := types[e.Type]
		from, okFrom := ends[e.FromCI]
		to, okTo := ends[e.ToCI]
		if !okFrom || !okTo {
			out[i].Err = schema.Problems{fmt.Sprintf("from_ci %s and to_ci %s must both exist", e.FromCI, e.ToCI)}
			continue
		}
		if err := checkEnds(rt, from, to); err != nil {
			out[i].Err = err
			continue
		}
		out[i].Result = Unchanged
		k := edgeKey{e.Type, e.FromCI, e.ToCI}
		// Kinds don't mix in one call from ingest; tell them apart anyway.
		k.typ += "\x00" + string(e.Kind)
		if _, seen := last[k]; !seen {
			keys = append(keys, k)
		}
		last[k] = i
	}

	current, err := s.currentEdges(ctx, a.Source, edges, keys, last)
	if err != nil {
		return err
	}
	var create, update []NewRelationship
	var updateIDs, same []string
	var changes []edgeChange
	for _, k := range keys {
		i := last[k]
		e := edges[i]
		cur, ok := current[k]
		if !ok {
			create = append(create, e)
			out[i].Result = Created
			continue
		}
		var diff []FieldDiff
		if !schema.JSONEqual(cur.Attributes, e.Attributes) {
			diff = append(diff, FieldDiff{Field: "attributes", Old: cur.Attributes, New: e.Attributes})
		}
		diff = diffField(diff, "confidence", cur.Confidence, e.Confidence)
		if len(diff) == 0 {
			same = append(same, cur.ID)
			continue
		}
		update, updateIDs = append(update, e), append(updateIDs, cur.ID)
		changes = append(changes, edgeChange{id: cur.ID, op: OpUpdate, from: e.FromCI, to: e.ToCI, diff: diff})
		out[i].Result = Updated
	}

	if len(same) > 0 {
		if _, err := s.db.Exec(ctx, `UPDATE relationship SET last_seen = now() WHERE id = ANY ($1::uuid[])`, same); err != nil {
			return err
		}
	}
	if len(update) > 0 {
		c := edgeColumns(update)
		if _, err := s.db.Exec(ctx,
			`UPDATE relationship r SET attributes = n.attributes::jsonb, confidence = n.confidence, last_seen = now(), updated_at = now()
			   FROM unnest($1::uuid[], $2::text[], $3::real[]) AS n (id, attributes, confidence)
			  WHERE r.id = n.id`, updateIDs, c.attributes, c.confidences); err != nil {
			return mapPgError(err)
		}
	}
	if len(create) > 0 {
		c := edgeColumns(create)
		rows, err := s.db.Query(ctx,
			`INSERT INTO relationship (type, from_ci, to_ci, kind, source, attributes, confidence)
			 SELECT type, from_ci, to_ci, kind, $7, attributes::jsonb, confidence
			   FROM unnest($1::text[], $2::uuid[], $3::uuid[], $4::text[], $5::text[], $6::real[])
			     AS n (type, from_ci, to_ci, kind, attributes, confidence)
			 RETURNING `+relCols, c.types, c.froms, c.tos, c.kinds, c.attributes, c.confidences, a.Source)
		if err != nil {
			return mapPgError(err)
		}
		created, err := collect(rows, scanRel)
		if err != nil {
			return mapPgError(err)
		}
		for _, r := range created {
			changes = append(changes, edgeChange{id: r.ID, op: OpCreate, from: r.FromCI, to: r.ToCI, diff: createdDiff(r)})
		}
	}
	return s.logEdgeChanges(ctx, a, changes)
}

// currentEdges loads and locks the source's stored edges for keys.
func (s *Store) currentEdges(ctx context.Context, source string, edges map[int]NewRelationship, keys []edgeKey, last map[edgeKey]int) (map[edgeKey]Relationship, error) {
	list := make([]NewRelationship, len(keys))
	for j, k := range keys {
		list[j] = edges[last[k]]
	}
	out := make(map[edgeKey]Relationship, len(keys))
	if len(list) == 0 {
		return out, nil
	}
	c := edgeColumns(list)
	rows, err := s.db.Query(ctx,
		`SELECT `+relCols+` FROM relationship
		  WHERE source = $5 AND (type, from_ci, to_ci, kind) IN (
		        SELECT * FROM unnest($1::text[], $2::uuid[], $3::uuid[], $4::text[]))
		  ORDER BY id FOR UPDATE`, c.types, c.froms, c.tos, c.kinds, source)
	if err != nil {
		return nil, err
	}
	found, err := collect(rows, scanRel)
	if err != nil {
		return nil, err
	}
	for _, r := range found {
		out[edgeKey{r.Type + "\x00" + string(r.Kind), r.FromCI, r.ToCI}] = r
	}
	return out, nil
}

// DeleteRelationships removes edges, each with its change_log entry, and
// returns how many there were; one already gone is skipped.
func (s *Store) DeleteRelationships(ctx context.Context, a Actor, ids []string) (int, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	n := 0
	err := s.InTx(ctx, func(tx *Store) error {
		rows, err := tx.db.Query(ctx, `DELETE FROM relationship WHERE id = ANY ($1::uuid[]) RETURNING `+relCols, ids)
		if err != nil {
			return err
		}
		gone, err := collect(rows, scanRel)
		if err != nil {
			return err
		}
		n = len(gone)
		changes := make([]edgeChange, n)
		for i, r := range gone {
			changes[i] = edgeChange{id: r.ID, op: OpDelete, from: r.FromCI, to: r.ToCI, diff: deletedDiff(r)}
		}
		return tx.logEdgeChanges(ctx, a, changes)
	})
	return n, err
}

// SourceEdges lists every edge of one kind that source has from fromCI, or
// to toCI with one of types; the other end is "".
func (s *Store) SourceEdges(ctx context.Context, kind schema.Kind, source, fromCI, toCI string, types []string) ([]Relationship, error) {
	q, args := `from_ci = $3::uuid`, []any{string(kind), source, fromCI}
	if fromCI == "" {
		q, args = `to_ci = $3::uuid AND type = ANY ($4::text[])`, []any{string(kind), source, toCI, types}
	}
	rows, err := s.db.Query(ctx,
		`SELECT `+relCols+` FROM relationship WHERE kind = $1 AND source = $2 AND `+q+` ORDER BY type, from_ci, to_ci`, args...)
	if err != nil {
		return nil, err
	}
	return collect(rows, scanRel)
}

// edgeChange is one edge's change_log entry.
type edgeChange struct {
	id, op, from, to string
	diff             []FieldDiff
}

// logEdgeChanges writes the entries logChange would, in one statement.
func (s *Store) logEdgeChanges(ctx context.Context, a Actor, changes []edgeChange) error {
	if len(changes) == 0 {
		return nil
	}
	n := len(changes)
	ids, ops, froms, tos, diffs := make([]string, n), make([]string, n), make([]string, n), make([]string, n), make([]string, n)
	for i, c := range changes {
		d, err := json.Marshal(c.diff)
		if err != nil {
			return err
		}
		ids[i], ops[i], froms[i], tos[i], diffs[i] = c.id, c.op, c.from, c.to, string(d)
	}
	_, err := s.db.Exec(ctx,
		`INSERT INTO change_log (actor, source, entity, entity_id, op, ci_ids, diff)
		 SELECT $1, $2, $3, id, op, ARRAY[from_ci, to_ci], diff::jsonb
		   FROM unnest($4::text[], $5::text[], $6::uuid[], $7::uuid[], $8::text[])
		        WITH ORDINALITY AS n (id, op, from_ci, to_ci, diff, ord)
		  ORDER BY ord`,
		a.Name, a.Source, EntityRelationship, ids, ops, froms, tos, diffs)
	if err != nil {
		return fmt.Errorf("store: write change_log: %w", err)
	}
	return nil
}

// edgeCols are edges as columns, for unnest.
type edgeCols struct {
	types, froms, tos, kinds, attributes []string
	confidences                          []*float32
}

func edgeColumns(list []NewRelationship) edgeCols {
	var c edgeCols
	for _, e := range list {
		c.types, c.froms, c.tos = append(c.types, e.Type), append(c.froms, e.FromCI), append(c.tos, e.ToCI)
		c.kinds, c.attributes = append(c.kinds, string(e.Kind)), append(c.attributes, string(e.Attributes))
		c.confidences = append(c.confidences, e.Confidence)
	}
	return c
}

func distinct(ids []string) []string {
	return slices.Compact(slices.Sorted(slices.Values(ids)))
}
