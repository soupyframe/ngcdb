// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/soupyframe/ngcdb/internal/schema"
)

// Known errors: a problem whose cause, workaround or solution
// is known, with the CIs it affects: the team's knowledge base. A typed table, never deleted (retired instead);
// every write is in change_log (entity known_error), its ci_ids the CIs it
// affected before and after, so a CI's history shows it being linked.

// EntityKnownError is the change_log entity of known errors.
const EntityKnownError = "known_error"

// Known error statuses: open (cause or fix still being found), workaround
// (one is known), fixed (the fix is in; kept for reference), retired (no
// longer relevant). Open and workaround are the active ones.
const (
	KEOpen       = "open"
	KEWorkaround = "workaround"
	KEFixed      = "fixed"
	KERetired    = "retired"
)

// KnownErrorStatuses lists the statuses in lifecycle order.
var KnownErrorStatuses = []string{KEOpen, KEWorkaround, KEFixed, KERetired}

// KnownErrorActive are the statuses of a known error still in effect.
var KnownErrorActive = []string{KEOpen, KEWorkaround}

// CIRef names a CI a record points to.
type CIRef struct {
	ID     string `json:"id"`
	Type   string `json:"type"`
	Name   string `json:"name"`
	Status string `json:"status"`
}

// KnownError is one known error. Ref ("KE-000012") is how people name it;
// ID is the API's key.
type KnownError struct {
	ID         string    `json:"id"`
	Ref        string    `json:"ref"`
	Title      string    `json:"title"`
	Status     string    `json:"status"`
	Symptoms   string    `json:"symptoms"`
	Cause      string    `json:"cause"`
	Workaround string    `json:"workaround"`
	Solution   string    `json:"solution"`
	ProblemRef string    `json:"problem_ref"`
	FixRef     string    `json:"fix_ref"`
	CIIDs      []string  `json:"ci_ids"`
	CIs        []CIRef   `json:"cis"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// KnownErrorInput creates a known error (title required) or patches one
// (nil fields are left alone; CIIDs replaces the whole list).
type KnownErrorInput struct {
	Title      *string   `json:"title"`
	Status     *string   `json:"status"`
	Symptoms   *string   `json:"symptoms"`
	Cause      *string   `json:"cause"`
	Workaround *string   `json:"workaround"`
	Solution   *string   `json:"solution"`
	ProblemRef *string   `json:"problem_ref"`
	FixRef     *string   `json:"fix_ref"`
	CIIDs      *[]string `json:"ci_ids"`
}

// KnownErrorFilter narrows ListKnownErrors; zero values mean no filter.
type KnownErrorFilter struct {
	Statuses []string
	CIID     string // affects this CI
	Query    string // in the ref, any text field or a reference, ignoring case
	Limit    int    // default 200, at most 1000
}

func knownErrorRef(n int64) string { return fmt.Sprintf("KE-%06d", n) }

func (k KnownError) fields() []field {
	return []field{{"title", k.Title}, {"status", k.Status}, {"symptoms", k.Symptoms}, {"cause", k.Cause},
		{"workaround", k.Workaround}, {"solution", k.Solution}, {"problem_ref", k.ProblemRef}, {"fix_ref", k.FixRef}, {"ci_ids", k.CIIDs}}
}

const knownErrorCols = `id, number, title, status, symptoms, cause, workaround, solution, problem_ref, fix_ref, ci_ids::text[], created_at, updated_at`

func scanKnownError(row pgx.Row) (KnownError, error) {
	var k KnownError
	var n int64
	err := row.Scan(&k.ID, &n, &k.Title, &k.Status, &k.Symptoms, &k.Cause, &k.Workaround, &k.Solution, &k.ProblemRef,
		&k.FixRef, &k.CIIDs, &k.CreatedAt, &k.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return k, ErrNotFound
	}
	k.Ref = knownErrorRef(n)
	if k.CIIDs == nil {
		k.CIIDs = []string{}
	}
	return k, err
}

// applyKnownError lays in over k and checks the result: a title, a known
// status, and CIs that exist (any status: a known error may name a
// retired CI). The CI list is kept sorted and without repeats, so the same
// set never shows as a change.
func (s *Store) applyKnownError(ctx context.Context, k *KnownError, in KnownErrorInput) error {
	set(&k.Title, in.Title)
	set(&k.Status, in.Status)
	set(&k.Symptoms, in.Symptoms)
	set(&k.Cause, in.Cause)
	set(&k.Workaround, in.Workaround)
	set(&k.Solution, in.Solution)
	set(&k.ProblemRef, in.ProblemRef)
	set(&k.FixRef, in.FixRef)
	k.Title = strings.TrimSpace(k.Title)
	k.ProblemRef = strings.TrimSpace(k.ProblemRef)
	k.FixRef = strings.TrimSpace(k.FixRef)
	var p schema.Problems
	if k.Title == "" {
		p = append(p, "title is required")
	}
	if !slices.Contains(KnownErrorStatuses, k.Status) {
		p = append(p, fmt.Sprintf("status must be one of %v", KnownErrorStatuses))
	}
	if in.CIIDs != nil {
		ids := make([]string, 0, len(*in.CIIDs))
		for _, id := range *in.CIIDs {
			id = strings.ToLower(strings.TrimSpace(id))
			if !uuidRE.MatchString(id) {
				p = append(p, fmt.Sprintf("ci_ids: %q is not a UUID", id))
				continue
			}
			ids = append(ids, id)
		}
		slices.Sort(ids)
		ids = slices.Compact(ids)
		if len(p) == 0 && len(ids) > 0 {
			var found []string
			rows, err := s.db.Query(ctx, `SELECT id::text FROM ci WHERE id = ANY ($1::uuid[])`, ids)
			if err != nil {
				return err
			}
			if found, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
				return err
			}
			for _, id := range ids {
				if !slices.Contains(found, id) {
					p = append(p, fmt.Sprintf("ci_ids: CI %s does not exist", id))
				}
			}
		}
		k.CIIDs = ids
	}
	if len(p) > 0 {
		return p
	}
	return nil
}

// CreateKnownError creates a known error. Status defaults to open.
func (s *Store) CreateKnownError(ctx context.Context, a Actor, in KnownErrorInput) (KnownError, error) {
	k := KnownError{Status: KEOpen, CIIDs: []string{}}
	err := s.InTx(ctx, func(tx *Store) error {
		if err := tx.applyKnownError(ctx, &k, in); err != nil {
			return err
		}
		var err error
		k, err = scanKnownError(tx.db.QueryRow(ctx,
			`INSERT INTO known_error (title, status, symptoms, cause, workaround, solution, problem_ref, fix_ref, ci_ids)
			 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9::uuid[]) RETURNING `+knownErrorCols,
			k.Title, k.Status, k.Symptoms, k.Cause, k.Workaround, k.Solution, k.ProblemRef, k.FixRef, k.CIIDs))
		if err != nil {
			return mapPgError(err)
		}
		diff := append([]FieldDiff{{Field: "ref", New: jsonValue(k.Ref)}}, recordDiff(nil, k.fields())...)
		return tx.logChange(ctx, a, EntityKnownError, k.ID, OpCreate, k.CIIDs, diff)
	})
	if err != nil {
		return KnownError{}, err
	}
	return k, s.nameKnownErrorCIs(ctx, []*KnownError{&k})
}

// GetKnownError returns one known error.
func (s *Store) GetKnownError(ctx context.Context, id string) (KnownError, error) {
	if !uuidRE.MatchString(id) {
		return KnownError{}, ErrNotFound
	}
	k, err := scanKnownError(s.db.QueryRow(ctx, `SELECT `+knownErrorCols+` FROM known_error WHERE id = $1`, id))
	if err != nil {
		return k, err
	}
	return k, s.nameKnownErrorCIs(ctx, []*KnownError{&k})
}

// ListKnownErrors returns known errors, newest first.
func (s *Store) ListKnownErrors(ctx context.Context, f KnownErrorFilter) ([]KnownError, error) {
	for _, st := range f.Statuses {
		if !slices.Contains(KnownErrorStatuses, st) {
			return nil, schema.Problems{fmt.Sprintf("status must be one of %v", KnownErrorStatuses)}
		}
	}
	if f.CIID != "" && !uuidRE.MatchString(f.CIID) {
		return nil, schema.Problems{fmt.Sprintf("ci %q is not a UUID", f.CIID)}
	}
	if f.Limit <= 0 || f.Limit > 1000 {
		f.Limit = 200
	}
	var ci *string
	if f.CIID != "" {
		ci = &f.CIID
	}
	q := strings.TrimSpace(f.Query)
	rows, err := s.db.Query(ctx,
		`SELECT `+knownErrorCols+` FROM known_error
		  WHERE (cardinality($1::text[]) = 0 OR status = ANY ($1))
		    AND ($2::uuid IS NULL OR ci_ids @> ARRAY[$2::uuid])
		    AND ($3 = '' OR concat_ws(chr(10), 'KE-' || lpad(number::text, 6, '0'), title, symptoms, cause, workaround,
		                              solution, problem_ref, fix_ref) ILIKE '%' || $3 || '%')
		  ORDER BY number DESC LIMIT $4`,
		f.Statuses, ci, likeEscape(q), f.Limit)
	if err != nil {
		return nil, err
	}
	out, err := collect(rows, scanKnownError)
	if err != nil {
		return nil, err
	}
	ptrs := make([]*KnownError, len(out))
	for i := range out {
		ptrs[i] = &out[i]
	}
	return out, s.nameKnownErrorCIs(ctx, ptrs)
}

// likeEscape escapes LIKE's wildcards in a search term.
func likeEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

// UpdateKnownError patches a known error.
func (s *Store) UpdateKnownError(ctx context.Context, a Actor, id string, in KnownErrorInput) (KnownError, error) {
	var k KnownError
	err := s.InTx(ctx, func(tx *Store) error {
		if !uuidRE.MatchString(id) {
			return ErrNotFound
		}
		old, err := scanKnownError(tx.db.QueryRow(ctx, `SELECT `+knownErrorCols+` FROM known_error WHERE id = $1 FOR UPDATE`, id))
		if err != nil {
			return err
		}
		k = old
		k.CIIDs = slices.Clone(old.CIIDs)
		if err := tx.applyKnownError(ctx, &k, in); err != nil {
			return err
		}
		diff := recordDiff(old.fields(), k.fields())
		if len(diff) == 0 {
			return nil
		}
		if k, err = scanKnownError(tx.db.QueryRow(ctx,
			`UPDATE known_error SET title = $2, status = $3, symptoms = $4, cause = $5, workaround = $6,
			        solution = $7, problem_ref = $8, fix_ref = $9, ci_ids = $10::uuid[], updated_at = now()
			  WHERE id = $1 RETURNING `+knownErrorCols,
			id, k.Title, k.Status, k.Symptoms, k.Cause, k.Workaround, k.Solution, k.ProblemRef, k.FixRef, k.CIIDs)); err != nil {
			return mapPgError(err)
		}
		touched := slices.Concat(old.CIIDs, k.CIIDs)
		slices.Sort(touched)
		return tx.logChange(ctx, a, EntityKnownError, id, OpUpdate, slices.Compact(touched), diff)
	})
	if err != nil {
		return KnownError{}, err
	}
	return k, s.nameKnownErrorCIs(ctx, []*KnownError{&k})
}

// nameKnownErrorCIs fills in each known error's CIs (type, name, status),
// in name order, with one query.
func (s *Store) nameKnownErrorCIs(ctx context.Context, kes []*KnownError) error {
	var ids []string
	for _, k := range kes {
		ids = append(ids, k.CIIDs...)
		k.CIs = []CIRef{}
	}
	if len(ids) == 0 {
		return nil
	}
	rows, err := s.db.Query(ctx, `SELECT id::text, type, name, status FROM ci WHERE id = ANY ($1::uuid[])`, ids)
	if err != nil {
		return err
	}
	refs, err := collect(rows, func(r pgx.Row) (CIRef, error) {
		var c CIRef
		return c, r.Scan(&c.ID, &c.Type, &c.Name, &c.Status)
	})
	if err != nil {
		return err
	}
	byID := map[string]CIRef{}
	for _, c := range refs {
		byID[c.ID] = c
	}
	for _, k := range kes {
		for _, id := range k.CIIDs {
			if c, ok := byID[id]; ok {
				k.CIs = append(k.CIs, c)
			}
		}
		slices.SortFunc(k.CIs, func(a, b CIRef) int { return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)) })
	}
	return nil
}
