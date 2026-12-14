// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package store_test

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/soupyframe/ngcdb/internal/store"
	"github.com/soupyframe/ngcdb/internal/store/storetest"
)

// Every connection has a statement timeout: the default, or the DSN's.
func TestStatementTimeout(t *testing.T) {
	ctx := context.Background()
	_, dsn := storetest.New(t)
	show := func(dsn string) string {
		t.Helper()
		st, err := store.Open(ctx, dsn)
		require.NoError(t, err)
		defer st.Close()
		v, err := st.QueryString(ctx, "SHOW statement_timeout")
		require.NoError(t, err)
		return v
	}
	assert.Equal(t, "1min", show(dsn))
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	assert.Equal(t, "250ms", show(dsn+sep+"statement_timeout=250"))

	st, err := store.Open(ctx, dsn+sep+"statement_timeout=100")
	require.NoError(t, err)
	defer st.Close()
	_, err = st.QueryString(ctx, "SELECT pg_sleep(1)::text")
	var pgErr *pgconn.PgError
	require.ErrorAs(t, err, &pgErr)
	assert.Equal(t, "57014", pgErr.Code, "query_canceled")
}
