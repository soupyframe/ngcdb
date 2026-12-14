// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"time"
)

// WithSearch sets how the audit log's search is cut up, for tests.
func (q AuditQuery) WithSearch(chunk int64, budget time.Duration) AuditQuery {
	q.chunk, q.budget = chunk, budget
	return q
}

// QueryString runs sql on the store's pool and scans one text value.
func (s *Store) QueryString(ctx context.Context, sql string) (string, error) {
	var v string
	err := s.db.QueryRow(ctx, sql).Scan(&v)
	return v, err
}
