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

	"github.com/soupyframe/ngcdb/internal/schema"
	"github.com/soupyframe/ngcdb/internal/store"
	"github.com/soupyframe/ngcdb/internal/store/storetest"
)

// The retention purge removes change_log rows that only record what a
// collector observed; people's edits and every other entity stay, and
// nothing else may delete from change_log.
func TestPurgeObservedChanges(t *testing.T) {
	ctx := context.Background()
	st, dsn := storetest.New(t)
	conn, err := pgx.Connect(ctx, dsn)
	require.NoError(t, err)
	t.Cleanup(func() { conn.Close(ctx) })
	applyInfra(t, st)

	person := store.Actor{Name: "user:alice", Source: "ui"}
	collector := store.Actor{Name: "token:proxmox", Source: "proxmox"}
	vm, err := st.CreateCI(ctx, person, store.NewCI{Type: "vm", Name: "vm-01"})
	require.NoError(t, err)
	host, err := st.CreateCI(ctx, person, store.NewCI{Type: "server", Name: "hv-01"})
	require.NoError(t, err)

	raw := func(s string) json.RawMessage { return json.RawMessage(s) }
	_, err = st.SetAttributes(ctx, collector, vm.ID, schema.Observed, map[string]json.RawMessage{"vcpus": raw("2"), "os": raw(`"Debian 13"`)})
	require.NoError(t, err)
	_, err = st.SetAttributes(ctx, collector, vm.ID, schema.Observed, map[string]json.RawMessage{"vcpus": raw("4")})
	require.NoError(t, err)
	_, err = st.ReplacePackages(ctx, collector, vm.ID, []store.Package{{Name: "openssl", Version: "3.5.1"}})
	require.NoError(t, err)
	_, err = st.SetAttributes(ctx, person, vm.ID, schema.Intended, map[string]json.RawMessage{"vcpus": raw("4")})
	require.NoError(t, err)
	retired := "retired"
	_, err = st.UpdateCI(ctx, person, host.ID, store.CIPatch{Status: &retired})
	require.NoError(t, err)
	active := "active"
	_, err = st.UpdateCI(ctx, person, host.ID, store.CIPatch{Status: &active})
	require.NoError(t, err)
	observedEdge, _, err := st.PutRelationship(ctx, collector, store.NewRelationship{Type: "runs_on", FromCI: vm.ID, ToCI: host.ID, Kind: schema.Observed}, false)
	require.NoError(t, err)
	require.NoError(t, st.DeleteRelationship(ctx, collector, observedEdge.ID))
	_, _, err = st.PutRelationship(ctx, person, store.NewRelationship{Type: "runs_on", FromCI: vm.ID, ToCI: host.ID, Kind: schema.Intended}, false)
	require.NoError(t, err)

	count := func() map[string]int {
		t.Helper()
		rows, err := conn.Query(ctx, `SELECT entity || '/' || source, count(*) FROM change_log GROUP BY 1`)
		require.NoError(t, err)
		out := map[string]int{}
		for rows.Next() {
			var k string
			var n int
			require.NoError(t, rows.Scan(&k, &n))
			out[k] = n
		}
		require.NoError(t, rows.Err())
		return out
	}
	before := count()
	require.Equal(t, 3, before["ci/proxmox"], "fixture: three observed CI rows")
	require.Equal(t, 2, before["relationship/proxmox"], "fixture: an observed edge made and deleted")

	n, err := st.PurgeObservedChanges(ctx, time.Now().Add(-time.Hour))
	require.NoError(t, err)
	assert.Zero(t, n, "nothing is old enough yet")

	n, err = st.PurgeObservedChanges(ctx, time.Now().Add(time.Hour))
	require.NoError(t, err)
	assert.EqualValues(t, 5, n, "three observed CI rows and the observed edge's create and delete")
	after := count()
	assert.Zero(t, after["ci/proxmox"])
	assert.Zero(t, after["relationship/proxmox"])
	assert.Equal(t, before["ci/ui"], after["ci/ui"], "people's edits stay")
	assert.Equal(t, before["relationship/ui"], after["relationship/ui"], "an intended edge stays")
	for k, v := range before {
		if k != "ci/proxmox" && k != "relationship/proxmox" {
			assert.Equal(t, v, after[k], k)
		}
	}

	hist, err := st.History(ctx, vm.ID, 100)
	require.NoError(t, err)
	for _, c := range hist {
		assert.NotEqual(t, "proxmox", c.Source, "the CI's history keeps only people's changes")
	}

	_, err = conn.Exec(ctx, `DELETE FROM change_log WHERE entity = 'ci_type'`)
	assert.ErrorContains(t, err, "append-only", "a DELETE outside the purge is still refused")
	_, err = conn.Exec(ctx, `UPDATE change_log SET actor = 'x'`)
	assert.ErrorContains(t, err, "append-only")
	tx, err := conn.Begin(ctx)
	require.NoError(t, err)
	_, err = tx.Exec(ctx, `SELECT set_config('ngcdb.change_log_purge', 'on', true)`)
	require.NoError(t, err)
	_, err = tx.Exec(ctx, `UPDATE change_log SET actor = 'x'`)
	assert.ErrorContains(t, err, "append-only", "the purge flag allows deletes only")
	require.NoError(t, tx.Rollback(ctx))
	_, err = conn.Exec(ctx, `TRUNCATE change_log`)
	assert.ErrorContains(t, err, "append-only")
}
