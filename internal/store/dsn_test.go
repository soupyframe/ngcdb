// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// The migrator's connection isn't a pool, so it must not see pool_*
// settings: PostgreSQL refuses a parameter it doesn't know.
func TestMigrateDSN(t *testing.T) {
	for in, want := range map[string]string{
		"postgres://u:p@db:5432/ngcdb":                                     "pgx5://u:p@db:5432/ngcdb",
		"postgresql://u:p@db/ngcdb?sslmode=disable":                        "pgx5://u:p@db/ngcdb?sslmode=disable",
		"pgx5://u:p@db/ngcdb?sslmode=disable":                              "pgx5://u:p@db/ngcdb?sslmode=disable",
		"postgres://u:p@db/ngcdb?pool_max_conns=10":                        "pgx5://u:p@db/ngcdb",
		"postgres://u:p@db/ngcdb?sslmode=disable&pool_max_conns=10":        "pgx5://u:p@db/ngcdb?sslmode=disable",
		"pgx5://u:p@db/ngcdb?pool_min_conns=2&statement_timeout=120s":      "pgx5://u:p@db/ngcdb?statement_timeout=120s",
		"postgres://u:p%40%2F%3F@db/ngcdb?pool_max_conns=10&sslmode=allow": "pgx5://u:p%40%2F%3F@db/ngcdb?sslmode=allow",
		"postgres://u:p@db/ngcdb?options=-c%20work_mem%3D64MB":             "pgx5://u:p@db/ngcdb?options=-c%20work_mem%3D64MB",
	} {
		assert.Equal(t, want, migrateDSN(in), in)
	}
}
