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

// Conditional items (when_linked): an endpoint is written only if an
// application exposes it or a host that is a CI connects to it, judged
// from the listening host's own report. Its inbound peers are edges by
// address with no type, which land on the CI using the address.
func TestWhenLinked(t *testing.T) {
	st, p := setup(t)
	ctx := context.Background()
	api := store.Actor{Name: "token:test", Source: "api"}

	host := func(name string, ips ...string) ingest.Item {
		b, _ := json.Marshal(ips)
		return ingest.Item{Type: "vm", Name: name,
			Identity: map[string]json.RawMessage{"fqdn": j(`"` + name + `.example.local"`)},
			Observed: map[string]json.RawMessage{"ip_addresses": b}}
	}
	resp, err := p.Process(ctx, collector, ingest.Request{Mode: ingest.ModeSnapshot, Scope: map[string]string{"cluster": "pve-a"},
		Items: []ingest.Item{host("app01", "192.0.2.11"), host("app02", "192.0.2.12"), host("db01", "192.0.2.21"),
			host("lb-a", "192.0.2.40"), host("lb-b", "192.0.2.40")}})
	require.NoError(t, err)
	require.Empty(t, resp.Errors)
	ids := map[string]string{}
	for i, n := range []string{"app01", "app02", "db01", "lb-a", "lb-b"} {
		ids[n] = resp.Items[i].CIID
	}
	pg, err := st.CreateCI(ctx, api, store.NewCI{Type: "application", Name: "postgres"})
	require.NoError(t, err)
	_, _, err = st.PutRelationship(ctx, api, store.NewRelationship{Type: "deployed_on", FromCI: pg.ID, ToCI: ids["db01"], Kind: schema.Intended}, false)
	require.NoError(t, err)

	db01 := ingest.Ref{Type: "vm", Identity: map[string]json.RawMessage{"fqdn": j(`"db01.example.local"`)}}
	endpoint := func(port int, process string, peers ...string) ingest.Item {
		ref := "db01.example.local/tcp/" + jsonText(port)
		edges := []ingest.Edge{{Type: "listens_on", To: db01}}
		if process != "" {
			edges = append(edges, ingest.Edge{Type: "exposed_by", To: ingest.Ref{Type: "application", Name: process}})
		}
		for _, a := range peers {
			edges = append(edges, ingest.Edge{Type: "consumed_by", To: ingest.Ref{Address: a}})
		}
		return ingest.Item{Type: "endpoint", Name: "db01:" + jsonText(port),
			Identity:      map[string]json.RawMessage{"endpoint_ref": j(`"` + ref + `"`)},
			Observed:      map[string]json.RawMessage{"protocol": j(`"tcp"`), "port": j(jsonText(port))},
			Relationships: edges, WhenLinked: []string{"exposed_by", "consumed_by"}}
	}
	agent := store.Actor{Name: "token:agent", Source: "agent"}
	send := func(items ...ingest.Item) ingest.Response {
		t.Helper()
		resp, err := p.Process(ctx, agent, ingest.Request{Mode: ingest.ModeSnapshot, Scope: map[string]string{"host": "db01"},
			Items: append([]ingest.Item{{Type: "vm", Name: "db01", Identity: db01.Identity}}, items...)})
		require.NoError(t, err)
		require.Empty(t, resp.Errors)
		return resp
	}
	endpointCI := func(port int) *store.CI {
		t.Helper()
		cis, err := st.ListCIs(ctx, store.CIFilter{Type: "endpoint", Name: "db01:" + jsonText(port)})
		require.NoError(t, err)
		if len(cis) == 0 {
			return nil
		}
		return &cis[0]
	}

	resp = send(
		endpoint(5432, "postgres"),                                    // 1: an application exposes it
		endpoint(6379, "redis", "192.0.2.11"),                         // 2: a known host connects in
		endpoint(135, "svchost", "198.51.100.9"),                      // 3: neither: skipped
		endpoint(49664, ""),                                           // 4: nothing at all: skipped
		endpoint(8080, "", "192.0.2.12", "203.0.113.7", "192.0.2.40"), // 5: one known peer, one unknown, one ambiguous
	)
	results := map[int]string{}
	for _, r := range resp.Items {
		results[r.Index] = r.Result
	}
	assert.Equal(t, map[int]string{0: "updated", 1: "created", 2: "created", 3: "skipped", 4: "skipped", 5: "created"}, results)
	assert.Equal(t, 2, resp.Counts.Skipped)
	assert.Nil(t, endpointCI(135))
	assert.Nil(t, endpointCI(49664))

	edges := func(port int, typ string) []string {
		t.Helper()
		rels, err := st.ListRelationships(ctx, store.RelationshipFilter{FromCI: endpointCI(port).ID, Type: typ})
		require.NoError(t, err)
		var to []string
		for _, r := range rels {
			to = append(to, r.ToCI)
		}
		return to
	}
	assert.Equal(t, []string{pg.ID}, edges(5432, "exposed_by"))
	assert.Equal(t, []string{ids["app01"]}, edges(6379, "consumed_by"), "the peer is the vm using the address")
	assert.Equal(t, []string{ids["app02"]}, edges(8080, "consumed_by"))
	// Only the written item's unresolved peers are listed, not the skipped ones'.
	require.Len(t, resp.Unresolved, 2)
	byAddr := map[string]ingest.Unresolved{}
	for _, u := range resp.Unresolved {
		byAddr[u.Address] = u
		assert.Equal(t, 5, u.Index)
		assert.Empty(t, u.Type, "the edge named no type")
	}
	assert.Equal(t, ingest.UnresolvedNoCI, byAddr["203.0.113.7"].Reason)
	assert.Equal(t, ingest.UnresolvedAmbiguous, byAddr["192.0.2.40"].Reason)
	assert.ElementsMatch(t, []string{"vm/lb-a", "vm/lb-b"}, byAddr["192.0.2.40"].Candidates)

	// The peer stops connecting: 6379 no longer qualifies, is skipped, and
	// goes stale like any CI the source stopped reporting.
	resp = send(endpoint(5432, "postgres"), endpoint(6379, "redis"), endpoint(8080, "", "192.0.2.12"))
	assert.Equal(t, 1, resp.Counts.Skipped)
	assert.Equal(t, 1, resp.Counts.Stale)
	assert.Equal(t, store.StatusStale, endpointCI(6379).Status)
	// It connects again: back to active.
	resp = send(endpoint(5432, "postgres"), endpoint(6379, "redis", "192.0.2.11"), endpoint(8080, "", "192.0.2.12"))
	assert.Equal(t, 1, resp.Counts.Revived)
	assert.Equal(t, store.StatusActive, endpointCI(6379).Status)

	// A typed target by address for a type found by the address itself.
	got := send(ingest.Item{Type: "endpoint", Name: "db01:9000",
		Identity:      map[string]json.RawMessage{"endpoint_ref": j(`"db01.example.local/tcp/9000"`)},
		Relationships: []ingest.Edge{{Type: "listens_on", To: db01}, {Type: "consumed_by", To: ingest.Ref{Type: "vm", Address: "192.0.2.12"}}},
		WhenLinked:    []string{"consumed_by"}})
	assert.Equal(t, ingest.ResultCreated, got.Items[1].Result)
	assert.Equal(t, []string{ids["app02"]}, edges(9000, "consumed_by"))

	// Bad requests fail the item: match on a direct target, a bad when_linked.
	bad := endpoint(7000, "")
	bad.Relationships = append(bad.Relationships, ingest.Edge{Type: "consumed_by",
		To: ingest.Ref{Address: "192.0.2.11", Match: map[string]json.RawMessage{"port": j(`1`)}}})
	resp, err = p.Process(ctx, agent, ingest.Request{Mode: ingest.ModeDelta, Scope: map[string]string{"host": "db01"}, Items: []ingest.Item{bad}})
	require.NoError(t, err)
	require.Len(t, resp.Errors, 1)
	assert.Contains(t, resp.Errors[0].Details[0], "match only narrows")
	bad = endpoint(7000, "", "192.0.2.11")
	bad.WhenLinked = []string{"Consumed By"}
	resp, err = p.Process(ctx, agent, ingest.Request{Mode: ingest.ModeDelta, Scope: map[string]string{"host": "db01"}, Items: []ingest.Item{bad}})
	require.NoError(t, err)
	require.Len(t, resp.Errors, 1)
}
