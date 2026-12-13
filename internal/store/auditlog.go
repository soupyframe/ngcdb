// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// AuditEntities are the entities change_log records (its check constraint).
var AuditEntities = []string{
	EntityCI, EntityRelationship, EntityCIType, EntityRelationshipType, EntityConfigContext, EntityPolicy,
	EntityVLAN, EntityPrefix, EntityIPAddress, EntityIPRange, EntityKnownError, EntityChangeRequest, EntityDismissal, EntitySeenAddress, EntityAPIToken, EntityAppUser, EntitySession,
}

// AdminEntities are the entities whose history says who may do what, or who
// people are: only the admin scope may read it.
var AdminEntities = []string{EntityAPIToken, EntityAppUser, EntitySession}

// Ops are the operations change_log records.
var Ops = []string{OpCreate, OpUpdate, OpDelete}

// AuditQuery selects change_log rows, newest first. Empty fields select all.
type AuditQuery struct {
	Entities []string  // any of these
	Hide     []string  // none of these (what the asker may not see)
	EntityID string    // one object; needs exactly one entity
	Actors   []string  // any of these, as stored ("user:alice", "token:proxmox")
	Ops      []string  // any of these
	Sources  []string  // any of these
	Since    time.Time // zero: no lower bound
	Until    time.Time // exclusive; zero: no upper bound
	Before   int64     // only rows with a smaller id (the page before's Next); 0: from the newest
	Limit    int       // default DefaultAuditLimit, at most MaxAuditLimit

	// How the search is cut up; zero takes the defaults, and a negative
	// budget is spent after one range of ids.
	chunk  int64
	budget time.Duration
}

// DefaultAuditLimit is how many rows a page of the audit log has.
const DefaultAuditLimit = 100

// MaxAuditLimit is the most rows one page may have.
const MaxAuditLimit = 500

// The audit log filters on columns that have no index (actor, source, op),
// so it searches back through the primary key in ranges of ids, each bigger
// than the last, until it has a page or has looked for auditBudget. The
// page then says how far it got, and the next one carries on from there.
const (
	auditChunk    int64 = 20_000
	auditChunkMax int64 = 500_000
	auditBudget         = 2 * time.Second
)

// auditClockSlack widens the id range a time window is turned into: ids and
// times are given out together, but a clock can be set back.
const auditClockSlack = 10 * time.Minute

// AuditObject is something a page's changes are about or mention, by name.
type AuditObject struct {
	Entity string `json:"entity"`
	ID     string `json:"id"`
	// Name is its present name, or its last one if it is gone; "" if
	// nothing says (a purged session). A VLAN's is "20 servers (dc1)", a person's
	// or session's the handle.
	Name string `json:"name"`
	Type string `json:"type,omitempty"` // a CI's or relationship's type
	From string `json:"from,omitempty"` // a relationship's ends: CI ids
	To   string `json:"to,omitempty"`
	Gone bool   `json:"gone"`
}

// AuditPage is one page of the audit log (GET /api/audit-log).
type AuditPage struct {
	Changes []Change `json:"changes"`
	// Objects names what the changes are about, the CIs they touch and the
	// VLANs their diffs mention, each once.
	Objects []AuditObject `json:"objects"`
	// Next continues the list (before=Next); nil at its end.
	Next *int64 `json:"next"`
	// SearchedTo is set when the search stopped before it had a page: the
	// changes since then have been looked through, older ones have not.
	SearchedTo *time.Time `json:"searched_to,omitempty"`
	// Hidden are the entities left out because the asker may not see them.
	Hidden []string `json:"hidden"`
}

// AuditLog returns one page of change_log, newest first, paged by id, in one
// read-only snapshot.
func (s *Store) AuditLog(ctx context.Context, q AuditQuery) (AuditPage, error) {
	if q.Limit <= 0 {
		q.Limit = DefaultAuditLimit
	}
	q.Limit = min(q.Limit, MaxAuditLimit)
	if q.chunk <= 0 {
		q.chunk = auditChunk
	}
	if q.budget == 0 {
		q.budget = auditBudget
	}
	page := AuditPage{Changes: []Change{}, Objects: []AuditObject{}, Hidden: []string{}}
	for _, e := range q.Hide {
		if len(q.Entities) == 0 || slices.Contains(q.Entities, e) {
			page.Hidden = append(page.Hidden, e)
		}
	}
	err := s.readSnapshot(ctx, func(tx *Store) error {
		if err := tx.auditChanges(ctx, q, &page); err != nil {
			return err
		}
		var err error
		page.Objects, err = tx.auditObjects(ctx, page.Changes)
		return err
	})
	return page, err
}

// auditChanges finds the page's rows and where the next page starts.
func (s *Store) auditChanges(ctx context.Context, q AuditQuery, page *AuditPage) error {
	// lo and hi bound the ids still to look at: lo <= id < hi.
	var first, last *int64
	if err := s.db.QueryRow(ctx, `SELECT min(id), max(id) FROM change_log`).Scan(&first, &last); err != nil {
		return err
	}
	if first == nil {
		return nil
	}
	lo, hi := *first, *last+1
	if q.Before > 0 {
		hi = min(hi, q.Before)
	}
	if !q.Until.IsZero() {
		id, err := s.auditIDAt(ctx, lo, hi, q.Until.Add(auditClockSlack))
		if err != nil {
			return err
		}
		hi = id
	}
	if !q.Since.IsZero() {
		id, err := s.auditIDAt(ctx, lo, hi, q.Since.Add(-auditClockSlack))
		if err != nil {
			return err
		}
		lo = id
	}

	where, args := q.where()
	sql := `SELECT id, at, actor, source, entity, entity_id, op, ci_ids, diff FROM change_log
	  WHERE id >= $1 AND id < $2` + where + ` ORDER BY id DESC LIMIT $3`
	chunk := q.chunk
	if q.EntityID != "" {
		chunk = hi - lo // one object's rows: change_log_entity_idx finds them
	}
	start := time.Now()
	for hi > lo {
		from := max(lo, hi-chunk)
		// Planned afresh with the values (CacheDescribe): how common an
		// entity or actor is decides which index is the right one.
		rows, err := s.db.Query(ctx, sql, append([]any{pgx.QueryExecModeCacheDescribe, from, hi, q.Limit + 1 - len(page.Changes)}, args...)...)
		if err != nil {
			return err
		}
		got, err := scanChanges(rows)
		if err != nil {
			return err
		}
		page.Changes = append(page.Changes, got...)
		if len(page.Changes) > q.Limit {
			page.Changes = page.Changes[:q.Limit]
			page.Next = &page.Changes[q.Limit-1].ID
			return nil
		}
		hi = from
		if hi > lo && time.Since(start) >= q.budget {
			var at time.Time
			if err := s.db.QueryRow(ctx, `SELECT at FROM change_log WHERE id >= $1 ORDER BY id LIMIT 1`, hi).Scan(&at); err != nil {
				return err
			}
			page.Next, page.SearchedTo = &hi, &at
			return nil
		}
		chunk = min(chunk*4, max(chunk, auditChunkMax))
	}
	return nil
}

// where is the query's conditions, with arguments from $4 on. The time
// window is checked row by row too, as its id range is a little wide.
func (q AuditQuery) where() (string, []any) {
	var sb strings.Builder
	var args []any
	add := func(cond string, v any) {
		args = append(args, v)
		sb.WriteString(" AND " + strings.ReplaceAll(cond, "?", "$"+strconv.Itoa(len(args)+3)))
	}
	anyOf := func(col string, vs []string) {
		switch len(vs) {
		case 0:
		case 1:
			add(col+" = ?", vs[0])
		default:
			add(col+" = ANY (?)", vs)
		}
	}
	anyOf("entity", q.Entities)
	if len(q.Hide) > 0 {
		add("entity <> ALL (?)", q.Hide)
	}
	if q.EntityID != "" {
		add("entity_id = ?", q.EntityID)
	}
	anyOf("actor", q.Actors)
	anyOf("op", q.Ops)
	anyOf("source", q.Sources)
	if !q.Since.IsZero() {
		add("at >= ?", q.Since)
	}
	if !q.Until.IsZero() {
		add("at < ?", q.Until)
	}
	return sb.String(), args
}

// auditIDAt is the smallest id in [lo, hi] whose row (or the first after
// it) was written at t or later: a binary search on the primary key, so a
// time window costs some twenty lookups instead of an index on at.
func (s *Store) auditIDAt(ctx context.Context, lo, hi int64, t time.Time) (int64, error) {
	for lo < hi {
		mid := lo + (hi-lo)/2
		var id int64
		var at time.Time
		err := s.db.QueryRow(ctx, `SELECT id, at FROM change_log WHERE id >= $1 ORDER BY id LIMIT 1`, mid).Scan(&id, &at)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			hi = mid
		case err != nil:
			return 0, err
		case at.Before(t):
			lo = id + 1
		default:
			hi = mid
		}
	}
	return min(lo, hi), nil
}

// auditObjects names what the changes are about, the CIs they touch and the
// VLANs their diffs mention: from the tables, else (an object that is gone)
// from its last create or delete row.
func (s *Store) auditObjects(ctx context.Context, changes []Change) ([]AuditObject, error) {
	want := map[string][]string{} // entity → ids, each once
	seen := map[string]bool{}
	need := func(entity, id string) {
		if key := entity + "/" + id; id != "" && !seen[key] {
			seen[key] = true
			want[entity] = append(want[entity], id)
		}
	}
	for _, c := range changes {
		need(c.Entity, c.EntityID)
		for _, id := range c.CIIDs {
			need(EntityCI, id)
		}
		for _, d := range c.Diff {
			if d.Field != "vlan_id" {
				continue
			}
			for _, raw := range []json.RawMessage{d.Old, d.New} {
				var id string
				if json.Unmarshal(raw, &id) == nil {
					need(EntityVLAN, id)
				}
			}
		}
	}

	out := []AuditObject{}
	found := map[string]bool{}
	for _, entity := range AuditEntities {
		ids := want[entity]
		if len(ids) == 0 {
			continue
		}
		rows, err := s.db.Query(ctx, auditNames[entity], ids)
		if err != nil {
			return nil, fmt.Errorf("store: name %s: %w", entity, err)
		}
		objs, err := collect(rows, func(r pgx.Row) (AuditObject, error) {
			o := AuditObject{Entity: entity}
			return o, r.Scan(&o.ID, &o.Name, &o.Type, &o.From, &o.To)
		})
		if err != nil {
			return nil, fmt.Errorf("store: name %s: %w", entity, err)
		}
		for _, o := range objs {
			found[entity+"/"+o.ID] = true
		}
		out = append(out, objs...)

		gone := slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return found[entity+"/"+id] })
		if len(gone) == 0 {
			continue
		}
		last, err := s.lastDefinitions(ctx, entity, gone)
		if err != nil {
			return nil, err
		}
		for _, id := range gone {
			o := AuditObject{Entity: entity, ID: id, Gone: true}
			o.describe(last[id])
			out = append(out, o)
		}
	}
	// A gone relationship's ends are CIs its changes touch, so named above.
	return out, nil
}

// auditNames read an entity's rows by id ($1, text[]): id, name, type, from,
// to. The ids are compared as uuid so the primary keys serve.
var auditNames = map[string]string{
	EntityCI: `SELECT id::text, name, type, '', '' FROM ci WHERE id = ANY ($1::uuid[])`,
	EntityRelationship: `SELECT id::text, '', type, from_ci::text, to_ci::text FROM relationship
	  WHERE id = ANY ($1::uuid[])`,
	EntityCIType:           `SELECT name, name, '', '', '' FROM ci_type WHERE name = ANY ($1)`,
	EntityRelationshipType: `SELECT name, name, '', '', '' FROM relationship_type WHERE name = ANY ($1)`,
	EntityConfigContext:    `SELECT id::text, name, '', '', '' FROM config_context WHERE id = ANY ($1::uuid[])`,
	EntityPolicy:           `SELECT id::text, name, '', '', '' FROM policy WHERE id = ANY ($1::uuid[])`,
	EntityVLAN:             `SELECT id::text, vid || ' ' || name || CASE WHEN site = '' THEN '' ELSE ' (' || site || ')' END, '', '', '' FROM vlan WHERE id = ANY ($1::uuid[])`,
	EntityPrefix:           `SELECT id::text, prefix::text, '', '', '' FROM ip_prefix WHERE id = ANY ($1::uuid[])`,
	EntityIPAddress:        `SELECT id::text, host(address), '', '', '' FROM ip_address WHERE id = ANY ($1::uuid[])`,
	EntityIPRange:          `SELECT id::text, host(start_address) || '-' || host(end_address), '', '', '' FROM ip_range WHERE id = ANY ($1::uuid[])`,
	EntityKnownError:       `SELECT id::text, 'KE-' || lpad(number::text, 6, '0') || ' ' || title, '', '', '' FROM known_error WHERE id = ANY ($1::uuid[])`,
	EntityChangeRequest:    `SELECT id::text, 'CR-' || lpad(number::text, 6, '0') || ' ' || title, '', '', '' FROM change_request WHERE id = ANY ($1::uuid[])`,
	EntityDismissal:        `SELECT id::text, queue || ': ' || key, '', '', '' FROM dismissal WHERE id = ANY ($1::uuid[])`,
	EntitySeenAddress:      `SELECT id::text, host(address) || ' (' || source || ')', '', '', '' FROM seen_address WHERE id = ANY ($1::uuid[])`,
	EntityAPIToken:         `SELECT id::text, name, '', '', '' FROM api_token WHERE id = ANY ($1::uuid[])`,
	EntityAppUser:          `SELECT id::text, handle, '', '', '' FROM app_user WHERE id = ANY ($1::uuid[])`,
	EntitySession: `SELECT s.id::text, u.handle, '', '', '' FROM session s JOIN app_user u ON u.id = s.user_id
	  WHERE s.id = ANY ($1::uuid[])`,
}

// lastDefinitions are the fields each object's last create or delete row
// holds: what it was, for one that is gone.
func (s *Store) lastDefinitions(ctx context.Context, entity string, ids []string) (map[string]map[string]json.RawMessage, error) {
	rows, err := s.db.Query(ctx,
		`SELECT DISTINCT ON (entity_id) entity_id, diff FROM change_log
		  WHERE entity = $1 AND entity_id = ANY ($2) AND op <> $3
		  ORDER BY entity_id, id DESC`, entity, ids, OpUpdate)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]map[string]json.RawMessage{}
	for rows.Next() {
		var id string
		var raw []byte
		var diff []FieldDiff
		if err := rows.Scan(&id, &raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &diff); err != nil {
			return nil, err
		}
		fields := map[string]json.RawMessage{}
		for _, d := range diff {
			fields[d.Field] = d.New
			if d.Old != nil {
				fields[d.Field] = d.Old
			}
		}
		out[id] = fields
	}
	return out, rows.Err()
}

// describe fills in a gone object from its last definition (nil: none).
func (o *AuditObject) describe(def map[string]json.RawMessage) {
	text := func(field string) string {
		var v any
		if json.Unmarshal(def[field], &v) != nil || v == nil {
			return ""
		}
		return fmt.Sprint(v)
	}
	switch o.Entity {
	case EntityCIType, EntityRelationshipType:
		o.Name = o.ID
	case EntityRelationship:
		o.Type, o.From, o.To = text("type"), text("from_ci"), text("to_ci")
	case EntityVLAN:
		o.Name = strings.TrimSpace(text("vid") + " " + text("name"))
		if site := text("site"); site != "" {
			o.Name += " (" + site + ")"
		}
	case EntityPrefix:
		o.Name = text("prefix")
	case EntityIPAddress:
		o.Name = text("address")
	case EntityIPRange:
		o.Name = text("start_address") + "-" + text("end_address")
	case EntityAppUser:
		o.Name = text("handle")
	case EntityDismissal:
		o.Name = text("queue") + ": " + text("key")
	case EntitySeenAddress:
		o.Name = text("address") + " (" + text("source") + ")"
	default:
		o.Name = text("name")
	}
}
