// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/soupyframe/ngcdb/internal/schema"
)

// Relationship is one edge between two CIs.
type Relationship struct {
	ID         string          `json:"id"`
	Type       string          `json:"type"`
	FromCI     string          `json:"from_ci"`
	ToCI       string          `json:"to_ci"`
	Kind       schema.Kind     `json:"kind"`
	Source     string          `json:"source"`
	Attributes json.RawMessage `json:"attributes"`
	Confidence *float32        `json:"confidence,omitempty"`
	FirstSeen  time.Time       `json:"first_seen"`
	LastSeen   time.Time       `json:"last_seen"`
	CreatedAt  time.Time       `json:"created_at"`
	UpdatedAt  time.Time       `json:"updated_at"`
}

// NewRelationship is the input to PutRelationship. The source is the actor's.
type NewRelationship struct {
	Type       string          `json:"type"`
	FromCI     string          `json:"from_ci"`
	ToCI       string          `json:"to_ci"`
	Kind       schema.Kind     `json:"kind"`
	Attributes json.RawMessage `json:"attributes"`
	Confidence *float32        `json:"confidence"`
}

// RelationshipFilter narrows ListRelationships. CI matches either end.
type RelationshipFilter struct {
	CI     string
	FromCI string
	ToCI   string
	Type   string
	Kind   string
	Source string
}

const relCols = `id, type, from_ci, to_ci, kind, source, attributes, confidence, first_seen, last_seen, created_at, updated_at`

func scanRel(row pgx.Row) (Relationship, error) {
	var r Relationship
	var kind string
	var attrs []byte
	err := row.Scan(&r.ID, &r.Type, &r.FromCI, &r.ToCI, &kind, &r.Source, &attrs, &r.Confidence,
		&r.FirstSeen, &r.LastSeen, &r.CreatedAt, &r.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, ErrNotFound
	}
	r.Kind, r.Attributes = schema.Kind(kind), attrs
	return r, err
}

// GetRelationship returns one relationship.
func (s *Store) GetRelationship(ctx context.Context, id string) (Relationship, error) {
	return scanRel(s.db.QueryRow(ctx, `SELECT `+relCols+` FROM relationship WHERE id = $1`, id))
}

// ListRelationships returns relationships matching f.
func (s *Store) ListRelationships(ctx context.Context, f RelationshipFilter) ([]Relationship, error) {
	rows, err := s.db.Query(ctx,
		`SELECT `+relCols+` FROM relationship
		  WHERE ($1 = '' OR from_ci = $1::uuid OR to_ci = $1::uuid)
		    AND ($2 = '' OR from_ci = $2::uuid) AND ($6 = '' OR to_ci = $6::uuid)
		    AND ($3 = '' OR type = $3) AND ($4 = '' OR kind = $4) AND ($5 = '' OR source = $5)
		  ORDER BY type, from_ci, to_ci, kind, source LIMIT 5000`,
		f.CI, f.FromCI, f.Type, f.Kind, f.Source, f.ToCI)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Relationship{}
	for rows.Next() {
		r, err := scanRel(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// PutRelationship creates an edge, or (unless createOnly) updates the edge
// with the same (type, from, to, kind, source). Re-putting an identical edge
// only bumps last_seen and logs nothing. It enforces the relationship type's
// allowed end types, cardinality (per kind) and edge attribute schema.
func (s *Store) PutRelationship(ctx context.Context, a Actor, in NewRelationship, createOnly bool) (Relationship, string, error) {
	if !in.Kind.Valid() {
		return Relationship{}, "", schema.Problems{fmt.Sprintf("kind must be %q or %q", schema.Intended, schema.Observed)}
	}
	if len(in.Attributes) == 0 || string(in.Attributes) == "null" {
		in.Attributes = json.RawMessage(`{}`)
	}
	in.Attributes = schema.CanonicalJSON(in.Attributes)
	if in.FromCI == in.ToCI {
		return Relationship{}, "", schema.Problems{"a relationship cannot connect a CI to itself"}
	}
	var out Relationship
	result := Unchanged
	err := s.InTx(ctx, func(tx *Store) error {
		rt, err := tx.GetRelationshipType(ctx, in.Type)
		if errors.Is(err, ErrNotFound) {
			return schema.Problems{fmt.Sprintf("unknown relationship type %q", in.Type)}
		}
		if err != nil {
			return err
		}
		compiled, err := tx.schemas.Get("relationship_type/"+rt.Name, rt.Version, rt.AttributeSchema)
		if err != nil {
			return err
		}
		if err := compiled.ValidateObject(in.Attributes); err != nil {
			return err
		}
		// Lock the from CI, so two writers of the same edge, or of two edges
		// from it, can't both pass the checks below. The to CI is locked
		// only when the cardinality limits its edges (one_to_many,
		// one_to_one): an edge that many CIs may have to one target (a
		// host's connections to an endpoint) must not make every writer
		// queue on that target, which is how concurrent ingest runs used to
		// deadlock. Both in id order; FOR NO KEY UPDATE, so a foreign-key
		// check on the CI by another writer's insert doesn't wait.
		lock := []string{in.FromCI}
		if rt.Cardinality == schema.OneToMany || rt.Cardinality == schema.OneToOne {
			lock = append(lock, in.ToCI)
		}
		ends, err := tx.ciRows(ctx, lock, true)
		if err != nil {
			return err
		}
		if _, locked := ends[in.ToCI]; !locked {
			// A plain read: the end's type, which never changes.
			more, err := tx.ciRows(ctx, []string{in.ToCI}, false)
			if err != nil {
				return err
			}
			for id, c := range more {
				ends[id] = c
			}
		}
		from, okFrom := ends[in.FromCI]
		to, okTo := ends[in.ToCI]
		if !okFrom || !okTo {
			return schema.Problems{fmt.Sprintf("from_ci %s and to_ci %s must both exist", in.FromCI, in.ToCI)}
		}
		if err := checkEnds(rt, from, to); err != nil {
			return err
		}
		if err := tx.checkCardinality(ctx, rt, in); err != nil {
			return err
		}

		cur, err := scanRel(tx.db.QueryRow(ctx,
			`SELECT `+relCols+` FROM relationship
			  WHERE type = $1 AND from_ci = $2 AND to_ci = $3 AND kind = $4 AND source = $5 FOR UPDATE`,
			in.Type, in.FromCI, in.ToCI, string(in.Kind), a.Source))
		ciIDs := []string{in.FromCI, in.ToCI}
		switch {
		case errors.Is(err, ErrNotFound):
			out, err = scanRel(tx.db.QueryRow(ctx,
				`INSERT INTO relationship (type, from_ci, to_ci, kind, source, attributes, confidence)
				 VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING `+relCols,
				in.Type, in.FromCI, in.ToCI, string(in.Kind), a.Source, []byte(in.Attributes), in.Confidence))
			if err != nil {
				return mapPgError(err)
			}
			result = Created
			return tx.logChange(ctx, a, EntityRelationship, out.ID, OpCreate, ciIDs, createdDiff(out))
		case err != nil:
			return err
		case createOnly:
			return conflictf("relationship %s already exists", cur.ID)
		}
		var diff []FieldDiff
		if !schema.JSONEqual(cur.Attributes, in.Attributes) {
			diff = append(diff, FieldDiff{Field: "attributes", Old: cur.Attributes, New: in.Attributes})
		}
		diff = diffField(diff, "confidence", cur.Confidence, in.Confidence)
		out, err = scanRel(tx.db.QueryRow(ctx,
			`UPDATE relationship SET attributes = $2, confidence = $3, last_seen = now(),
			        updated_at = CASE WHEN $4 THEN now() ELSE updated_at END
			  WHERE id = $1 RETURNING `+relCols,
			cur.ID, []byte(in.Attributes), in.Confidence, len(diff) > 0))
		if err != nil {
			return mapPgError(err)
		}
		if len(diff) > 0 {
			result = Updated
		}
		return tx.logChange(ctx, a, EntityRelationship, out.ID, OpUpdate, ciIDs, diff)
	})
	return out, result, err
}

// checkEnds checks the relationship type's allowed end types.
func checkEnds(rt schema.RelationshipType, from, to CI) error {
	var problems schema.Problems
	if len(rt.FromTypes) > 0 && !slices.Contains(rt.FromTypes, from.Type) {
		problems = append(problems, fmt.Sprintf("%s: from CI type %q not in %v", rt.Name, from.Type, rt.FromTypes))
	}
	if len(rt.ToTypes) > 0 && !slices.Contains(rt.ToTypes, to.Type) {
		problems = append(problems, fmt.Sprintf("%s: to CI type %q not in %v", rt.Name, to.Type, rt.ToTypes))
	}
	if len(problems) > 0 {
		return problems
	}
	return nil
}

// createdDiff and deletedDiff are the change_log diffs of a new and a
// removed edge.
func createdDiff(r Relationship) []FieldDiff {
	return []FieldDiff{
		{Field: "type", New: jsonValue(r.Type)},
		{Field: "from_ci", New: jsonValue(r.FromCI)},
		{Field: "to_ci", New: jsonValue(r.ToCI)},
		{Field: "kind", New: jsonValue(r.Kind)},
		{Field: "source", New: jsonValue(r.Source)},
		{Field: "attributes", New: r.Attributes},
	}
}

func deletedDiff(r Relationship) []FieldDiff {
	return []FieldDiff{
		{Field: "type", Old: jsonValue(r.Type)},
		{Field: "from_ci", Old: jsonValue(r.FromCI)},
		{Field: "to_ci", Old: jsonValue(r.ToCI)},
		{Field: "kind", Old: jsonValue(r.Kind)},
		{Field: "source", Old: jsonValue(r.Source)},
		{Field: "attributes", Old: r.Attributes},
	}
}

// ciRows loads the CIs with the given IDs, keyed by ID as stored (lower
// case), in id order. With lock it also locks their rows until the
// transaction ends (FOR NO KEY UPDATE: writers of the same CI wait, a
// foreign-key check does not). Missing or malformed IDs are simply absent.
func (s *Store) ciRows(ctx context.Context, ids []string, lock bool) (map[string]CI, error) {
	out := map[string]CI{}
	for _, id := range ids {
		if !uuidPattern.MatchString(id) {
			return out, nil
		}
	}
	q := `SELECT ` + ciCols + ` FROM ci WHERE id = ANY ($1::uuid[]) ORDER BY id`
	if lock {
		q += ` FOR NO KEY UPDATE`
	}
	rows, err := s.db.Query(ctx, q, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		c, err := scanCIRow(rows)
		if err != nil {
			return nil, err
		}
		out[c.ID] = c
	}
	return out, rows.Err()
}

// checkCardinality enforces the type's cardinality among edges of the same
// kind: "many_to_one" means a from CI has at most one target, and so on.
func (s *Store) checkCardinality(ctx context.Context, rt schema.RelationshipType, in NewRelationship) error {
	check := func(sql, what string) error {
		var other string
		err := s.db.QueryRow(ctx, sql, rt.Name, in.FromCI, in.ToCI, string(in.Kind)).Scan(&other)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		return conflictf("%s is %s: %s already has one (relationship %s)", rt.Name, rt.Cardinality, what, other)
	}
	if rt.Cardinality == schema.ManyToOne || rt.Cardinality == schema.OneToOne {
		if err := check(`SELECT id FROM relationship WHERE type = $1 AND from_ci = $2 AND to_ci <> $3 AND kind = $4 LIMIT 1`,
			"the from CI"); err != nil {
			return err
		}
	}
	if rt.Cardinality == schema.OneToMany || rt.Cardinality == schema.OneToOne {
		if err := check(`SELECT id FROM relationship WHERE type = $1 AND to_ci = $3 AND from_ci <> $2 AND kind = $4 LIMIT 1`,
			"the to CI"); err != nil {
			return err
		}
	}
	return nil
}

// DeleteRelationship removes an edge; the change log keeps its history.
func (s *Store) DeleteRelationship(ctx context.Context, a Actor, id string) error {
	return s.InTx(ctx, func(tx *Store) error {
		r, err := scanRel(tx.db.QueryRow(ctx, `DELETE FROM relationship WHERE id = $1 RETURNING `+relCols, id))
		if err != nil {
			return err
		}
		return tx.logChange(ctx, a, EntityRelationship, r.ID, OpDelete, []string{r.FromCI, r.ToCI}, deletedDiff(r))
	})
}

// Link is one relationship seen from one of its ends: the CI at the other
// end, and the edge attributes of each kind of edge between the two. Several
// sources may report the same edge; per kind the most recently updated wins,
// as for attribute values. A kind with no edge is left out.
type Link struct {
	ID       string          `json:"id"`
	Type     string          `json:"type"`
	Name     string          `json:"name"`
	Status   string          `json:"status"`
	Intended json.RawMessage `json:"intended,omitempty"`
	Observed json.RawMessage `json:"observed,omitempty"`
}

// LoadLinks fills Relationships for each CI in place, in one query: outgoing
// edges keyed by relationship type (secured_by), incoming ones by the type's
// inverse name (secures). Within a name, links are ordered by name, type and
// id of the other CI. Edges to retired CIs are left out.
func (s *Store) LoadLinks(ctx context.Context, cis []CI) error {
	if len(cis) == 0 {
		return nil
	}
	idx := make(map[string]int, len(cis))
	ids := make([]string, len(cis))
	for i := range cis {
		cis[i].Relationships = map[string][]Link{}
		idx[cis[i].ID] = i
		ids[i] = cis[i].ID
	}
	// Newest first per (CI, name, other CI, kind), so the first edge seen
	// per kind is the effective one.
	rows, err := s.db.Query(ctx,
		`SELECT r.from_ci, r.type, o.id, o.type, o.name, o.status, r.kind, r.attributes, r.updated_at
		   FROM relationship r JOIN ci o ON o.id = r.to_ci
		  WHERE r.from_ci = ANY ($1::uuid[]) AND o.status <> 'retired'
		 UNION ALL
		 SELECT r.to_ci, rt.inverse_name, o.id, o.type, o.name, o.status, r.kind, r.attributes, r.updated_at
		   FROM relationship r JOIN relationship_type rt ON rt.name = r.type JOIN ci o ON o.id = r.from_ci
		  WHERE r.to_ci = ANY ($1::uuid[]) AND o.status <> 'retired'
		  ORDER BY 1, 2, 5, 4, 3, 7, 9 DESC`, ids)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var ciID, name, kind string
		var l Link
		var attrs []byte
		var updated time.Time
		if err := rows.Scan(&ciID, &name, &l.ID, &l.Type, &l.Name, &l.Status, &kind, &attrs, &updated); err != nil {
			return err
		}
		links := cis[idx[ciID]].Relationships[name]
		if n := len(links); n == 0 || links[n-1].ID != l.ID {
			links = append(links, l)
		}
		last := &links[len(links)-1]
		slot := &last.Intended
		if schema.Kind(kind) == schema.Observed {
			slot = &last.Observed
		}
		if *slot == nil {
			*slot = attrs
		}
		cis[idx[ciID]].Relationships[name] = links
	}
	return rows.Err()
}
