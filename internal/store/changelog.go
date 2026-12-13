// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"encoding/json"
	"fmt"
	"time"
)

// Entities recorded in change_log.
const (
	EntityCIType           = "ci_type"
	EntityRelationshipType = "relationship_type"
	EntityCI               = "ci"
	EntityRelationship     = "relationship"
	EntityConfigContext    = "config_context"
	EntityAPIToken         = "api_token"
	EntityVLAN             = "vlan"
	EntityPrefix           = "ip_prefix"
	EntityIPAddress        = "ip_address"
	EntityPolicy           = "policy"
)

// Change operations.
const (
	OpCreate = "create"
	OpUpdate = "update"
	OpDelete = "delete"
)

// FieldDiff is one changed field. Old is absent on create, New on delete.
// Kind and Source are set for attribute values.
type FieldDiff struct {
	Field  string          `json:"field"`
	Kind   string          `json:"kind,omitempty"`
	Source string          `json:"source,omitempty"`
	Old    json.RawMessage `json:"old,omitempty"`
	New    json.RawMessage `json:"new,omitempty"`
}

// Change is one change_log row.
type Change struct {
	ID       int64       `json:"id"`
	At       time.Time   `json:"at"`
	Actor    string      `json:"actor"`
	Source   string      `json:"source"`
	Entity   string      `json:"entity"`
	EntityID string      `json:"entity_id"`
	Op       string      `json:"op"`
	CIIDs    []string    `json:"ci_ids"`
	Diff     []FieldDiff `json:"diff"`
}

// logChange appends one change_log row. Empty diffs on update are skipped so
// no-op writes leave no trace.
func (s *Store) logChange(ctx context.Context, a Actor, entity, entityID, op string, ciIDs []string, diff []FieldDiff) error {
	if op == OpUpdate && len(diff) == 0 {
		return nil
	}
	if diff == nil {
		diff = []FieldDiff{}
	}
	if ciIDs == nil {
		ciIDs = []string{}
	}
	d, err := json.Marshal(diff)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(ctx,
		`INSERT INTO change_log (actor, source, entity, entity_id, op, ci_ids, diff)
		 VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		a.Name, a.Source, entity, entityID, op, ciIDs, d)
	if err != nil {
		return fmt.Errorf("store: write change_log: %w", err)
	}
	return nil
}

// History returns the changes touching a CI (its own fields, its attribute
// values and its relationships), newest first.
func (s *Store) History(ctx context.Context, ciID string, limit int) ([]Change, error) {
	if limit <= 0 || limit > 1000 {
		limit = 100
	}
	rows, err := s.db.Query(ctx,
		`SELECT id, at, actor, source, entity, entity_id, op, ci_ids, diff
		   FROM change_log WHERE $1::uuid = ANY (ci_ids)
		  ORDER BY id DESC LIMIT $2`, ciID, limit)
	if err != nil {
		return nil, err
	}
	return scanChanges(rows)
}

// EntityHistory returns the changes for one entity (for example a CI type),
// newest first.
func (s *Store) EntityHistory(ctx context.Context, entity, entityID string, limit int) ([]Change, error) {
	if limit <= 0 || limit > 1000 {
		limit = 100
	}
	rows, err := s.db.Query(ctx,
		`SELECT id, at, actor, source, entity, entity_id, op, ci_ids, diff
		   FROM change_log WHERE entity = $1 AND entity_id = $2
		  ORDER BY id DESC LIMIT $3`, entity, entityID, limit)
	if err != nil {
		return nil, err
	}
	return scanChanges(rows)
}

type rowsScanner interface {
	Next() bool
	Scan(dest ...any) error
	Err() error
	Close()
}

func scanChanges(rows rowsScanner) ([]Change, error) {
	defer rows.Close()
	out := []Change{}
	for rows.Next() {
		var c Change
		var diff []byte
		if err := rows.Scan(&c.ID, &c.At, &c.Actor, &c.Source, &c.Entity, &c.EntityID, &c.Op, &c.CIIDs, &diff); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(diff, &c.Diff); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// jsonValue marshals v for a FieldDiff. Values here are plain strings,
// slices and raw JSON, so marshalling cannot fail in practice.
func jsonValue(v any) json.RawMessage {
	if raw, ok := v.(json.RawMessage); ok {
		return raw
	}
	b, err := json.Marshal(v)
	if err != nil {
		return json.RawMessage(`null`)
	}
	return b
}

// diffField appends a FieldDiff when old and new differ (compared as JSON).
func diffField(diff []FieldDiff, field string, old, new any) []FieldDiff {
	o, n := jsonValue(old), jsonValue(new)
	if string(o) == string(n) {
		return diff
	}
	return append(diff, FieldDiff{Field: field, Old: o, New: n})
}
