// SPDX-License-Identifier: AGPL-3.0-only

package store

import "time"

// WithSearch sets how the audit log's search is cut up, for tests.
func (q AuditQuery) WithSearch(chunk int64, budget time.Duration) AuditQuery {
	q.chunk, q.budget = chunk, budget
	return q
}
