// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package store_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/soupyframe/ngcdb/internal/schema"
	"github.com/soupyframe/ngcdb/internal/store"
	"github.com/soupyframe/ngcdb/internal/store/storetest"
)

// PutRelationships must do what PutRelationship does edge by edge: the same
// results, faults, edges and change_log entries.
func TestPutRelationshipsMatchesOneByOne(t *testing.T) {
	ctx := context.Background()
	agent := store.Actor{Name: "token:agent", Source: "agent"}
	half, bad := float32(0.5), float32(7)

	type edge struct {
		typ, from, to, attrs string
		confidence           *float32
	}
	rounds := [][]edge{
		{ // new edges, and one of each fault
			{typ: "connects_to", from: "vm0", to: "ep1", attrs: `{"processes": ["a"]}`},
			{typ: "connects_to", from: "vm0", to: "ep2", confidence: &half},
			{typ: "consumed_by", from: "ep1", to: "vm0"},
			{typ: "consumed_by", from: "ep1", to: "vm2"},
			{typ: "connects_to", from: "vm0", to: "vm1"},                              // a type it can't point to
			{typ: "connects_to", from: "vm0", to: "ep0", attrs: `{"nonsense": true}`}, // a bad attribute
			{typ: "connects_to", from: "vm0", to: "vm0"},                              // itself
			{typ: "connects_to", from: "vm0", to: "missing"},
			{typ: "no_such_type", from: "vm0", to: "ep1"},
			{typ: "runs_on", from: "vm0", to: "srv0"},
			{typ: "runs_on", from: "vm0", to: "srv1"}, // many_to_one: the first wins
		},
		{ // unchanged, changed, new
			{typ: "connects_to", from: "vm0", to: "ep1", attrs: `{"processes": ["a"]}`},
			{typ: "connects_to", from: "vm0", to: "ep2"},
			{typ: "consumed_by", from: "ep1", to: "vm2", attrs: `{"processes": ["b"]}`},
			{typ: "connects_to", from: "vm0", to: "ep3"},
			{typ: "runs_on", from: "vm0", to: "srv0"},
		},
		{ // a value only the database refuses must not take the others with it
			{typ: "connects_to", from: "vm0", to: "ep0"},
			{typ: "connects_to", from: "vm0", to: "ep3", confidence: &bad},
			{typ: "connects_to", from: "vm0", to: "ep1", attrs: `{"processes": ["c"]}`},
		},
	}

	run := func(bulk bool) (results []string, state []string) {
		st, _ := storetest.New(t)
		applyInfra(t, st)
		ids, names := map[string]string{"missing": "00000000-0000-4000-8000-000000000000"}, map[string]string{}
		for _, c := range []struct{ typ, prefix string }{{"vm", "vm"}, {"endpoint", "ep"}, {"server", "srv"}} {
			for i := range 4 {
				name := fmt.Sprintf("%s%d", c.prefix, i)
				ci, err := st.CreateCI(ctx, admin, store.NewCI{Type: c.typ, Name: name})
				require.NoError(t, err)
				ids[name], names[ci.ID] = ci.ID, name
			}
		}
		readable := func(s string) string {
			for name, id := range ids {
				s = strings.ReplaceAll(s, id, name)
			}
			return s
		}
		for _, round := range rounds {
			in := make([]store.NewRelationship, len(round))
			for i, e := range round {
				in[i] = store.NewRelationship{Type: e.typ, FromCI: ids[e.from], ToCI: ids[e.to], Kind: schema.Observed,
					Attributes: raw(e.attrs), Confidence: e.confidence}
			}
			var got []store.EdgeResult
			if bulk {
				var err error
				got, err = st.PutRelationships(ctx, agent, in)
				require.NoError(t, err)
			} else {
				for _, e := range in {
					_, res, err := st.PutRelationship(ctx, agent, e, false)
					if err != nil {
						res = ""
					}
					got = append(got, store.EdgeResult{Result: res, Err: err})
				}
			}
			for _, r := range got {
				text := r.Result
				if r.Err != nil {
					text = readable(r.Err.Error())
					if i := strings.Index(text, " (relationship "); i >= 0 {
						text = text[:i] // an edge's random ID
					}
				}
				results = append(results, text)
			}
		}
		rels, err := st.ListRelationships(ctx, store.RelationshipFilter{Source: "agent"})
		require.NoError(t, err)
		for _, r := range rels {
			conf := "-"
			if r.Confidence != nil {
				conf = fmt.Sprint(*r.Confidence)
			}
			state = append(state, fmt.Sprintf("%s %s>%s %s %s", r.Type, names[r.FromCI], names[r.ToCI], r.Attributes, conf))
			h, err := st.EntityHistory(ctx, store.EntityRelationship, r.ID, 100)
			require.NoError(t, err)
			for _, c := range h {
				state = append(state, readable(fmt.Sprintf("%s>%s %s %s %s %v %v", names[r.FromCI], names[r.ToCI], c.Op, c.Actor, c.Source, c.CIIDs, diffText(c.Diff))))
			}
		}
		slices.Sort(state)
		return results, state
	}

	oneResults, oneState := run(false)
	bulkResults, bulkState := run(true)
	assert.Equal(t, oneResults, bulkResults)
	assert.Equal(t, oneState, bulkState)
	require.Contains(t, bulkResults, store.Created)
	require.Contains(t, bulkResults, store.Updated)
	require.Contains(t, bulkResults, store.Unchanged)
}

func diffText(diff []store.FieldDiff) string {
	var b strings.Builder
	for _, d := range diff {
		fmt.Fprintf(&b, "[%s %s → %s]", d.Field, d.Old, d.New)
	}
	return b.String()
}

// An edge given twice in one call is written once, as last given, so
// sending the same list again changes nothing.
func TestPutRelationshipsTwiceInOneCall(t *testing.T) {
	ctx := context.Background()
	st, _ := storetest.New(t)
	applyInfra(t, st)
	vm, err := st.CreateCI(ctx, admin, store.NewCI{Type: "vm", Name: "app01"})
	require.NoError(t, err)
	ep, err := st.CreateCI(ctx, admin, store.NewCI{Type: "endpoint", Name: "db01:5432"})
	require.NoError(t, err)
	in := []store.NewRelationship{
		{Type: "connects_to", FromCI: vm.ID, ToCI: ep.ID, Kind: schema.Observed, Attributes: raw(`{"processes": ["a"]}`)},
		{Type: "connects_to", FromCI: vm.ID, ToCI: ep.ID, Kind: schema.Observed, Attributes: raw(`{"processes": ["b"]}`)},
	}
	for range 2 {
		_, err := st.PutRelationships(ctx, admin, in)
		require.NoError(t, err)
	}
	rels, err := st.ListRelationships(ctx, store.RelationshipFilter{FromCI: vm.ID})
	require.NoError(t, err)
	require.Len(t, rels, 1)
	assert.JSONEq(t, `{"processes": ["b"]}`, string(rels[0].Attributes))
	h, err := st.EntityHistory(ctx, store.EntityRelationship, rels[0].ID, 10)
	require.NoError(t, err)
	assert.Len(t, h, 1, "created once, then unchanged")
}

// A CI can have more edges from one source than ListRelationships returns;
// ingest must see them all to delete the ones no longer reported.
func TestSourceEdgesHasNoLimit(t *testing.T) {
	ctx := context.Background()
	st, dsn := storetest.New(t)
	applyInfra(t, st)
	ep, err := st.CreateCI(ctx, admin, store.NewCI{Type: "endpoint", Name: "proxy01:443"})
	require.NoError(t, err)
	const n = 5200
	conn, err := pgx.Connect(ctx, dsn)
	require.NoError(t, err)
	defer func() { _ = conn.Close(ctx) }()
	_, err = conn.Exec(ctx, `INSERT INTO ci (type, name) SELECT 'vm', 'vm' || g FROM generate_series(1, $1) g`, n)
	require.NoError(t, err)
	_, err = conn.Exec(ctx, `INSERT INTO relationship (type, from_ci, to_ci, kind, source)
		SELECT 'consumed_by', $1, id, 'observed', 'agent' FROM ci WHERE type = 'vm'`, ep.ID)
	require.NoError(t, err)

	edges, err := st.SourceEdges(ctx, schema.Observed, "agent", ep.ID, "", nil)
	require.NoError(t, err)
	require.Len(t, edges, n)
	ids := make([]string, n)
	for i, e := range edges {
		ids[i] = e.ID
	}
	deleted, err := st.DeleteRelationships(ctx, admin, ids)
	require.NoError(t, err)
	assert.Equal(t, n, deleted)
	var logged int
	require.NoError(t, conn.QueryRow(ctx, `SELECT count(*) FROM change_log WHERE entity = 'relationship' AND op = 'delete'`).Scan(&logged))
	assert.Equal(t, n, logged)
}
