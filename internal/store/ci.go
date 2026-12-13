// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/soupyframe/ngcdb/internal/schema"
)

// CI lifecycle statuses.
const (
	StatusPlanned = "planned"
	StatusActive  = "active"
	StatusStale   = "stale"
	StatusRetired = "retired"
)

var statuses = []string{StatusPlanned, StatusActive, StatusStale, StatusRetired}

// AttributeValue is one stored value of one kind from one source.
type AttributeValue struct {
	Value     json.RawMessage `json:"value"`
	Source    string          `json:"source"`
	UpdatedAt time.Time       `json:"updated_at"`
}

// AttributeState is everything known about one attribute key of a CI. The
// effective value of each kind comes from the most trusted source that has
// one (the type's x-ngcdb-sources ranking), then the most recently updated;
// the other sources' values are listed in Other, in the same order.
type AttributeState struct {
	Intended *AttributeValue `json:"intended,omitempty"`
	Observed *AttributeValue `json:"observed,omitempty"`
	Other    []SourcedValue  `json:"other_sources,omitempty"`
}

// SourcedValue is a non-effective value, with its kind.
type SourcedValue struct {
	Kind schema.Kind `json:"kind"`
	AttributeValue
}

// CI is a configuration item with its attributes and drift.
type CI struct {
	ID         string                     `json:"id"`
	Type       string                     `json:"type"`
	Name       string                     `json:"name"`
	Status     string                     `json:"status"`
	Owner      string                     `json:"owner"`
	Tags       []string                   `json:"tags"`
	CreatedAt  time.Time                  `json:"created_at"`
	UpdatedAt  time.Time                  `json:"updated_at"`
	Attributes map[string]*AttributeState `json:"attributes"`
	Drift      []schema.Drift             `json:"drift"`

	// Relationships is filled only on request (LoadLinks): the CI's edges
	// by name, outgoing by relationship type, incoming by inverse name.
	Relationships map[string][]Link `json:"relationships,omitzero"`
	// Packages is filled only on request (LoadPackageVersions): the
	// versions installed of each package, by lower-cased name.
	Packages map[string][]string `json:"-"`
	// Seen is filled only on request (LoadSeen): when each ingest source
	// last reported the CI, in any of its scopes.
	Seen map[string]time.Time `json:"-"`

	// compiled is the type's schema, set with the attributes
	// (loadAttributes); filters and sorting ask it which keys hold
	// versions (x-ngcdb-compare: version).
	compiled *schema.Compiled
}

// isVersion reports whether the CI type's key holds versions.
func (c *CI) isVersion(key string) bool {
	return c.compiled != nil && c.compiled.IsVersion(key)
}

// Effective returns the effective values of one kind, keyed by attribute.
func (c *CI) Effective(kind schema.Kind) map[string]json.RawMessage {
	out := map[string]json.RawMessage{}
	for k, st := range c.Attributes {
		v := st.Intended
		if kind == schema.Observed {
			v = st.Observed
		}
		if v != nil {
			out[k] = v.Value
		}
	}
	return out
}

// NewCI is the input to CreateCI.
type NewCI struct {
	Type     string                     `json:"type"`
	Name     string                     `json:"name"`
	Status   string                     `json:"status"`
	Owner    string                     `json:"owner"`
	Tags     []string                   `json:"tags"`
	Intended map[string]json.RawMessage `json:"intended"`
	Observed map[string]json.RawMessage `json:"observed"`
}

// CIPatch is the input to UpdateCI; nil fields are left alone.
type CIPatch struct {
	Name   *string   `json:"name"`
	Status *string   `json:"status"`
	Owner  *string   `json:"owner"`
	Tags   *[]string `json:"tags"`
}

// CIFilter narrows ListCIs. Zero values mean no filter.
type CIFilter struct {
	Type   string
	Status string
	Name   string
	Tag    string
	Limit  int
	Offset int
}

const ciCols = `id, type, name, status, owner, tags, created_at, updated_at`

func scanCIRow(row pgx.Row) (CI, error) {
	var c CI
	err := row.Scan(&c.ID, &c.Type, &c.Name, &c.Status, &c.Owner, &c.Tags, &c.CreatedAt, &c.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, ErrNotFound
	}
	return c, err
}

func checkStatus(s string) error {
	if !slices.Contains(statuses, s) {
		return schema.Problems{fmt.Sprintf("status must be one of %v", statuses)}
	}
	return nil
}

// CreateCI creates a CI with optional initial intended and observed values.
func (s *Store) CreateCI(ctx context.Context, a Actor, in NewCI) (CI, error) {
	if in.Name == "" {
		return CI{}, schema.Problems{"name is required"}
	}
	if in.Status == "" {
		in.Status = StatusActive
	}
	if err := checkStatus(in.Status); err != nil {
		return CI{}, err
	}
	if in.Tags == nil {
		in.Tags = []string{}
	}
	var id string
	err := s.InTx(ctx, func(tx *Store) error {
		_, compiled, err := tx.compiledCIType(ctx, in.Type)
		if err != nil {
			return err
		}
		c, err := scanCIRow(tx.db.QueryRow(ctx,
			`INSERT INTO ci (type, name, status, owner, tags) VALUES ($1, $2, $3, $4, $5) RETURNING `+ciCols,
			in.Type, in.Name, in.Status, in.Owner, in.Tags))
		if err != nil {
			return mapPgError(err)
		}
		id = c.ID
		diff := []FieldDiff{
			{Field: "type", New: jsonValue(c.Type)},
			{Field: "name", New: jsonValue(c.Name)},
			{Field: "status", New: jsonValue(c.Status)},
			{Field: "owner", New: jsonValue(c.Owner)},
			{Field: "tags", New: jsonValue(c.Tags)},
		}
		for _, kv := range []struct {
			kind   schema.Kind
			values map[string]json.RawMessage
		}{{schema.Intended, in.Intended}, {schema.Observed, in.Observed}} {
			d, err := tx.writeAttributes(ctx, id, compiled, kv.kind, a.Source, kv.values)
			if err != nil {
				return err
			}
			diff = append(diff, d...)
		}
		return tx.logChange(ctx, a, EntityCI, id, OpCreate, []string{id}, diff)
	})
	if err != nil {
		return CI{}, err
	}
	return s.GetCI(ctx, id)
}

// writeAttributes validates and upserts values of one kind from one source,
// returning a diff for the values that actually changed. It does not log.
func (s *Store) writeAttributes(ctx context.Context, ciID string, compiled *schema.Compiled, kind schema.Kind, source string, values map[string]json.RawMessage) ([]FieldDiff, error) {
	var problems schema.Problems
	keys := make([]string, 0, len(values))
	for k := range values {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		if err := compiled.ValidateValue(k, kind, values[k]); err != nil {
			p, _ := schema.AsProblems(err)
			problems = append(problems, p...)
		}
	}
	if len(problems) > 0 {
		return nil, problems
	}

	var diff []FieldDiff
	for _, k := range keys {
		var old []byte
		err := s.db.QueryRow(ctx,
			`SELECT value FROM ci_attribute_value WHERE ci_id = $1 AND key = $2 AND kind = $3 AND source = $4`,
			ciID, k, string(kind), source).Scan(&old)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			old = nil
		case err != nil:
			return nil, err
		case schema.JSONEqual(old, values[k]):
			continue
		}
		if _, err := s.db.Exec(ctx,
			`INSERT INTO ci_attribute_value (ci_id, key, kind, source, value) VALUES ($1, $2, $3, $4, $5)
			 ON CONFLICT (ci_id, key, kind, source) DO UPDATE SET value = EXCLUDED.value, updated_at = now()`,
			ciID, k, string(kind), source, []byte(values[k])); err != nil {
			return nil, mapPgError(err)
		}
		fd := FieldDiff{Field: "attributes." + k, Kind: string(kind), Source: source, New: schema.CanonicalJSON(values[k])}
		if old != nil {
			fd.Old = old
		}
		diff = append(diff, fd)
	}
	return diff, nil
}

// SetAttributes writes values of one kind for a CI, with a.Source as the
// source. Unchanged values are skipped; it returns the keys that changed.
func (s *Store) SetAttributes(ctx context.Context, a Actor, ciID string, kind schema.Kind, values map[string]json.RawMessage) ([]string, error) {
	return s.setAttributes(ctx, a, ciID, kind, values, false, nil)
}

// ReplaceAttributes is SetAttributes that also removes a.Source's values of
// kind for keys not in values: afterwards this source holds exactly values.
// A snapshot ingest uses it, so a key a collector stops reporting no longer
// counts (and can't outrank a fresher source). Other sources' values are
// left alone, and so are this source's values for the keys in keep (keys
// the sender could not read this time). Removed keys are in the returned
// list and in change_log.
func (s *Store) ReplaceAttributes(ctx context.Context, a Actor, ciID string, kind schema.Kind, values map[string]json.RawMessage, keep []string) ([]string, error) {
	return s.setAttributes(ctx, a, ciID, kind, values, true, keep)
}

func (s *Store) setAttributes(ctx context.Context, a Actor, ciID string, kind schema.Kind, values map[string]json.RawMessage, replace bool, keep []string) ([]string, error) {
	if !kind.Valid() {
		return nil, schema.Problems{fmt.Sprintf("kind must be %q or %q", schema.Intended, schema.Observed)}
	}
	var changed []string
	err := s.InTx(ctx, func(tx *Store) error {
		c, err := scanCIRow(tx.db.QueryRow(ctx, `SELECT `+ciCols+` FROM ci WHERE id = $1 FOR NO KEY UPDATE`, ciID))
		if err != nil {
			return err
		}
		_, compiled, err := tx.compiledCIType(ctx, c.Type)
		if err != nil {
			return err
		}
		diff, err := tx.writeAttributes(ctx, ciID, compiled, kind, a.Source, values)
		if err != nil {
			return err
		}
		if replace {
			removed, err := tx.removeOtherAttributes(ctx, ciID, kind, a.Source, values, keep)
			if err != nil {
				return err
			}
			diff = append(diff, removed...)
		}
		if len(diff) == 0 {
			return nil
		}
		for _, d := range diff {
			changed = append(changed, d.Field[len("attributes."):])
		}
		if _, err := tx.db.Exec(ctx, `UPDATE ci SET updated_at = now() WHERE id = $1`, ciID); err != nil {
			return err
		}
		return tx.logChange(ctx, a, EntityCI, ciID, OpUpdate, []string{ciID}, diff)
	})
	return changed, err
}

// removeOtherAttributes deletes source's values of kind on ciID whose key
// is neither in values nor in keep, returning a diff entry per removed
// value, by key.
func (s *Store) removeOtherAttributes(ctx context.Context, ciID string, kind schema.Kind, source string, values map[string]json.RawMessage, keep []string) ([]FieldDiff, error) {
	keys := make([]string, 0, len(values)+len(keep))
	for k := range values {
		keys = append(keys, k)
	}
	keys = append(keys, keep...)
	rows, err := s.db.Query(ctx,
		`DELETE FROM ci_attribute_value
		  WHERE ci_id = $1 AND kind = $2 AND source = $3 AND NOT (key = ANY ($4::text[]))
		  RETURNING key, value`,
		ciID, string(kind), source, keys)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var diff []FieldDiff
	for rows.Next() {
		var key string
		var old []byte
		if err := rows.Scan(&key, &old); err != nil {
			return nil, err
		}
		diff = append(diff, FieldDiff{Field: "attributes." + key, Kind: string(kind), Source: source, Old: old})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	slices.SortFunc(diff, func(a, b FieldDiff) int { return strings.Compare(a.Field, b.Field) })
	return diff, nil
}

// DeleteAttribute removes one value (key, kind, a.Source) from a CI.
func (s *Store) DeleteAttribute(ctx context.Context, a Actor, ciID, key string, kind schema.Kind) error {
	return s.InTx(ctx, func(tx *Store) error {
		var old []byte
		err := tx.db.QueryRow(ctx,
			`DELETE FROM ci_attribute_value WHERE ci_id = $1 AND key = $2 AND kind = $3 AND source = $4 RETURNING value`,
			ciID, key, string(kind), a.Source).Scan(&old)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		return tx.logChange(ctx, a, EntityCI, ciID, OpUpdate, []string{ciID}, []FieldDiff{
			{Field: "attributes." + key, Kind: string(kind), Source: a.Source, Old: old},
		})
	})
}

// UpdateCI changes a CI's own fields.
func (s *Store) UpdateCI(ctx context.Context, a Actor, ciID string, p CIPatch) (CI, error) {
	if p.Status != nil {
		if err := checkStatus(*p.Status); err != nil {
			return CI{}, err
		}
	}
	if p.Name != nil && *p.Name == "" {
		return CI{}, schema.Problems{"name must not be empty"}
	}
	err := s.InTx(ctx, func(tx *Store) error {
		cur, err := scanCIRow(tx.db.QueryRow(ctx, `SELECT `+ciCols+` FROM ci WHERE id = $1 FOR NO KEY UPDATE`, ciID))
		if err != nil {
			return err
		}
		next := cur
		if p.Name != nil {
			next.Name = *p.Name
		}
		if p.Status != nil {
			next.Status = *p.Status
		}
		if p.Owner != nil {
			next.Owner = *p.Owner
		}
		if p.Tags != nil {
			next.Tags = *p.Tags
			if next.Tags == nil {
				next.Tags = []string{}
			}
		}
		var diff []FieldDiff
		diff = diffField(diff, "name", cur.Name, next.Name)
		diff = diffField(diff, "status", cur.Status, next.Status)
		diff = diffField(diff, "owner", cur.Owner, next.Owner)
		diff = diffField(diff, "tags", cur.Tags, next.Tags)
		if len(diff) == 0 {
			return nil
		}
		if _, err := tx.db.Exec(ctx,
			`UPDATE ci SET name = $2, status = $3, owner = $4, tags = $5, updated_at = now() WHERE id = $1`,
			ciID, next.Name, next.Status, next.Owner, next.Tags); err != nil {
			return mapPgError(err)
		}
		return tx.logChange(ctx, a, EntityCI, ciID, OpUpdate, []string{ciID}, diff)
	})
	if err != nil {
		return CI{}, err
	}
	return s.GetCI(ctx, ciID)
}

// GetCI returns one CI with its attributes and drift.
func (s *Store) GetCI(ctx context.Context, id string) (CI, error) {
	c, err := scanCIRow(s.db.QueryRow(ctx, `SELECT `+ciCols+` FROM ci WHERE id = $1`, id))
	if err != nil {
		return c, err
	}
	cis := []CI{c}
	if err := s.loadAttributes(ctx, cis); err != nil {
		return c, err
	}
	return cis[0], nil
}

// ListCIs returns CIs matching f, by type then name, with attributes.
func (s *Store) ListCIs(ctx context.Context, f CIFilter) ([]CI, error) {
	if f.Limit <= 0 || f.Limit > 5000 {
		f.Limit = 500
	}
	f.Offset = max(f.Offset, 0)
	rows, err := s.db.Query(ctx,
		`SELECT `+ciCols+` FROM ci
		  WHERE ($1 = '' OR type = $1) AND ($2 = '' OR status = $2) AND ($3 = '' OR name = $3)
		    AND ($4 = '' OR $4 = ANY (tags))
		  ORDER BY type, name, id LIMIT $5 OFFSET $6`,
		f.Type, f.Status, f.Name, f.Tag, f.Limit, f.Offset)
	if err != nil {
		return nil, err
	}
	cis := []CI{}
	for rows.Next() {
		c, err := scanCIRow(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		cis = append(cis, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return cis, s.loadAttributes(ctx, cis)
}

// loadAttributes fills Attributes and Drift for each CI in place.
func (s *Store) loadAttributes(ctx context.Context, cis []CI) error {
	if len(cis) == 0 {
		return nil
	}
	idx := make(map[string]int, len(cis))
	ids := make([]string, len(cis))
	for i := range cis {
		cis[i].Attributes = map[string]*AttributeState{}
		cis[i].Drift = []schema.Drift{}
		idx[cis[i].ID] = i
		ids[i] = cis[i].ID
	}
	// Newest first within each (key, kind); source precedence reorders below.
	rows, err := s.db.Query(ctx,
		`SELECT ci_id, key, kind, source, value, updated_at FROM ci_attribute_value
		  WHERE ci_id = ANY ($1::uuid[]) ORDER BY ci_id, key, kind, updated_at DESC, source`, ids)
	if err != nil {
		return err
	}
	defer rows.Close()
	type slotKey struct {
		ci   int
		key  string
		kind schema.Kind
	}
	values := map[slotKey][]AttributeValue{}
	var order []slotKey
	for rows.Next() {
		var ciID, key, kind string
		var v AttributeValue
		var raw []byte
		if err := rows.Scan(&ciID, &key, &kind, &v.Source, &raw, &v.UpdatedAt); err != nil {
			return err
		}
		v.Value = raw
		sk := slotKey{idx[ciID], key, schema.Kind(kind)}
		if _, ok := values[sk]; !ok {
			order = append(order, sk)
		}
		values[sk] = append(values[sk], v)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows.Close()

	compiled := map[string]*schema.Compiled{}
	for i := range cis {
		if _, ok := compiled[cis[i].Type]; ok {
			continue
		}
		_, comp, err := s.compiledCIType(ctx, cis[i].Type)
		if err != nil {
			return err
		}
		compiled[cis[i].Type] = comp
	}

	// The effective value of each kind comes from the most trusted source
	// (the type's x-ngcdb-sources), then the most recently updated.
	for _, sk := range order {
		c := &cis[sk.ci]
		comp := compiled[c.Type]
		vs := values[sk]
		slices.SortStableFunc(vs, func(a, b AttributeValue) int {
			return comp.SourceRank(sk.key, a.Source) - comp.SourceRank(sk.key, b.Source)
		})
		st := c.Attributes[sk.key]
		if st == nil {
			st = &AttributeState{}
			c.Attributes[sk.key] = st
		}
		if sk.kind == schema.Observed {
			st.Observed = &vs[0]
		} else {
			st.Intended = &vs[0]
		}
		for _, v := range vs[1:] {
			st.Other = append(st.Other, SourcedValue{Kind: sk.kind, AttributeValue: v})
		}
	}

	for i := range cis {
		c := &cis[i]
		comp := compiled[c.Type]
		c.compiled = comp
		if d := comp.Drift(c.Effective(schema.Intended), c.Effective(schema.Observed)); d != nil {
			c.Drift = d
		}
	}
	return nil
}

// FindCIByIdentity returns the ID of a CI of type typ whose identity key
// equals value. The pseudo-key "name" matches ci.name; any other key matches
// a stored attribute value of either kind. Non-retired, older CIs win. The
// attribute lookup goes through the (key, md5(value)) index, which has no
// size limit, and then compares the value itself.
func (s *Store) FindCIByIdentity(ctx context.Context, typ, key string, value json.RawMessage) (string, error) {
	var id string
	var err error
	if key == schema.IdentityName {
		var name string
		if json.Unmarshal(value, &name) != nil {
			return "", schema.Problems{"identity \"name\" must be a string"}
		}
		err = s.db.QueryRow(ctx,
			`SELECT id FROM ci WHERE type = $1 AND name = $2
			  ORDER BY status = 'retired', created_at, id LIMIT 1`, typ, name).Scan(&id)
	} else {
		err = s.db.QueryRow(ctx,
			`SELECT ci.id FROM ci_attribute_value v JOIN ci ON ci.id = v.ci_id
			  WHERE ci.type = $1 AND v.key = $2
			    AND md5(v.value::text) = md5(($3::jsonb)::text) AND v.value = $3::jsonb
			  ORDER BY ci.status = 'retired', ci.created_at, ci.id LIMIT 1`,
			typ, key, []byte(value)).Scan(&id)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	return id, err
}
