// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/soupyframe/ngcdb/internal/store"
	"github.com/soupyframe/ngcdb/internal/store/storetest"
)

// TestAuditLogPaging walks a log of 3000 rows, one a minute with a gap in
// its ids, and checks that every filter, page size and way of cutting up
// the search finds the rows plain SQL does, once each, newest first.
func TestAuditLogPaging(t *testing.T) {
	ctx := context.Background()
	st, dsn := storetest.New(t)
	conn, err := pgx.Connect(ctx, dsn)
	require.NoError(t, err)
	defer conn.Close(ctx)

	// An empty log is an empty page.
	page, err := st.AuditLog(ctx, store.AuditQuery{})
	require.NoError(t, err)
	assert.Empty(t, page.Changes)
	assert.Nil(t, page.Next)

	t0 := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	_, err = conn.Exec(ctx, `INSERT INTO change_log (id, at, actor, source, entity, entity_id, op)
		OVERRIDING SYSTEM VALUE
		SELECT n + CASE WHEN n > 1500 THEN 5000 ELSE 0 END, $1::timestamptz + n * interval '1 minute',
		       CASE WHEN n = 7 THEN 'user:alice' WHEN n % 100 = 0 THEN 'token:alice' ELSE 'token:agent:app01' END,
		       CASE WHEN n % 100 = 0 THEN 'ui' ELSE 'agent' END,
		       CASE WHEN n % 250 = 0 THEN 'policy' WHEN n % 3 = 0 THEN 'relationship' ELSE 'ci' END,
		       '00000000-0000-4000-8000-0000000000' || lpad((n % 5)::text, 2, '0'),
		       CASE WHEN n % 7 = 0 THEN 'delete' ELSE 'update' END
		  FROM generate_series(1, 3000) n`, t0)
	require.NoError(t, err)

	at := func(n int) time.Time { return t0.Add(time.Duration(n) * time.Minute) }
	for name, tc := range map[string]struct {
		q     store.AuditQuery
		where string
	}{
		"all":            {store.AuditQuery{}, `true`},
		"entity":         {store.AuditQuery{Entities: []string{"policy"}}, `entity = 'policy'`},
		"entities":       {store.AuditQuery{Entities: []string{"policy", "ci"}}, `entity IN ('policy', 'ci')`},
		"hidden":         {store.AuditQuery{Hide: []string{"ci", "policy"}}, `entity = 'relationship'`},
		"object":         {store.AuditQuery{Entities: []string{"ci"}, EntityID: "00000000-0000-4000-8000-000000000003"}, `entity = 'ci' AND entity_id LIKE '%03'`},
		"a rare actor":   {store.AuditQuery{Actors: []string{"user:alice"}}, `actor = 'user:alice'`},
		"actors":         {store.AuditQuery{Actors: []string{"user:alice", "token:alice"}}, `actor LIKE '%:alice'`},
		"nobody":         {store.AuditQuery{Actors: []string{"user:nobody"}}, `false`},
		"op and source":  {store.AuditQuery{Ops: []string{"delete"}, Sources: []string{"ui"}}, `op = 'delete' AND source = 'ui'`},
		"since":          {store.AuditQuery{Since: at(2900)}, `at >= timestamptz '2026-11-01 00:00Z' + interval '2900 minutes'`},
		"until":          {store.AuditQuery{Until: at(40)}, `at < timestamptz '2026-11-01 00:00Z' + interval '40 minutes'`},
		"a window":       {store.AuditQuery{Since: at(1400), Until: at(1600), Sources: []string{"ui"}}, `source = 'ui' AND at >= timestamptz '2026-11-01 00:00Z' + interval '1400 minutes' AND at < timestamptz '2026-11-01 00:00Z' + interval '1600 minutes'`},
		"before the log": {store.AuditQuery{Until: at(-100)}, `false`},
		"after the log":  {store.AuditQuery{Since: at(9000)}, `false`},
	} {
		t.Run(name, func(t *testing.T) {
			rows, err := conn.Query(ctx, `SELECT id FROM change_log WHERE `+tc.where+` ORDER BY id DESC`)
			require.NoError(t, err)
			want, err := pgx.CollectRows(rows, pgx.RowTo[int64])
			require.NoError(t, err)
			if want == nil {
				want = []int64{}
			}
			for _, cut := range []struct {
				chunk  int64
				budget time.Duration
				limit  int
			}{{0, 0, 500}, {10, time.Hour, 37}, {100, -1, 37}, {100_000, -1, 3}} {
				q := tc.q.WithSearch(cut.chunk, cut.budget)
				q.Limit = cut.limit
				got := []int64{}
				for pages := 0; ; pages++ {
					require.Less(t, pages, 4000, "the list must end")
					page, err := st.AuditLog(ctx, q)
					require.NoError(t, err)
					assert.LessOrEqual(t, len(page.Changes), cut.limit)
					for _, c := range page.Changes {
						got = append(got, c.ID)
					}
					if page.SearchedTo != nil {
						require.NotNil(t, page.Next, "a search cut short goes on")
					}
					if page.Next == nil {
						break
					}
					if q.Before > 0 {
						require.Less(t, *page.Next, q.Before)
					}
					q.Before = *page.Next
				}
				assert.Equal(t, want, got, "%+v", cut)
			}
		})
	}

	// A search cut short says how far back it got.
	page, err = st.AuditLog(ctx, store.AuditQuery{Actors: []string{"user:alice"}}.WithSearch(100, -1))
	require.NoError(t, err)
	assert.Empty(t, page.Changes)
	require.NotNil(t, page.Next)
	require.NotNil(t, page.SearchedTo)
	assert.Equal(t, int64(7901), *page.Next)
	assert.True(t, at(2901).Equal(*page.SearchedTo), "%v", page.SearchedTo)
}

// A clock set back for a while makes times run against ids; a window still
// holds exactly the rows written in it.
func TestAuditLogClockSetBack(t *testing.T) {
	ctx := context.Background()
	st, dsn := storetest.New(t)
	conn, err := pgx.Connect(ctx, dsn)
	require.NoError(t, err)
	defer conn.Close(ctx)
	t0 := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	_, err = conn.Exec(ctx, `INSERT INTO change_log (at, actor, source, entity, entity_id, op)
		SELECT $1::timestamptz + (n - CASE WHEN n % 50 > 40 THEN 5 ELSE 0 END) * interval '1 minute', 'cli', 'cli', 'ci', gen_random_uuid()::text, 'update'
		  FROM generate_series(1, 500) n`, t0)
	require.NoError(t, err)
	for n := 0; n < 500; n += 3 {
		since, until := t0.Add(time.Duration(n)*time.Minute), t0.Add(time.Duration(n+20)*time.Minute)
		var want int
		require.NoError(t, conn.QueryRow(ctx, `SELECT count(*) FROM change_log WHERE at >= $1 AND at < $2`, since, until).Scan(&want))
		page, err := st.AuditLog(ctx, store.AuditQuery{Since: since, Until: until})
		require.NoError(t, err)
		require.Len(t, page.Changes, want, "from minute %d", n)
	}
}
