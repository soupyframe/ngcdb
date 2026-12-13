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

// Edge targets by name: the agent knows only the process
// listening on a port, and the server picks the application of that name,
// preferring the one deployed_on the endpoint's host.
func TestEdgeTargetsByName(t *testing.T) {
	st, p := setup(t)
	ctx := context.Background()
	api := store.Actor{Name: "token:test", Source: "api"}

	fqdn := func(name string) map[string]json.RawMessage {
		return map[string]json.RawMessage{"fqdn": j(`"` + name + `.example.local"`)}
	}
	resp, err := p.Process(ctx, collector, ingest.Request{Mode: ingest.ModeSnapshot, Scope: map[string]string{"cluster": "pve-a"},
		Items: []ingest.Item{{Type: "vm", Name: "db01", Identity: fqdn("db01")}, {Type: "vm", Name: "db02", Identity: fqdn("db02")},
			{Type: "vm", Name: "app01", Identity: fqdn("app01")}}})
	require.NoError(t, err)
	require.Empty(t, resp.Errors)
	hosts := map[string]string{"db01": resp.Items[0].CIID, "db02": resp.Items[1].CIID, "app01": resp.Items[2].CIID}

	app := func(name string, intended string, on ...string) string {
		in := map[string]json.RawMessage{}
		if intended != "" {
			require.NoError(t, json.Unmarshal([]byte(intended), &in))
		}
		c, err := st.CreateCI(ctx, api, store.NewCI{Type: "application", Name: name, Intended: in})
		require.NoError(t, err)
		for _, h := range on {
			_, _, err := st.PutRelationship(ctx, api, store.NewRelationship{Type: "deployed_on", FromCI: c.ID, ToCI: hosts[h], Kind: schema.Intended}, false)
			require.NoError(t, err)
		}
		return c.ID
	}
	pgDB01 := app("postgres", "", "db01")
	app("postgres", "", "db02")
	redis := app("Redis", "")                 // placed nowhere: the only one of its name
	app("memcached", "")                      // two placed nowhere: ambiguous
	app("memcached", "")                      //
	app("haproxy", `{"listen_ports": [443]}`) // listen_ports rules port 80 out
	nginx := app("nginx", `{"listen_ports": [80, 443]}`, "app01")

	endpoint := func(host string, port int, process string) ingest.Item {
		ref := host + ".example.local/tcp/" + jsonText(port)
		return ingest.Item{Type: "endpoint", Name: ref,
			Identity: map[string]json.RawMessage{"endpoint_ref": j(`"` + ref + `"`)},
			Observed: map[string]json.RawMessage{"protocol": j(`"tcp"`), "port": j(jsonText(port))},
			Relationships: []ingest.Edge{
				// The name edge comes first: the server still resolves it after listens_on.
				{Type: "exposed_by", To: ingest.Ref{Type: "application", Name: process,
					Match: map[string]json.RawMessage{"listen_ports": j(jsonText(port))}}},
				{Type: "listens_on", To: ingest.Ref{Type: "vm", Identity: fqdn(host)}},
			}}
	}
	agent := store.Actor{Name: "token:agent", Source: "agent"}
	send := func(items ...ingest.Item) ingest.Response {
		resp, err := p.Process(ctx, agent, ingest.Request{Mode: ingest.ModeSnapshot, Scope: map[string]string{"host": "all"}, Items: items})
		require.NoError(t, err)
		require.Empty(t, resp.Errors)
		return resp
	}
	resp = send(
		endpoint("db01", 5432, "postgres"),    // 0: the one on db01
		endpoint("app01", 6379, "redis"),      // 1: Redis, any case
		endpoint("app01", 443, "nginx"),       // 2: deployed_on app01, port listed
		endpoint("app01", 11211, "memcached"), // 3: ambiguous
		endpoint("app01", 80, "haproxy"),      // 4: ruled out by listen_ports
		endpoint("app01", 5432, "postgres"),   // 5: both placed elsewhere
		endpoint("db01", 22, "sshd"),          // 6: no CI has the name: nothing said
	)
	exposedBy := func(i int) []string {
		rels, err := st.ListRelationships(ctx, store.RelationshipFilter{FromCI: resp.Items[i].CIID, Type: "exposed_by"})
		require.NoError(t, err)
		var to []string
		for _, r := range rels {
			to = append(to, r.ToCI)
		}
		return to
	}
	assert.Equal(t, []string{pgDB01}, exposedBy(0))
	assert.Equal(t, []string{redis}, exposedBy(1))
	assert.Equal(t, []string{nginx}, exposedBy(2))
	for i := 3; i <= 6; i++ {
		assert.Empty(t, exposedBy(i), "endpoint %d", i)
	}
	assert.Equal(t, 3, resp.Counts.RelationshipsUnresolved)
	require.Len(t, resp.Unresolved, 3)
	got := map[int]ingest.Unresolved{}
	for _, u := range resp.Unresolved {
		got[u.Index] = u
		assert.Equal(t, 0, u.Edge, "the edge's position in the request")
		assert.Empty(t, u.Address)
	}
	assert.Equal(t, ingest.UnresolvedAmbiguous, got[3].Reason)
	assert.Equal(t, []string{"application/memcached", "application/memcached"}, got[3].Candidates)
	assert.Equal(t, ingest.UnresolvedNoTarget, got[4].Reason)
	assert.Equal(t, "haproxy", got[4].Name)
	assert.Equal(t, ingest.UnresolvedNoTarget, got[5].Reason)
	assert.Len(t, got[5].Candidates, 2)

	run, err := st.GetIngestRun(ctx, resp.RunID)
	require.NoError(t, err)
	var stored []ingest.Unresolved
	require.NoError(t, json.Unmarshal(run.Unresolved, &stored))
	assert.Equal(t, resp.Unresolved, stored, "kept on the run for review")
	assert.Equal(t, store.RunSucceeded, run.Status, "not errors")

	// Retiring Redis unlinks it on the next snapshot, without a word.
	retired := store.StatusRetired
	_, err = st.UpdateCI(ctx, api, redis, store.CIPatch{Status: &retired})
	require.NoError(t, err)
	resp = send(endpoint("app01", 6379, "redis"))
	assert.Empty(t, exposedBy(0))
	assert.Empty(t, resp.Unresolved)

	// An unknown type or a bad match key is the edge's error.
	bad := endpoint("db01", 5432, "postgres")
	bad.Relationships[0].To.Type = "nonesuch"
	resp, err = p.Process(ctx, agent, ingest.Request{Mode: ingest.ModeDelta, Scope: map[string]string{"host": "all"}, Items: []ingest.Item{bad}})
	require.NoError(t, err)
	require.Len(t, resp.Errors, 1)
	assert.Contains(t, resp.Errors[0].Details, `unknown CI type "nonesuch"`)
	bad = endpoint("db01", 5432, "postgres")
	bad.Relationships[0].To.Match = map[string]json.RawMessage{"nonesuch": j(`1`)}
	resp, err = p.Process(ctx, agent, ingest.Request{Mode: ingest.ModeDelta, Scope: map[string]string{"host": "all"}, Items: []ingest.Item{bad}})
	require.NoError(t, err)
	require.Len(t, resp.Errors, 1)
	assert.Contains(t, resp.Errors[0].Details, `match: CI type "application" has no attribute nonesuch`)
}

// An application named for its purpose is found by a process it lists
// (x-ngcdb-name-keys: [name, processes] on the infra pack's application),
// with the same placement rule as a name.
func TestEdgeTargetsByProcess(t *testing.T) {
	st, p := setup(t)
	ctx := context.Background()
	api := store.Actor{Name: "token:test", Source: "api"}

	fqdn := func(name string) map[string]json.RawMessage {
		return map[string]json.RawMessage{"fqdn": j(`"` + name + `.example.local"`)}
	}
	resp, err := p.Process(ctx, collector, ingest.Request{Mode: ingest.ModeSnapshot, Scope: map[string]string{"cluster": "pve-a"},
		Items: []ingest.Item{{Type: "vm", Name: "sql01", Identity: fqdn("sql01")}, {Type: "vm", Name: "lb01", Identity: fqdn("lb01")},
			{Type: "vm", Name: "lb02", Identity: fqdn("lb02")}}})
	require.NoError(t, err)
	require.Empty(t, resp.Errors)
	hosts := map[string]string{"sql01": resp.Items[0].CIID, "lb01": resp.Items[1].CIID, "lb02": resp.Items[2].CIID}

	app := func(name, intended string, on ...string) string {
		in := map[string]json.RawMessage{}
		require.NoError(t, json.Unmarshal([]byte(intended), &in))
		c, err := st.CreateCI(ctx, api, store.NewCI{Type: "application", Name: name, Intended: in})
		require.NoError(t, err)
		for _, h := range on {
			_, _, err := st.PutRelationship(ctx, api, store.NewRelationship{Type: "deployed_on", FromCI: c.ID, ToCI: hosts[h], Kind: schema.Intended}, false)
			require.NoError(t, err)
		}
		return c.ID
	}
	mssql := app("mssql-sql01", `{"processes": ["sqlservr"]}`, "sql01")
	shop := app("haproxy-shop", `{"processes": ["haproxy"]}`, "lb01")
	web := app("haproxy-web", `{"processes": ["HAProxy"]}`, "lb02")
	app("sqlagent-docs", `{"product": "sqlagent"}`) // product is not a name key

	endpoint := func(host string, port int, process string) ingest.Item {
		ref := host + ".example.local/tcp/" + jsonText(port)
		return ingest.Item{Type: "endpoint", Name: ref,
			Identity: map[string]json.RawMessage{"endpoint_ref": j(`"` + ref + `"`)},
			Observed: map[string]json.RawMessage{"protocol": j(`"tcp"`), "port": j(jsonText(port))},
			Relationships: []ingest.Edge{
				{Type: "listens_on", To: ingest.Ref{Type: "vm", Identity: fqdn(host)}},
				{Type: "exposed_by", To: ingest.Ref{Type: "application", Name: process}},
			}}
	}
	agent := store.Actor{Name: "token:agent", Source: "agent"}
	resp, err = p.Process(ctx, agent, ingest.Request{Mode: ingest.ModeSnapshot, Scope: map[string]string{"host": "all"}, Items: []ingest.Item{
		endpoint("sql01", 1433, "sqlservr"), // 0: by process
		endpoint("lb01", 443, "haproxy"),    // 1: the one deployed_on lb01
		endpoint("lb02", 443, "haproxy"),    // 2: the one on lb02, any case
		endpoint("sql01", 1434, "sqlagent"), // 3: no CI is known by it
		endpoint("sql01", 1435, "mssql-sql01"),
	}})
	require.NoError(t, err)
	require.Empty(t, resp.Errors)
	exposedBy := func(i int) []string {
		rels, err := st.ListRelationships(ctx, store.RelationshipFilter{FromCI: resp.Items[i].CIID, Type: "exposed_by"})
		require.NoError(t, err)
		var to []string
		for _, r := range rels {
			to = append(to, r.ToCI)
		}
		return to
	}
	assert.Equal(t, []string{mssql}, exposedBy(0))
	assert.Equal(t, []string{shop}, exposedBy(1))
	assert.Equal(t, []string{web}, exposedBy(2))
	assert.Empty(t, exposedBy(3))
	assert.Equal(t, []string{mssql}, exposedBy(4), "its own name still counts")
	assert.Empty(t, resp.Unresolved)

	// A process both applications list, from a host neither is on: ambiguous.
	resp, err = p.Process(ctx, agent, ingest.Request{Mode: ingest.ModeDelta, Scope: map[string]string{"host": "all"},
		Items: []ingest.Item{endpoint("sql01", 8443, "haproxy")}})
	require.NoError(t, err)
	require.Len(t, resp.Unresolved, 1)
	assert.Equal(t, ingest.UnresolvedNoTarget, resp.Unresolved[0].Reason, "both are placed elsewhere")
	assert.Equal(t, []string{"application/haproxy-shop", "application/haproxy-web"}, resp.Unresolved[0].Candidates)
}
