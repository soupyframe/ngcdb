// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"time"
)

// DefaultObservedChangeRetention is how long change_log keeps rows that
// only record what a collector observed (NGCDB_OBSERVED_CHANGE_RETENTION):
// a year covers a yearly audit. Everything else
// (people's edits, change requests, known errors, policies, IPAM, types,
// tokens, users) is kept forever.
const DefaultObservedChangeRetention = 365 * 24 * time.Hour

// observedOnly is true for a change_log row (alias cl) that records only
// what a collector observed: a CI row whose every diff entry is of kind
// observed (attribute values, packages), or a relationship row of an
// observed edge, known from its "kind" entry (create, delete) or, for an
// update, from the edge itself. Rows it can't place stay.
const observedOnly = `
  jsonb_array_length(cl.diff) > 0
  AND CASE cl.entity
    WHEN 'ci' THEN NOT EXISTS (
      SELECT 1 FROM jsonb_array_elements(cl.diff) d
       WHERE d->>'kind' IS DISTINCT FROM 'observed')
    WHEN 'relationship' THEN
      CASE WHEN EXISTS (SELECT 1 FROM jsonb_array_elements(cl.diff) d WHERE d->>'field' = 'kind')
        THEN EXISTS (SELECT 1 FROM jsonb_array_elements(cl.diff) d
                      WHERE d->>'field' = 'kind' AND coalesce(d->'new', d->'old') = '"observed"')
        ELSE EXISTS (SELECT 1 FROM relationship r
                      WHERE r.id::text = cl.entity_id AND r.kind = 'observed')
      END
    ELSE false
  END`

// PurgeObservedChanges deletes change_log rows older than cutoff that only
// record what a collector observed (observedOnly), and returns how many
// went. It walks the log by id in windows of 5000 rows, oldest first, each
// in its own transaction, and stops at the first window that starts at or
// after cutoff (ids and times are given out together). The append-only
// trigger lets these deletes through only because the transaction sets
// ngcdb.change_log_purge (migration 28). The purge itself writes no
// change_log row: its count is logged by the caller.
func (s *Store) PurgeObservedChanges(ctx context.Context, cutoff time.Time) (int64, error) {
	const window = 5000
	var total int64
	var after int64
	for {
		var hi *int64
		var first *time.Time
		if err := s.db.QueryRow(ctx,
			`SELECT max(id), min(at) FROM (
			   SELECT id, at FROM change_log WHERE id > $1 ORDER BY id LIMIT $2) w`,
			after, window).Scan(&hi, &first); err != nil {
			return total, err
		}
		if hi == nil || !first.Before(cutoff) {
			return total, nil
		}
		var n int64
		err := s.InTx(ctx, func(tx *Store) error {
			if _, err := tx.db.Exec(ctx, `SELECT set_config('ngcdb.change_log_purge', 'on', true)`); err != nil {
				return err
			}
			tag, err := tx.db.Exec(ctx,
				`DELETE FROM change_log cl
				  WHERE cl.id > $1 AND cl.id <= $2 AND cl.at < $3
				    AND cl.entity IN ('ci', 'relationship') AND `+observedOnly,
				after, *hi, cutoff)
			n = tag.RowsAffected()
			return err
		})
		if err != nil {
			return total, err
		}
		total += n
		after = *hi
	}
}
