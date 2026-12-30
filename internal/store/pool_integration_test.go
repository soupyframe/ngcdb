// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package store_test

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/soupyframe/ngcdb/internal/store"
	"github.com/soupyframe/ngcdb/internal/store/storetest"
)

// The settings docs/deploy.md puts in DATABASE_URL work for both of its
// users at start: the migrations and the pool.
func TestPoolSettingsInDSN(t *testing.T) {
	_, dsn := storetest.New(t)
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	dsn += sep + "pool_max_conns=3&statement_timeout=120s"

	require.NoError(t, store.MigrateUp(dsn))
	st, err := store.Open(context.Background(), dsn)
	require.NoError(t, err)
	defer st.Close()
	assert.EqualValues(t, 3, st.PoolStats().Max)
	v, err := st.QueryString(context.Background(), "SHOW statement_timeout")
	require.NoError(t, err)
	assert.Equal(t, "2min", v)
}
