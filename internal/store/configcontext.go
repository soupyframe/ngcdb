// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/soupyframe/ngcdb/internal/config"
	"github.com/soupyframe/ngcdb/internal/schema"
)

const configContextCols = `id, name, description, scope_kind, scope_key, scope_value, weight, data, created_at, updated_at`

func scanConfigContext(row pgx.Row) (config.Context, error) {
	var c config.Context
	var data []byte
	err := row.Scan(&c.ID, &c.Name, &c.Description, &c.ScopeKind, &c.ScopeKey, &c.ScopeValue, &c.Weight, &data, &c.CreatedAt, &c.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, ErrNotFound
	}
	c.Data = data
	return c, err
}

func scanConfigContexts(rows pgx.Rows, err error) ([]config.Context, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []config.Context{}
	for rows.Next() {
		c, err := scanConfigContext(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// ListConfigContexts returns every config context in merge order (scope
// kind broad → specific, then weight, then name). scopeKind filters if set.
func (s *Store) ListConfigContexts(ctx context.Context, scopeKind string) ([]config.Context, error) {
	return scanConfigContexts(s.db.Query(ctx,
		`SELECT `+configContextCols+` FROM config_context
		  WHERE $1 = '' OR scope_kind = $1
		  ORDER BY array_position($2::text[], scope_kind), weight, name`,
		scopeKind, config.ScopeKinds))
}

// GetConfigContext returns one config context by name.
func (s *Store) GetConfigContext(ctx context.Context, name string) (config.Context, error) {
	return scanConfigContext(s.db.QueryRow(ctx, `SELECT `+configContextCols+` FROM config_context WHERE name = $1`, name))
}

// contextCIIDs lists the CI an instance-scoped context points at, so its changes
// show up in that CI's history.
func contextCIIDs(cs ...config.Context) []string {
	var ids []string
	for _, c := range cs {
		if c.ScopeKind == config.ScopeInstance && c.ScopeValue != "" && !slices.Contains(ids, c.ScopeValue) {
			ids = append(ids, c.ScopeValue)
		}
	}
	return ids
}

// PutConfigContext creates def, or (unless createOnly) updates the context of
// the same name in place. An identical definition is a no-op. An "instance" scope
// must name an existing CI.
func (s *Store) PutConfigContext(ctx context.Context, a Actor, def config.Context, createOnly bool) (config.Context, string, error) {
	if def.ScopeCI != nil {
		// Names are not unique and change; the stored scope is always the UUID.
		return def, "", schema.Problems{"scope_ci is for context files only (ngcdbctl resolves it): send the CI's id as scope_value"}
	}
	if err := def.Check(); err != nil {
		return def, "", err
	}
	var out config.Context
	result := Unchanged
	err := s.InTx(ctx, func(tx *Store) error {
		if def.ScopeKind == config.ScopeInstance {
			var exists bool
			if err := tx.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM ci WHERE id = $1)`, def.ScopeValue).Scan(&exists); err != nil {
				return err
			}
			if !exists {
				return schema.Problems{"scope_value: no CI with id " + def.ScopeValue}
			}
		}
		if err := tx.checkScopeValue(ctx, def); err != nil {
			return err
		}
		cur, err := scanConfigContext(tx.db.QueryRow(ctx,
			`SELECT `+configContextCols+` FROM config_context WHERE name = $1 FOR UPDATE`, def.Name))
		switch {
		case errors.Is(err, ErrNotFound):
			out, err = scanConfigContext(tx.db.QueryRow(ctx,
				`INSERT INTO config_context (name, description, scope_kind, scope_key, scope_value, weight, data)
				 VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING `+configContextCols,
				def.Name, def.Description, def.ScopeKind, def.ScopeKey, def.ScopeValue, def.Weight, []byte(def.Data)))
			if err != nil {
				return mapPgError(err)
			}
			result = Created
			return tx.logChange(ctx, a, EntityConfigContext, out.ID, OpCreate, contextCIIDs(out), []FieldDiff{
				{Field: "name", New: jsonValue(out.Name)},
				{Field: "description", New: jsonValue(out.Description)},
				{Field: "scope_kind", New: jsonValue(out.ScopeKind)},
				{Field: "scope_key", New: jsonValue(out.ScopeKey)},
				{Field: "scope_value", New: jsonValue(out.ScopeValue)},
				{Field: "weight", New: jsonValue(out.Weight)},
				{Field: "data", New: schema.CanonicalJSON(out.Data)},
			})
		case err != nil:
			return err
		case createOnly:
			return conflictf("config_context %q already exists", def.Name)
		case config.Same(cur, def):
			out = cur
			return nil
		}
		var diff []FieldDiff
		diff = diffField(diff, "description", cur.Description, def.Description)
		diff = diffField(diff, "scope_kind", cur.ScopeKind, def.ScopeKind)
		diff = diffField(diff, "scope_key", cur.ScopeKey, def.ScopeKey)
		diff = diffField(diff, "scope_value", cur.ScopeValue, def.ScopeValue)
		diff = diffField(diff, "weight", cur.Weight, def.Weight)
		if !schema.JSONEqual(cur.Data, def.Data) {
			diff = append(diff, FieldDiff{Field: "data", Old: schema.CanonicalJSON(cur.Data), New: schema.CanonicalJSON(def.Data)})
		}
		out, err = scanConfigContext(tx.db.QueryRow(ctx,
			`UPDATE config_context SET description = $2, scope_kind = $3, scope_key = $4, scope_value = $5, weight = $6,
			        data = $7, updated_at = now()
			  WHERE name = $1 RETURNING `+configContextCols,
			def.Name, def.Description, def.ScopeKind, def.ScopeKey, def.ScopeValue, def.Weight, []byte(def.Data)))
		if err != nil {
			return mapPgError(err)
		}
		result = Updated
		return tx.logChange(ctx, a, EntityConfigContext, out.ID, OpUpdate, contextCIIDs(cur, out), diff)
	})
	return out, result, err
}

// checkScopeValue refuses a context that matches on an attribute (an
// environment, site, role or attribute scope) when no CI type could ever
// match it: no type has the attribute, or every type that has it limits it
// to an enum without the scope value. A typo then fails at once instead of
// silently matching nothing. Changing a type later does not revalidate
// existing contexts, as with attribute values.
func (s *Store) checkScopeValue(ctx context.Context, def config.Context) error {
	key := def.MatchKey()
	if key == "" {
		return nil
	}
	types, err := s.ListCITypes(ctx)
	if err != nil {
		return err
	}
	declared := false
	var allowed []string
	for _, t := range types {
		a := schema.AllowedValues(t.AttributeSchema, key)
		if !a.Declared {
			continue
		}
		declared = true
		if a.Values == nil || slices.Contains(a.Values, def.ScopeValue) {
			return nil
		}
		for _, v := range a.Values {
			if !slices.Contains(allowed, v) {
				allowed = append(allowed, v)
			}
		}
	}
	field := "scope_value"
	if !declared {
		if def.ScopeKind == config.ScopeAttribute {
			field = "scope_key"
		}
		return schema.Problems{fmt.Sprintf("%s: no CI type has an attribute %q, so this context would match nothing", field, key)}
	}
	slices.Sort(allowed)
	return schema.Problems{fmt.Sprintf("%s: %q is not an allowed value of %s on any CI type (allowed: %s)",
		field, def.ScopeValue, key, strings.Join(allowed, ", "))}
}

// DeleteConfigContext removes a config context. Contexts are configuration,
// not CIs: the row goes, and its full last definition stays in change_log.
func (s *Store) DeleteConfigContext(ctx context.Context, a Actor, name string) error {
	return s.InTx(ctx, func(tx *Store) error {
		cur, err := scanConfigContext(tx.db.QueryRow(ctx,
			`DELETE FROM config_context WHERE name = $1 RETURNING `+configContextCols, name))
		if err != nil {
			return err
		}
		return tx.logChange(ctx, a, EntityConfigContext, cur.ID, OpDelete, contextCIIDs(cur), []FieldDiff{
			{Field: "name", Old: jsonValue(cur.Name)},
			{Field: "description", Old: jsonValue(cur.Description)},
			{Field: "scope_kind", Old: jsonValue(cur.ScopeKind)},
			{Field: "scope_key", Old: jsonValue(cur.ScopeKey)},
			{Field: "scope_value", Old: jsonValue(cur.ScopeValue)},
			{Field: "weight", Old: jsonValue(cur.Weight)},
			{Field: "data", Old: schema.CanonicalJSON(cur.Data)},
		})
	})
}

// ConfigTarget is what config contexts match a CI on and render for it:
// its ID, tags, effective intended attributes, and for environment / site /
// role matching each attribute's effective value, intended over observed.
func ConfigTarget(c *CI) config.Target {
	t := config.Target{
		ID:       c.ID,
		Tags:     c.Tags,
		Match:    map[string]json.RawMessage{},
		Intended: map[string]config.Attr{},
	}
	for k, st := range c.Attributes {
		if st.Intended != nil {
			t.Intended[k] = config.Attr{Value: st.Intended.Value, Source: st.Intended.Source}
			t.Match[k] = st.Intended.Value
		} else if st.Observed != nil {
			t.Match[k] = st.Observed.Value
		}
	}
	return t
}

// ConfigSnapshot is everything needed to render configs, read in one
// consistent snapshot.
type ConfigSnapshot struct {
	Types    []schema.CIType
	CIs      []CI // with attributes, by name then type then id
	Contexts []config.Context
}

// SnapshotFilter selects the CIs of a ConfigSnapshot. Empty Types means
// every type whose schema sets x-ngcdb-inventory: true; IDs, if set,
// restricts to those CIs (any type). Relationships also loads each CI's
// links (LoadLinks).
type SnapshotFilter struct {
	Types         []string
	Statuses      []string
	IDs           []string
	Relationships bool
}

// ConfigSnapshot reads the CI types, the selected CIs with their attribute
// values, and every config context, in one repeatable-read transaction and a
// fixed number of queries, however many CIs there are.
func (s *Store) ConfigSnapshot(ctx context.Context, f SnapshotFilter) (ConfigSnapshot, error) {
	var snap ConfigSnapshot
	read := func(tx *Store) error {
		var err error
		if snap.Types, err = tx.ListCITypes(ctx); err != nil {
			return err
		}
		types := f.Types
		if len(types) == 0 && len(f.IDs) == 0 {
			for _, t := range snap.Types {
				if schema.InventoryHost(t.AttributeSchema) {
					types = append(types, t.Name)
				}
			}
			if len(types) == 0 {
				snap.CIs = []CI{}
				snap.Contexts, err = tx.ListConfigContexts(ctx, "")
				return err
			}
		}
		rows, err := tx.db.Query(ctx,
			`SELECT `+ciCols+` FROM ci
			  WHERE (cardinality($1::text[]) = 0 OR type = ANY ($1))
			    AND (cardinality($2::text[]) = 0 OR status = ANY ($2))
			    AND (cardinality($3::uuid[]) = 0 OR id = ANY ($3))
			  ORDER BY name, type, created_at, id`,
			nonNil(types), nonNil(f.Statuses), nonNil(f.IDs))
		if err != nil {
			return err
		}
		snap.CIs = []CI{}
		for rows.Next() {
			c, err := scanCIRow(rows)
			if err != nil {
				rows.Close()
				return err
			}
			snap.CIs = append(snap.CIs, c)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if err := tx.loadAttributes(ctx, snap.CIs); err != nil {
			return err
		}
		if f.Relationships {
			if err := tx.LoadLinks(ctx, snap.CIs); err != nil {
				return err
			}
		}
		snap.Contexts, err = tx.ListConfigContexts(ctx, "")
		return err
	}
	if _, inTx := s.db.(pgx.Tx); inTx {
		return snap, read(s)
	}
	err := pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly},
		func(tx pgx.Tx) error { return read(&Store{pool: s.pool, db: tx, schemas: s.schemas}) })
	return snap, err
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
