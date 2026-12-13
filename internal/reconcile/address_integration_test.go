// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package reconcile_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/soupyframe/ngcdb/ingest"
	"github.com/soupyframe/ngcdb/internal/store"
)

// Edge targets by address: an agent sees only "this host
// connects to 192.0.2.21:5432", and ngcdb pairs it with the endpoint that
// listens there, through the CIs that use the address.
func TestEdgeTargetsByAddress(t *testing.T) {
	st, p := setup(t)
	ctx := context.Background()

	host := func(name string, ips ...string) ingest.Item {
		b, _ := json.Marshal(append([]string{}, ips...))
		return ingest.Item{Type: "vm", Name: name,
			Identity: map[string]json.RawMessage{"fqdn": j(`"` + name + `.example.local"`)},
			Observed: map[string]json.RawMessage{"ip_addresses": b}}
	}
	resp, err := p.Process(ctx, collector, ingest.Request{Mode: ingest.ModeSnapshot, Scope: map[string]string{"cluster": "pve-a"},
		Items: []ingest.Item{
			host("app01", "192.0.2.11"),
			host("db01", "192.0.2.21"),
			host("db02"),                             // found through its address record below
			host("lb-a", "192.0.2.40", "192.0.2.41"), // two load balancers share .40 and .41
			host("lb-b", "192.0.2.40", "192.0.2.41"),
		}})
	require.NoError(t, err)
	require.Empty(t, resp.Errors)
	ids := map[string]string{}
	for i, name := range []string{"app01", "db01", "db02", "lb-a", "lb-b"} {
		ids[name] = resp.Items[i].CIID
	}
	addr, db02 := "192.0.2.30", ids["db02"]
	_, err = st.CreateIPAddress(ctx, store.Actor{Name: "token:test", Source: "api"}, store.IPAddressInput{Address: &addr, CIID: &db02})
	require.NoError(t, err)

	// Endpoints as a collector reports them: each listens_on its host.
	endpoint := func(hostName, proto string, port int) ingest.Item {
		ref := hostName + ".example.local/" + proto + "/" + jsonText(port)
		return ingest.Item{Type: "endpoint", Name: ref,
			Identity: map[string]json.RawMessage{"endpoint_ref": j(`"` + ref + `"`)},
			Observed: map[string]json.RawMessage{"protocol": j(`"` + proto + `"`), "port": j(jsonText(port))},
			Relationships: []ingest.Edge{{Type: "listens_on", To: ingest.Ref{Type: "vm",
				Identity: map[string]json.RawMessage{"fqdn": j(`"` + hostName + `.example.local"`)}}}}}
	}
	traj := store.Actor{Name: "token:trajectory", Source: "trajectory"}
	resp, err = p.Process(ctx, traj, ingest.Request{Mode: ingest.ModeSnapshot, Scope: map[string]string{"trajectory": "dc1"},
		Items: []ingest.Item{
			endpoint("db01", "tcp", 5432), endpoint("db01", "tcp", 22), endpoint("db02", "tcp", 5432),
			endpoint("lb-a", "tcp", 443), endpoint("lb-b", "tcp", 443), endpoint("lb-a", "tcp", 8443),
		}})
	require.NoError(t, err)
	require.Empty(t, resp.Errors)
	endpointID := func(ref string) string {
		t.Helper()
		cis, err := st.ListCIs(ctx, store.CIFilter{Type: "endpoint", Name: ref})
		require.NoError(t, err)
		require.Len(t, cis, 1, ref)
		return cis[0].ID
	}

	to := func(address string, match string) ingest.Ref {
		r := ingest.Ref{Type: "endpoint", Address: address}
		if match != "" {
			require.NoError(t, json.Unmarshal([]byte(match), &r.Match))
		}
		return r
	}
	tcp := func(port int) string { return `{"protocol":"tcp","port":` + jsonText(port) + `}` }
	edges := []ingest.Edge{
		{Type: "connects_to", To: to("192.0.2.21", tcp(5432)), Attributes: j(`{"processes":["java"]}`)}, // 0: db01 by IP attribute
		{Type: "connects_to", To: to("192.0.2.30", tcp(5432))},                                          // 1: db02 by address record
		{Type: "connects_to", To: to("198.51.100.9", tcp(80))},                                          // 2: no CI uses it
		{Type: "connects_to", To: to("192.0.2.21", tcp(3306))},                                          // 3: db01 has no 3306
		{Type: "connects_to", To: to("192.0.2.40", tcp(443))},                                           // 4: both lbs listen
		{Type: "connects_to", To: to("192.0.2.41", tcp(8443))},                                          // 5: shared, only lb-a listens
		{Type: "connects_to", To: ingest.Ref{Type: "endpoint", Address: "192.0.2.21",
			Identity: map[string]json.RawMessage{"endpoint_ref": j(`"x"`)}}}, // 6: both
		{Type: "connects_to", To: ingest.Ref{Type: "vm", Address: "192.0.2.21"}}, // 7: finds the vm using it, which connects_to doesn't allow
		{Type: "connects_to", To: to("192.0.2.21", `{"colour":"red"}`)},          // 8: no such attribute
		{Type: "connects_to", To: to("db01.example.local", tcp(5432))},           // 9: not an address
		{Type: "connects_to", To: to("::ffff:192.0.2.21", `{"port":22}`)},        // 10: IPv4-mapped, match on port only
	}
	agentItem := host("app01", "192.0.2.11")
	agentItem.Relationships = edges
	agent := store.Actor{Name: "token:agent:app01", Source: "agent"}
	scope := map[string]string{"host": "app01.example.local"}
	resp, err = p.Process(ctx, agent, ingest.Request{Mode: ingest.ModeSnapshot, Scope: scope, Items: []ingest.Item{agentItem}})
	require.NoError(t, err)

	assert.Equal(t, 4, resp.Counts.RelationshipsCreated)
	assert.Equal(t, 3, resp.Counts.RelationshipsUnresolved)
	var errEdges []int
	for _, e := range resp.Errors {
		require.NotNil(t, e.Edge, "%+v", e)
		errEdges = append(errEdges, *e.Edge)
	}
	// Edge 7 resolves (to db01, the vm using the address) and fails only
	// when written, after the resolution errors.
	assert.Equal(t, []int{6, 8, 9, 7}, errEdges, "%+v", resp.Errors)
	assert.Contains(t, strings.Join(resp.Errors[1].Details, " "), "no attribute colour")
	assert.Contains(t, strings.Join(resp.Errors[3].Details, " "), `to CI type "vm" not in [endpoint]`)

	require.Len(t, resp.Unresolved, 3)
	assert.Equal(t, ingest.Unresolved{Index: 0, Edge: 2, Relationship: "connects_to", Type: "endpoint",
		Address: "198.51.100.9", Match: edges[2].To.Match, Reason: ingest.UnresolvedNoCI}, resp.Unresolved[0])
	assert.Equal(t, ingest.UnresolvedNoTarget, resp.Unresolved[1].Reason)
	assert.Equal(t, []string{"vm/db01"}, resp.Unresolved[1].Candidates)
	assert.Equal(t, ingest.UnresolvedAmbiguous, resp.Unresolved[2].Reason)
	assert.Equal(t, []string{"endpoint/lb-a.example.local/tcp/443", "endpoint/lb-b.example.local/tcp/443"}, resp.Unresolved[2].Candidates)

	rels, err := st.ListRelationships(ctx, store.RelationshipFilter{FromCI: ids["app01"], Type: "connects_to"})
	require.NoError(t, err)
	got := map[string]bool{}
	for _, r := range rels {
		got[r.ToCI] = true
	}
	assert.Equal(t, map[string]bool{
		endpointID("db01.example.local/tcp/5432"): true,
		endpointID("db02.example.local/tcp/5432"): true,
		endpointID("lb-a.example.local/tcp/8443"): true,
		endpointID("db01.example.local/tcp/22"):   true,
	}, got)

	// The run keeps its unknown dependencies for review; edge errors make
	// it partial, unknown dependencies alone don't.
	run, err := st.GetIngestRun(ctx, resp.RunID)
	require.NoError(t, err)
	assert.Equal(t, store.RunPartial, run.Status)
	var stored []ingest.Unresolved
	require.NoError(t, json.Unmarshal(run.Unresolved, &stored))
	assert.Equal(t, resp.Unresolved, stored)

	// Next run: the agent reports fewer connections, so the edges it no
	// longer resolves go, and the run succeeds although two edges found
	// nothing.
	agentItem.Relationships = []ingest.Edge{edges[1], edges[2], edges[3]}
	resp, err = p.Process(ctx, agent, ingest.Request{Mode: ingest.ModeSnapshot, Scope: scope, Items: []ingest.Item{agentItem}})
	require.NoError(t, err)
	assert.Empty(t, resp.Errors)
	assert.Equal(t, 2, resp.Counts.RelationshipsUnresolved)
	assert.Equal(t, 3, resp.Counts.RelationshipsDeleted)
	run, err = st.GetIngestRun(ctx, resp.RunID)
	require.NoError(t, err)
	assert.Equal(t, store.RunSucceeded, run.Status)

	// Re-sending the same request writes nothing.
	resp, err = p.Process(ctx, agent, ingest.Request{Mode: ingest.ModeSnapshot, Scope: scope, Items: []ingest.Item{agentItem}})
	require.NoError(t, err)
	assert.Zero(t, resp.Counts.RelationshipsCreated+resp.Counts.RelationshipsUpdated+resp.Counts.RelationshipsDeleted)
	assert.Equal(t, 1, resp.Counts.Unchanged)

	// A retired host's address finds nothing.
	retired := store.StatusRetired
	_, err = st.UpdateCI(ctx, store.Actor{Name: "token:test", Source: "api"}, ids["db02"], store.CIPatch{Status: &retired})
	require.NoError(t, err)
	resp, err = p.Process(ctx, agent, ingest.Request{Mode: ingest.ModeSnapshot, Scope: scope, Items: []ingest.Item{agentItem}})
	require.NoError(t, err)
	assert.Equal(t, 3, resp.Counts.RelationshipsUnresolved)
	assert.Equal(t, ingest.UnresolvedNoCI, resp.Unresolved[0].Reason)
}

func jsonText(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
