// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package reconcile_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/soupyframe/ngcdb/ingest"
	"github.com/soupyframe/ngcdb/internal/schema"
	"github.com/soupyframe/ngcdb/internal/store"
)

// Edges into the item (Edge.From, Item.Incoming): a host says which
// applications run on it. By name, only an application a person placed on
// the host (an intended deployed_on) is found, so the agent keeps declared
// placements observed and never puts a host in a group by itself.
func TestEdgesFromOtherCIs(t *testing.T) {
	st, p := setup(t)
	ctx := context.Background()
	api := store.Actor{Name: "token:test", Source: "api"}
	agent := store.Actor{Name: "token:agent", Source: "agent"}

	fqdn := func(name string) map[string]json.RawMessage {
		return map[string]json.RawMessage{"fqdn": j(`"` + name + `.example.local"`)}
	}
	resp, err := p.Process(ctx, collector, ingest.Request{Mode: ingest.ModeSnapshot, Scope: map[string]string{"cluster": "pve-a"},
		Items: []ingest.Item{{Type: "vm", Name: "db01", Identity: fqdn("db01")}, {Type: "vm", Name: "db02", Identity: fqdn("db02")}}})
	require.NoError(t, err)
	require.Empty(t, resp.Errors)
	db01, db02 := resp.Items[0].CIID, resp.Items[1].CIID

	app := func(name, intended string, on ...string) string {
		in := map[string]json.RawMessage{}
		if intended != "" {
			require.NoError(t, json.Unmarshal([]byte(intended), &in))
		}
		c, err := st.CreateCI(ctx, api, store.NewCI{Type: "application", Name: name, Intended: in})
		require.NoError(t, err)
		for _, h := range on {
			_, _, err := st.PutRelationship(ctx, api, store.NewRelationship{Type: "deployed_on", FromCI: c.ID, ToCI: h, Kind: schema.Intended}, false)
			require.NoError(t, err)
		}
		return c.ID
	}
	pg := app("Orders database", `{"services": ["postgresql.service"], "processes": ["postgres"]}`, db01)
	app("Nightly jobs", `{"services": ["cron.service"]}`, db02) // placed on db02 only
	app("Redis", "")                                            // placed nowhere: not found by a from edge

	host := func(name string, services ...string) ingest.Item {
		var edges []ingest.Edge
		for _, s := range services {
			edges = append(edges, ingest.Edge{Type: "deployed_on", From: ingest.Ref{Type: "application", Name: s}})
		}
		return ingest.Item{Type: "vm", Identity: fqdn(name), Incoming: []string{"deployed_on"}, Relationships: edges}
	}
	send := func(items ...ingest.Item) ingest.Response {
		t.Helper()
		resp, err := p.Process(ctx, agent, ingest.Request{Mode: ingest.ModeSnapshot, Scope: map[string]string{"host": "all"}, Items: items})
		require.NoError(t, err)
		require.Empty(t, resp.Errors)
		return resp
	}
	observed := func(host string) []string {
		t.Helper()
		rels, err := st.ListRelationships(ctx, store.RelationshipFilter{ToCI: host, Type: "deployed_on", Kind: string(schema.Observed)})
		require.NoError(t, err)
		var from []string
		for _, r := range rels {
			from = append(from, r.FromCI)
		}
		return from
	}

	// Both names find the one application (deduplicated); cron.service on
	// db01 is placed elsewhere and redis nowhere, so neither is written or listed.
	resp = send(host("db01", "postgresql.service", "POSTGRES", "cron.service", "redis", "sshd.service"))
	assert.Equal(t, []string{pg}, observed(db01))
	assert.Empty(t, resp.Unresolved)
	assert.Equal(t, 1, resp.Counts.RelationshipsCreated)

	// The same again writes nothing.
	resp = send(host("db01", "postgresql.service", "POSTGRES"))
	assert.Zero(t, resp.Counts.RelationshipsCreated+resp.Counts.RelationshipsDeleted)

	// Another source's observed edge into the host, and an edge the same
	// source sends from another item, are not the host's to replace.
	_, _, err = st.PutRelationship(ctx, store.Actor{Name: "token:x", Source: "other"},
		store.NewRelationship{Type: "deployed_on", FromCI: pg, ToCI: db02, Kind: schema.Observed}, false)
	require.NoError(t, err)

	// The service gone: the observed edge goes, the intended one stays.
	resp = send(host("db01"), host("db02"))
	assert.Empty(t, observed(db01))
	assert.Equal(t, 1, resp.Counts.RelationshipsDeleted)
	assert.Equal(t, []string{pg}, observed(db02), "another source's edge stays")
	intended, err := st.ListRelationships(ctx, store.RelationshipFilter{ToCI: db01, Type: "deployed_on", Kind: string(schema.Intended)})
	require.NoError(t, err)
	assert.Len(t, intended, 1)

	// Without incoming, edges into the item are left alone.
	send(host("db01", "postgresql.service"))
	resp = send(ingest.Item{Type: "vm", Identity: fqdn("db01"), Relationships: []ingest.Edge{}})
	assert.Equal(t, []string{pg}, observed(db01))

	// A second application of the same name on the host: ambiguous.
	app("postgres", "", db01)
	resp = send(host("db01", "postgres"))
	require.Len(t, resp.Unresolved, 1)
	assert.Equal(t, ingest.UnresolvedAmbiguous, resp.Unresolved[0].Reason)
	assert.Empty(t, observed(db01))

	// Bad edges fail alone.
	resp, err = p.Process(ctx, agent, ingest.Request{Mode: ingest.ModeDelta, Items: []ingest.Item{
		{Type: "vm", Identity: fqdn("db02"), Relationships: []ingest.Edge{
			{Type: "deployed_on", From: ingest.Ref{Type: "application", Name: "x"}},                                                     // not in incoming
			{Type: "deployed_on", From: ingest.Ref{Type: "application", Name: "x"}, To: ingest.Ref{Type: "vm", Identity: fqdn("db01")}}, // both ends
			{Type: "runs_on"}, // neither
		}},
	}})
	require.NoError(t, err)
	require.Len(t, resp.Errors, 3)
	for i, e := range resp.Errors {
		require.NotNil(t, e.Edge)
		assert.Equal(t, i, *e.Edge)
	}
}
