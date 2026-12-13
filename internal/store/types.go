// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/soupyframe/ngcdb/internal/schema"
)

// Upsert results.
const (
	Created   = "created"
	Updated   = "updated"
	Unchanged = "unchanged"
)

const ciTypeCols = `name, display_name, description, identity_keys, attribute_schema, version, created_at, updated_at`

func scanCIType(row pgx.Row) (schema.CIType, error) {
	var t schema.CIType
	var raw []byte
	err := row.Scan(&t.Name, &t.DisplayName, &t.Description, &t.IdentityKeys, &raw, &t.Version, &t.CreatedAt, &t.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return t, ErrNotFound
	}
	t.AttributeSchema = raw
	return t, err
}

// ListCITypes returns every CI type, by name.
func (s *Store) ListCITypes(ctx context.Context) ([]schema.CIType, error) {
	rows, err := s.db.Query(ctx, `SELECT `+ciTypeCols+` FROM ci_type ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []schema.CIType{}
	for rows.Next() {
		t, err := scanCIType(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// GetCIType returns one CI type.
func (s *Store) GetCIType(ctx context.Context, name string) (schema.CIType, error) {
	return scanCIType(s.db.QueryRow(ctx, `SELECT `+ciTypeCols+` FROM ci_type WHERE name = $1`, name))
}

// compiledCIType loads a CI type and its compiled schema (cached by version).
func (s *Store) compiledCIType(ctx context.Context, name string) (schema.CIType, *schema.Compiled, error) {
	t, err := s.GetCIType(ctx, name)
	if errors.Is(err, ErrNotFound) {
		return t, nil, schema.Problems{fmt.Sprintf("unknown CI type %q", name)}
	}
	if err != nil {
		return t, nil, err
	}
	c, err := s.schemas.Get("ci_type/"+t.Name, t.Version, t.AttributeSchema)
	return t, c, err
}

// PutCIType creates def, or (unless createOnly) updates it in place, bumping
// its version. An identical definition is a no-op. Existing attribute values
// are not revalidated against a changed schema.
func (s *Store) PutCIType(ctx context.Context, a Actor, def schema.CIType, createOnly bool) (schema.CIType, string, error) {
	if err := def.Check(); err != nil {
		return def, "", err
	}
	var out schema.CIType
	result := Unchanged
	err := s.InTx(ctx, func(tx *Store) error {
		cur, err := scanCIType(tx.db.QueryRow(ctx, `SELECT `+ciTypeCols+` FROM ci_type WHERE name = $1 FOR UPDATE`, def.Name))
		switch {
		case errors.Is(err, ErrNotFound):
			out, err = scanCIType(tx.db.QueryRow(ctx,
				`INSERT INTO ci_type (name, display_name, description, identity_keys, attribute_schema)
				 VALUES ($1, $2, $3, $4, $5) RETURNING `+ciTypeCols,
				def.Name, def.DisplayName, def.Description, def.IdentityKeys, []byte(def.AttributeSchema)))
			if err != nil {
				return mapPgError(err)
			}
			result = Created
			return tx.logChange(ctx, a, EntityCIType, def.Name, OpCreate, nil, []FieldDiff{
				{Field: "definition", New: json.RawMessage(def.Definition())},
			})
		case err != nil:
			return err
		case createOnly:
			return conflictf("ci_type %q already exists", def.Name)
		case schema.SameCIType(cur, def):
			out = cur
			return nil
		}
		var diff []FieldDiff
		diff = diffField(diff, "display_name", cur.DisplayName, def.DisplayName)
		diff = diffField(diff, "description", cur.Description, def.Description)
		diff = diffField(diff, "identity_keys", cur.IdentityKeys, def.IdentityKeys)
		if !schema.JSONEqual(cur.AttributeSchema, def.AttributeSchema) {
			diff = append(diff, FieldDiff{Field: "attribute_schema", Old: schema.CanonicalJSON(cur.AttributeSchema), New: def.AttributeSchema})
		}
		out, err = scanCIType(tx.db.QueryRow(ctx,
			`UPDATE ci_type SET display_name = $2, description = $3, identity_keys = $4, attribute_schema = $5,
			        version = version + 1, updated_at = now()
			  WHERE name = $1 RETURNING `+ciTypeCols,
			def.Name, def.DisplayName, def.Description, def.IdentityKeys, []byte(def.AttributeSchema)))
		if err != nil {
			return mapPgError(err)
		}
		result = Updated
		diff = append(diff, FieldDiff{Field: "version", Old: jsonValue(cur.Version), New: jsonValue(out.Version)})
		return tx.logChange(ctx, a, EntityCIType, def.Name, OpUpdate, nil, diff)
	})
	return out, result, err
}

// DeleteCIType deletes a CI type that no CI or relationship type uses.
func (s *Store) DeleteCIType(ctx context.Context, a Actor, name string) error {
	return s.InTx(ctx, func(tx *Store) error {
		var used bool
		if err := tx.db.QueryRow(ctx,
			`SELECT EXISTS (SELECT 1 FROM relationship_type WHERE $1 = ANY (from_types) OR $1 = ANY (to_types))`,
			name).Scan(&used); err != nil {
			return err
		}
		if used {
			return conflictf("ci_type %q is used by a relationship type", name)
		}
		cur, err := tx.GetCIType(ctx, name)
		if err != nil {
			return err
		}
		if _, err := tx.db.Exec(ctx, `DELETE FROM ci_type WHERE name = $1`, name); err != nil {
			if mapped := mapPgError(err); errors.Is(mapped, ErrConflict) {
				return conflictf("ci_type %q still has CIs", name)
			}
			return err
		}
		return tx.logChange(ctx, a, EntityCIType, name, OpDelete, nil, []FieldDiff{
			{Field: "definition", Old: json.RawMessage(cur.Definition())},
		})
	})
}

const relTypeCols = `name, inverse_name, description, from_types, to_types, cardinality, layer,
	impact_direction, impact_mode, attribute_schema, rollups, declared_by, version, created_at, updated_at`

func scanRelType(row pgx.Row) (schema.RelationshipType, error) {
	var t schema.RelationshipType
	var raw, rollups []byte
	err := row.Scan(&t.Name, &t.InverseName, &t.Description, &t.FromTypes, &t.ToTypes, &t.Cardinality, &t.Layer,
		&t.Impact.Direction, &t.Impact.Mode, &raw, &rollups, &t.DeclaredBy, &t.Version, &t.CreatedAt, &t.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return t, ErrNotFound
	}
	if err != nil {
		return t, err
	}
	t.AttributeSchema = raw
	if err := json.Unmarshal(rollups, &t.Rollups); err != nil {
		return t, fmt.Errorf("relationship_type %s: rollups: %w", t.Name, err)
	}
	t.Normalize()
	return t, nil
}

// ListRelationshipTypes returns every relationship type, by name.
func (s *Store) ListRelationshipTypes(ctx context.Context) ([]schema.RelationshipType, error) {
	rows, err := s.db.Query(ctx, `SELECT `+relTypeCols+` FROM relationship_type ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []schema.RelationshipType{}
	for rows.Next() {
		t, err := scanRelType(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// GetRelationshipType returns one relationship type.
func (s *Store) GetRelationshipType(ctx context.Context, name string) (schema.RelationshipType, error) {
	return scanRelType(s.db.QueryRow(ctx, `SELECT `+relTypeCols+` FROM relationship_type WHERE name = $1`, name))
}

// PutRelationshipType creates or updates a relationship type; see PutCIType.
// Every CI type it names must already exist.
func (s *Store) PutRelationshipType(ctx context.Context, a Actor, def schema.RelationshipType, createOnly bool) (schema.RelationshipType, string, error) {
	if err := def.Check(); err != nil {
		return def, "", err
	}
	var out schema.RelationshipType
	result := Unchanged
	err := s.InTx(ctx, func(tx *Store) error {
		var missing []string
		if err := tx.db.QueryRow(ctx,
			`SELECT coalesce(array_agg(n ORDER BY n), '{}') FROM unnest($1::text[]) AS n
			  WHERE NOT EXISTS (SELECT 1 FROM ci_type WHERE name = n)`,
			append(append([]string{}, def.FromTypes...), def.ToTypes...)).Scan(&missing); err != nil {
			return err
		}
		if len(missing) > 0 {
			return schema.Problems{fmt.Sprintf("unknown CI types in from_types/to_types: %v", missing)}
		}

		cur, err := scanRelType(tx.db.QueryRow(ctx, `SELECT `+relTypeCols+` FROM relationship_type WHERE name = $1 FOR UPDATE`, def.Name))
		rollups, err2 := json.Marshal(def.Rollups)
		if err2 != nil {
			return err2
		}
		args := []any{def.Name, def.InverseName, def.Description, def.FromTypes, def.ToTypes, def.Cardinality, def.Layer,
			def.Impact.Direction, def.Impact.Mode, []byte(def.AttributeSchema), rollups, def.DeclaredBy}
		switch {
		case errors.Is(err, ErrNotFound):
			out, err = scanRelType(tx.db.QueryRow(ctx,
				`INSERT INTO relationship_type (name, inverse_name, description, from_types, to_types, cardinality, layer,
				                                impact_direction, impact_mode, attribute_schema, rollups, declared_by)
				 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12) RETURNING `+relTypeCols, args...))
			if err != nil {
				return mapPgError(err)
			}
			result = Created
			return tx.logChange(ctx, a, EntityRelationshipType, def.Name, OpCreate, nil, []FieldDiff{
				{Field: "definition", New: json.RawMessage(def.Definition())},
			})
		case err != nil:
			return err
		case createOnly:
			return conflictf("relationship_type %q already exists", def.Name)
		case schema.SameRelationshipType(cur, def):
			out = cur
			return nil
		}
		var diff []FieldDiff
		diff = diffField(diff, "inverse_name", cur.InverseName, def.InverseName)
		diff = diffField(diff, "description", cur.Description, def.Description)
		diff = diffField(diff, "from_types", cur.FromTypes, def.FromTypes)
		diff = diffField(diff, "to_types", cur.ToTypes, def.ToTypes)
		diff = diffField(diff, "cardinality", cur.Cardinality, def.Cardinality)
		diff = diffField(diff, "layer", cur.Layer, def.Layer)
		diff = diffField(diff, "impact", cur.Impact, def.Impact)
		if !schema.JSONEqual(cur.AttributeSchema, def.AttributeSchema) {
			diff = append(diff, FieldDiff{Field: "attribute_schema", Old: schema.CanonicalJSON(cur.AttributeSchema), New: def.AttributeSchema})
		}
		diff = diffField(diff, "rollups", cur.Rollups, def.Rollups)
		diff = diffField(diff, "declared_by", cur.DeclaredBy, def.DeclaredBy)
		out, err = scanRelType(tx.db.QueryRow(ctx,
			`UPDATE relationship_type SET inverse_name = $2, description = $3, from_types = $4, to_types = $5,
			        cardinality = $6, layer = $7, impact_direction = $8, impact_mode = $9, attribute_schema = $10, rollups = $11, declared_by = $12,
			        version = version + 1, updated_at = now()
			  WHERE name = $1 RETURNING `+relTypeCols, args...))
		if err != nil {
			return mapPgError(err)
		}
		result = Updated
		diff = append(diff, FieldDiff{Field: "version", Old: jsonValue(cur.Version), New: jsonValue(out.Version)})
		return tx.logChange(ctx, a, EntityRelationshipType, def.Name, OpUpdate, nil, diff)
	})
	return out, result, err
}

// DeleteRelationshipType deletes a relationship type with no relationships.
func (s *Store) DeleteRelationshipType(ctx context.Context, a Actor, name string) error {
	return s.InTx(ctx, func(tx *Store) error {
		cur, err := tx.GetRelationshipType(ctx, name)
		if err != nil {
			return err
		}
		if _, err := tx.db.Exec(ctx, `DELETE FROM relationship_type WHERE name = $1`, name); err != nil {
			if mapped := mapPgError(err); errors.Is(mapped, ErrConflict) {
				return conflictf("relationship_type %q still has relationships", name)
			}
			return err
		}
		return tx.logChange(ctx, a, EntityRelationshipType, name, OpDelete, nil, []FieldDiff{
			{Field: "definition", Old: json.RawMessage(cur.Definition())},
		})
	})
}
