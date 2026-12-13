// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package store_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/soupyframe/ngcdb/internal/store"
	"github.com/soupyframe/ngcdb/internal/store/storetest"
)

// Old ingest runs go, except the newest of each (source, scope) and the
// ones ingest_presence still names.
func TestPurgeIngestRuns(t *testing.T) {
	ctx := context.Background()
	st, dsn := storetest.New(t)
	conn, err := pgx.Connect(ctx, dsn)
	require.NoError(t, err)
	t.Cleanup(func() { conn.Close(ctx) })
	applyInfra(t, st)

	now := time.Now()
	run := func(source, scopeKey string, age time.Duration) string {
		t.Helper()
		id, err := st.StartIngestRun(ctx, source, "token:test", "snapshot", scopeKey, json.RawMessage(`{}`))
		require.NoError(t, err)
		_, err = conn.Exec(ctx, `UPDATE ingest_run SET started_at = $2 WHERE id = $1`, id, now.Add(-age))
		require.NoError(t, err)
		return id
	}
	day := 24 * time.Hour
	oldA := run("proxmox", "cluster=a", 30*day)
	presentA := run("proxmox", "cluster=a", 20*day)
	newA := run("proxmox", "cluster=a", 1*day)
	oldB := run("proxmox", "cluster=b", 40*day)
	lastB := run("proxmox", "cluster=b", 30*day) // a collector that stopped
	oldAgent := run("agent", "host=app01", 15*day)
	newAgent := run("agent", "host=app01", time.Hour)

	ci, err := st.CreateCI(ctx, admin, store.NewCI{Type: "vm", Name: "vm-01"})
	require.NoError(t, err)
	require.NoError(t, st.MarkPresent(ctx, "proxmox", "cluster=a", ci.ID, presentA))

	n, err := st.PurgeIngestRuns(ctx, now.Add(-14*day))
	require.NoError(t, err)
	assert.EqualValues(t, 3, n)

	for id, kept := range map[string]bool{oldA: false, presentA: true, newA: true, oldB: false, lastB: true, oldAgent: false, newAgent: true} {
		_, err := st.GetIngestRun(ctx, id)
		if kept {
			assert.NoError(t, err, id)
		} else {
			assert.ErrorIs(t, err, store.ErrNotFound, id)
		}
	}

	n, err = st.PurgeIngestRuns(ctx, now.Add(-14*day))
	require.NoError(t, err)
	assert.Zero(t, n, "a second purge finds nothing")
}
