// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
)

func TestIsDeadlock(t *testing.T) {
	assert.True(t, IsDeadlock(&pgconn.PgError{Code: "40P01"}))
	assert.True(t, IsDeadlock(fmt.Errorf("store: write change_log: %w", &pgconn.PgError{Code: "40P01"})))
	assert.False(t, IsDeadlock(&pgconn.PgError{Code: "23505"}), "a unique violation is not a deadlock")
	assert.False(t, IsDeadlock(errors.New("connection reset")))
	assert.False(t, IsDeadlock(nil))
}
