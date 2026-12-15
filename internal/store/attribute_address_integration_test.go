// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package store_test

import (
	"context"
	"encoding/json"
	"net/netip"
	"os"
	"path/filepath"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/soupyframe/ngcdb/internal/schema"
	"github.com/soupyframe/ngcdb/internal/store"
	"github.com/soupyframe/ngcdb/internal/store/storetest"
)

// value_addresses reads the addresses a JSON value holds and nothing else,
// without failing on text that only looks like one.
func TestValueAddresses(t *testing.T) {
	ctx := context.Background()
	_, dsn := storetest.New(t)
	conn := open(t, dsn)
	for value, want := range map[string][]string{
		`"192.0.2.1"`: {"192.0.2.1"},
		`["192.0.2.2", "192.0.2.1", "192.0.2.2"]`:  {"192.0.2.1", "192.0.2.2"},
		`"2001:DB8:0:0::1"`:                        {"2001:db8::1"},
		`["::ffff:192.0.2.9"]`:                     {"192.0.2.9"},
		`["192.0.2.0/24", "192.0.2.300", "a.b.c"]`: nil,
		`["fe80::1%eth0", "", "dead", "beef:"]`:    nil,
		`[{"address": "192.0.2.1"}, 7, null]`:      nil,
		`{"address": "192.0.2.1"}`:                 nil,
		`null`:                                     nil,
		`42`:                                       nil,
		`"192.0.2.1\n"`:                            nil,
	} {
		rows, err := conn.Query(ctx, `SELECT host(a) FROM value_addresses($1::jsonb) a ORDER BY a`, value)
		require.NoError(t, err, value)
		got, err := pgx.CollectRows(rows, pgx.RowTo[string])
		require.NoError(t, err, value)
		assert.ElementsMatch(t, want, got, value)
	}
}

// The table follows every way an attribute value is written, and an upgrade
// fills it from the values already there.
func TestAttributeAddressesFollowValues(t *testing.T) {
	ctx := context.Background()
	st, dsn := storetest.New(t)
	applyInfra(t, st)
	conn := open(t, dsn)
	agent := store.Actor{Name: "token:agent", Source: "agent"}
	table := func() []string {
		rows, err := conn.Query(ctx, `SELECT source || ' ' || key || ' ' || host(address) FROM attribute_address ORDER BY 1`)
		require.NoError(t, err)
		got, err := pgx.CollectRows(rows, pgx.RowTo[string])
		require.NoError(t, err)
		return got
	}
	users := func(addr string) []string {
		a := netip.MustParseAddr(addr)
		m, err := st.AddressUsers(ctx, []netip.Addr{a})
		require.NoError(t, err)
		var names []string
		for _, u := range m[a] {
			names = append(names, u.Name)
		}
		return names
	}

	vm, err := st.CreateCI(ctx, agent, store.NewCI{Type: "vm", Name: "app01", Observed: map[string]json.RawMessage{
		"ip_addresses": raw(`["192.0.2.1", "192.0.2.2"]`), "vcpus": raw(`2`)}})
	require.NoError(t, err)
	assert.Equal(t, []string{"agent ip_addresses 192.0.2.1", "agent ip_addresses 192.0.2.2"}, table())
	assert.Equal(t, []string{"app01"}, users("192.0.2.1"))

	// Changed, and the same key from another source.
	_, err = st.SetAttributes(ctx, agent, vm.ID, schema.Observed, map[string]json.RawMessage{"ip_addresses": raw(`["192.0.2.2", "192.0.2.3"]`)})
	require.NoError(t, err)
	_, err = st.SetAttributes(ctx, admin, vm.ID, schema.Intended, map[string]json.RawMessage{"ip_addresses": raw(`["192.0.2.3"]`)})
	require.NoError(t, err)
	want := []string{"agent ip_addresses 192.0.2.2", "agent ip_addresses 192.0.2.3", "api ip_addresses 192.0.2.3"}
	assert.Equal(t, want, table())
	assert.Empty(t, users("192.0.2.1"))
	assert.Equal(t, []string{"app01"}, users("192.0.2.3"), "once, though two sources say so")

	// An address under a key whose schema doesn't call it one is not a use.
	_, err = st.SetAttributes(ctx, agent, vm.ID, schema.Observed, map[string]json.RawMessage{"os": raw(`"192.0.2.77"`)})
	require.NoError(t, err)
	assert.Empty(t, users("192.0.2.77"))

	// The upgrade: undo the migration and apply it again, over these values.
	before := table()
	for _, file := range []string{"000029_attribute_address.down.sql", "000029_attribute_address.up.sql"} {
		sql, err := os.ReadFile(filepath.Join("migrations", file))
		require.NoError(t, err)
		_, err = conn.Exec(ctx, string(sql))
		require.NoError(t, err, file)
	}
	assert.Equal(t, before, table())

	// Removed: by a snapshot that no longer reports the key.
	_, err = st.ReplaceAttributes(ctx, agent, vm.ID, schema.Observed, map[string]json.RawMessage{"vcpus": raw(`2`)}, nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"api ip_addresses 192.0.2.3"}, table())
	retired := store.StatusRetired
	_, err = st.UpdateCI(ctx, admin, vm.ID, store.CIPatch{Status: &retired})
	require.NoError(t, err)
	assert.Empty(t, users("192.0.2.3"), "a retired CI uses no address")
}

func open(t *testing.T, dsn string) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(context.Background(), dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}
