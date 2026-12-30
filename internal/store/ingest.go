// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/soupyframe/ngcdb/ingest"
)

// LockIngestScope serialises ingest runs for one (source, scope): it takes a
// transaction-scoped advisory lock, so a second run for the same pair waits
// until the first commits or rolls back, then sees the CIs it created. Call
// it first in the run's transaction. Runs for other pairs are not blocked
// (a hash collision only makes two pairs wait for each other).
func (s *Store) LockIngestScope(ctx context.Context, source, scopeKey string) error {
	_, err := s.db.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`,
		"ingest|"+source+"|"+scopeKey) // a source name never contains "|"
	return err
}

// IdentityLock names one identity value of one CI type: the thing two
// ingest runs must not both create a CI for.
type IdentityLock struct {
	Type  string
	Key   string // an identity key, or the pseudo-key "name"
	Value json.RawMessage
}

// LockIdentities takes a transaction-scoped advisory lock on each identity
// value, so runs from different sources (which LockIngestScope doesn't
// serialise) can't both create a CI for the same machine: the second waits
// until the first commits, then finds its CI.
//
// All of a run's locks must be taken in one call, before it writes anything.
// They are taken in hash order, so two runs that want overlapping sets can't
// deadlock on each other. Values are canonicalised by jsonb, as identity
// matching does; a hash collision only makes two values wait for each other.
func (s *Store) LockIdentities(ctx context.Context, locks []IdentityLock) error {
	if len(locks) == 0 {
		return nil
	}
	types := make([]string, len(locks))
	keys := make([]string, len(locks))
	values := make([]string, len(locks))
	for i, l := range locks {
		types[i], keys[i], values[i] = l.Type, l.Key, string(l.Value)
	}
	// The subquery's sort fixes the order the outer query takes the locks in.
	_, err := s.db.Exec(ctx, `
		SELECT pg_advisory_xact_lock(h) FROM (
		  SELECT DISTINCT hashtextextended('identity|' || t || '|' || k || '|' || (v::jsonb)::text, 0) AS h
		    FROM unnest($1::text[], $2::text[], $3::text[]) AS u(t, k, v)
		   ORDER BY h) AS ordered`,
		types, keys, values)
	return err
}

// LockCIs locks the rows of the given CIs until the transaction ends, in id
// order. An ingest run calls it once, before it writes, for every CI its
// items matched: each item's writes lock its CI anyway, and two runs that
// report some of the same CIs in different orders (two sources, or one
// request listing them differently) would otherwise each hold a CI the other
// waits for. Taken in one order, the second run just waits for the first.
// Empty and repeated IDs are skipped.
func (s *Store) LockCIs(ctx context.Context, ids []string) error {
	ids = slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return id == "" })
	slices.Sort(ids)
	ids = slices.Compact(ids)
	if len(ids) == 0 {
		return nil
	}
	_, err := s.ciRows(ctx, ids, true)
	return err
}

// IsDeadlock reports whether err is PostgreSQL choosing this transaction as
// the victim of a deadlock (SQLSTATE 40P01). The transaction is rolled back
// and can be run again.
func IsDeadlock(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "40P01"
}

// Ingest run statuses.
const (
	RunRunning   = "running"   // started, not finished (or the server stopped mid-run)
	RunSucceeded = "succeeded" // every item and edge written
	RunPartial   = "partial"   // committed, but some items or edges failed
	RunFailed    = "failed"    // rolled back as a whole; Error says why
)

// IngestRun is one ingest_run row.
type IngestRun struct {
	ID         string          `json:"id"`
	Source     string          `json:"source"`
	Actor      string          `json:"actor"`
	Mode       string          `json:"mode"`
	Scope      json.RawMessage `json:"scope"`
	Status     string          `json:"status"`
	StartedAt  time.Time       `json:"started_at"`
	FinishedAt *time.Time      `json:"finished_at,omitempty"`
	Counts     json.RawMessage `json:"counts"`
	Errors     json.RawMessage `json:"errors"`
	// Unresolved lists the run's edges by address that found no single
	// target (ingest.Unresolved): its unknown dependencies.
	Unresolved json.RawMessage `json:"unresolved"`
	Error      string          `json:"error,omitempty"`
}

// IngestRunFilter narrows ListIngestRuns. Empty fields match everything.
type IngestRunFilter struct {
	Source string
	Status string
	Limit  int
	Offset int
}

// StartIngestRun records the start of an ingest run (status running) and
// returns its ID. Call it outside the run's transaction, so the row survives
// a rollback and FailIngestRun can mark it.
func (s *Store) StartIngestRun(ctx context.Context, source, actor, mode, scopeKey string, scope json.RawMessage) (string, error) {
	var id string
	err := s.db.QueryRow(ctx,
		`INSERT INTO ingest_run (source, actor, mode, scope_key, scope) VALUES ($1, $2, $3, $4, $5) RETURNING id`,
		source, actor, mode, scopeKey, []byte(scope)).Scan(&id)
	return id, err
}

// FinishIngestRun stores a run's counts and errors and sets its status to
// succeeded, or partial if there are errors. Call it inside the run's
// transaction, so the outcome commits with the writes.
func (s *Store) FinishIngestRun(ctx context.Context, runID string, counts any, errs []ingest.ItemError, unresolved []ingest.Unresolved) error {
	status := RunSucceeded
	if len(errs) > 0 {
		status = RunPartial
	}
	if err := s.endIngestRun(ctx, runID, status, counts, errs, nil); err != nil {
		return err
	}
	if len(unresolved) == 0 {
		return nil
	}
	u, err := json.Marshal(unresolved)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(ctx, `UPDATE ingest_run SET unresolved = $2 WHERE id = $1`, runID, u)
	return err
}

// FailIngestRun marks a run failed after its transaction rolled back.
func (s *Store) FailIngestRun(ctx context.Context, runID string, counts any, cause error) error {
	msg := cause.Error()
	return s.endIngestRun(ctx, runID, RunFailed, counts, []ingest.ItemError{}, &msg)
}

func (s *Store) endIngestRun(ctx context.Context, runID, status string, counts any, errs []ingest.ItemError, msg *string) error {
	c, err := json.Marshal(counts)
	if err != nil {
		return err
	}
	if errs == nil {
		errs = []ingest.ItemError{}
	}
	e, err := json.Marshal(errs)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(ctx,
		`UPDATE ingest_run SET finished_at = now(), status = $2, counts = $3, errors = $4, error = $5 WHERE id = $1`,
		runID, status, c, e, msg)
	return err
}

const ingestRunCols = `id, source, actor, mode, scope, status, started_at, finished_at, counts, errors, unresolved, coalesce(error, '')`

func scanIngestRun(row pgx.Row) (IngestRun, error) {
	var r IngestRun
	var scope, counts, errs, unresolved []byte
	err := row.Scan(&r.ID, &r.Source, &r.Actor, &r.Mode, &scope, &r.Status, &r.StartedAt, &r.FinishedAt, &counts, &errs, &unresolved, &r.Error)
	r.Scope, r.Counts, r.Errors, r.Unresolved = scope, counts, errs, unresolved
	return r, err
}

// GetIngestRun returns one run.
func (s *Store) GetIngestRun(ctx context.Context, id string) (IngestRun, error) {
	r, err := scanIngestRun(s.db.QueryRow(ctx, `SELECT `+ingestRunCols+` FROM ingest_run WHERE id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return IngestRun{}, ErrNotFound
	}
	return r, err
}

// ListIngestRuns returns runs matching f, newest first.
func (s *Store) ListIngestRuns(ctx context.Context, f IngestRunFilter) ([]IngestRun, error) {
	if f.Limit <= 0 || f.Limit > 1000 {
		f.Limit = 100
	}
	f.Offset = max(f.Offset, 0)
	rows, err := s.db.Query(ctx,
		`SELECT `+ingestRunCols+` FROM ingest_run
		  WHERE ($1 = '' OR source = $1) AND ($2 = '' OR status = $2)
		  ORDER BY started_at DESC, id LIMIT $3 OFFSET $4`,
		f.Source, f.Status, f.Limit, f.Offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	runs := []IngestRun{}
	for rows.Next() {
		r, err := scanIngestRun(rows)
		if err != nil {
			return nil, err
		}
		runs = append(runs, r)
	}
	return runs, rows.Err()
}

// MarkPresent records that a (source, scope) run reported ciID.
func (s *Store) MarkPresent(ctx context.Context, source, scopeKey, ciID, runID string) error {
	_, err := s.db.Exec(ctx,
		`INSERT INTO ingest_presence (source, scope_key, ci_id, last_run_id) VALUES ($1, $2, $3, $4)
		 ON CONFLICT (source, scope_key, ci_id)
		 DO UPDATE SET last_run_id = EXCLUDED.last_run_id, last_seen = now(), missed_runs = 0`,
		source, scopeKey, ciID, runID)
	return err
}

// HeldElsewhere returns, for those of ciIDs that another scope of source
// reports, the scope (as ingest_presence keys it) that holds each one: a
// scope that has reported the CI and still has an active ingest token. A
// host's token may not write the CIs another host's token reports.
// Revoking the other token (to enrol a renamed host again) frees them.
func (s *Store) HeldElsewhere(ctx context.Context, source, scopeKey string, ciIDs []string) (map[string]string, error) {
	held := map[string]string{}
	if len(ciIDs) == 0 {
		return held, nil
	}
	rows, err := s.db.Query(ctx,
		`SELECT DISTINCT ON (p.ci_id) p.ci_id::text, p.scope_key FROM ingest_presence p
		  WHERE p.source = $1 AND p.scope_key <> $2 AND p.ci_id = ANY ($3::uuid[])
		    AND EXISTS (SELECT 1 FROM api_token t
		                 WHERE t.ingest_source = p.source AND t.ingest_scope = p.scope_key::jsonb
		                   AND t.scopes = '{ingest}' AND t.revoked_at IS NULL
		                   AND (t.expires_at IS NULL OR t.expires_at > now()))
		  ORDER BY p.ci_id, p.last_seen DESC`,
		source, scopeKey, ciIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, scope string
		if err := rows.Scan(&id, &scope); err != nil {
			return nil, err
		}
		held[id] = scope
	}
	return held, rows.Err()
}

// LoadSeen fills each CI's Seen: when each ingest source last reported
// it, the latest over the source's scopes (seen.<source> filters). One
// query for all the CIs.
func (s *Store) LoadSeen(ctx context.Context, cis []CI) error {
	if len(cis) == 0 {
		return nil
	}
	idx := make(map[string]int, len(cis))
	ids := make([]string, len(cis))
	for i := range cis {
		cis[i].Seen = map[string]time.Time{}
		idx[cis[i].ID] = i
		ids[i] = cis[i].ID
	}
	rows, err := s.db.Query(ctx,
		`SELECT ci_id, source, max(last_seen) FROM ingest_presence
		  WHERE ci_id = ANY ($1::uuid[]) GROUP BY ci_id, source`, ids)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id, source string
		var at time.Time
		if err := rows.Scan(&id, &source, &at); err != nil {
			return err
		}
		cis[idx[id]].Seen[source] = at
	}
	return rows.Err()
}

// Missing increments missed_runs for every CI this (source, scope) reported
// before but not in runID, and returns the IDs whose missed_runs reached
// threshold and that are still active (the ones to mark stale), unless
// another (source, scope) still reports the CI (its missed_runs is under
// threshold and it reported the CI within quietAfter): a CI goes stale only
// when every source that saw it has stopped, so two sources don't stale and
// revive it in turn. The time matters for a source that ends with the CI,
// such as the agent on a removed host: it sends no further snapshot to miss
// the CI in, so its missed_runs stays 0 for good. quietAfter <= 0 lets such
// a source hold the CI forever.
func (s *Store) Missing(ctx context.Context, source, scopeKey, runID string, threshold int, quietAfter time.Duration) ([]string, error) {
	rows, err := s.db.Query(ctx,
		`WITH missed AS (
		     UPDATE ingest_presence SET missed_runs = missed_runs + 1
		      WHERE source = $1 AND scope_key = $2 AND last_run_id <> $3
		      RETURNING ci_id, missed_runs)
		 SELECT m.ci_id FROM missed m JOIN ci ON ci.id = m.ci_id
		  WHERE m.missed_runs >= $4 AND ci.status = 'active'
		    AND NOT EXISTS (SELECT 1 FROM ingest_presence p
		                     WHERE p.ci_id = m.ci_id AND p.missed_runs < $4
		                       AND ($5::float8 <= 0 OR p.last_seen > now() - $5 * interval '1 second')
		                       AND NOT (p.source = $1 AND p.scope_key = $2))
		  ORDER BY m.ci_id`,
		source, scopeKey, runID, threshold, quietAfter.Seconds())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// DefaultIngestRunRetention is how long ingest_run rows are kept
// (NGCDB_INGEST_RUN_RETENTION): runs are for seeing what collectors do
// now, not a history.
const DefaultIngestRunRetention = 14 * 24 * time.Hour

// PurgeIngestRuns deletes ingest runs that started before cutoff, in
// batches so no statement holds many locks, and returns how many went. It
// keeps the newest run of each (source, scope), so a collector that
// stopped still shows its last run, and every run ingest_presence still
// names (the last run that reported a CI, which stale detection compares
// with).
func (s *Store) PurgeIngestRuns(ctx context.Context, cutoff time.Time) (int64, error) {
	const batch = 5000
	var total int64
	for {
		tag, err := s.db.Exec(ctx,
			`DELETE FROM ingest_run WHERE id IN (
			   SELECT r.id FROM ingest_run r
			    WHERE r.started_at < $1
			      AND EXISTS (SELECT 1 FROM ingest_run n
			                   WHERE n.source = r.source AND n.scope_key = r.scope_key
			                     AND n.started_at > r.started_at)
			      AND r.id NOT IN (SELECT last_run_id FROM ingest_presence)
			    LIMIT $2)`,
			cutoff, batch)
		if err != nil {
			return total, err
		}
		total += tag.RowsAffected()
		if tag.RowsAffected() < batch {
			return total, nil
		}
	}
}
