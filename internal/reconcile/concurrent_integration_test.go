// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package reconcile_test

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/soupyframe/ngcdb/ingest"
	"github.com/soupyframe/ngcdb/internal/store"
)

func meshAddr(i int) string { return fmt.Sprintf("192.0.2.%d", 11+i) }

func meshActor(i int) store.Actor {
	return store.Actor{Name: fmt.Sprintf("token:agent:mesh%02d", i), Source: "agent"}
}

// meshRun is what ngcdb-agent sends for host i of n hosts that all talk to
// each other: the host, which connects_to every other host's port 5432 by
// address, and its own endpoint on that port, consumed_by every other host.
// A round above 0 changes an observed value and the edges' attributes, so
// the run writes.
func meshRun(i, n, round int) ingest.Request {
	name := fmt.Sprintf("mesh%02d", i)
	fqdn := name + ".example.local"
	identity := map[string]json.RawMessage{"smbios_uuid": j(`"mesh-uuid-` + name + `"`), "fqdn": j(`"` + fqdn + `"`)}
	host := ingest.Item{Type: "vm", Name: name, Identity: identity,
		Observed: map[string]json.RawMessage{
			"ip_addresses": j(`["` + meshAddr(i) + `"]`),
			"memory_mb":    j(fmt.Sprint(8192 + round)),
		},
		Relationships: []ingest.Edge{}}
	endpoint := ingest.Item{Type: "endpoint", Name: name + ":5432",
		Identity:      map[string]json.RawMessage{"endpoint_ref": j(`"` + fqdn + `/tcp/5432"`)},
		Observed:      map[string]json.RawMessage{"protocol": j(`"tcp"`), "port": j(`5432`)},
		Relationships: []ingest.Edge{{Type: "listens_on", To: ingest.Ref{Type: "vm", Identity: identity}}},
		WhenLinked:    []string{"exposed_by", "consumed_by"}}
	for peer := range n {
		if peer == i {
			continue
		}
		host.Relationships = append(host.Relationships, ingest.Edge{Type: "connects_to",
			To: ingest.Ref{Type: "endpoint", Address: meshAddr(peer),
				Match: map[string]json.RawMessage{"protocol": j(`"tcp"`), "port": j(`5432`)}},
			Attributes: j(fmt.Sprintf(`{"processes": ["app%d"]}`, round))})
		endpoint.Relationships = append(endpoint.Relationships,
			ingest.Edge{Type: "consumed_by", To: ingest.Ref{Address: meshAddr(peer)}})
	}
	return ingest.Request{Mode: ingest.ModeSnapshot, Scope: map[string]string{"host": name},
		Items: []ingest.Item{host, endpoint}}
}

// Agents on hosts that talk to each other post at the same moment. Each run
// writes its own host and endpoint and has edges to the others': a run used
// to lock both ends of every edge, so two of them each held a CI the other
// waited for, and PostgreSQL rolled one back (a failed ingest run).
func TestConcurrentAgentRunsDoNotDeadlock(t *testing.T) {
	st, p := setup(t)
	p.StaleAfterRuns = 3
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	const hosts = 8

	// One at a time first. The hosts appear in the first pass, the endpoints
	// in the second (a peer that consumes one must exist), and by the third
	// every connection finds its endpoint.
	for pass := range 3 {
		for i := range hosts {
			resp, err := p.Process(ctx, meshActor(i), meshRun(i, hosts, 0))
			require.NoError(t, err)
			require.Empty(t, resp.Errors)
			if pass == 2 {
				require.Empty(t, resp.Unresolved)
				require.Equal(t, 2, resp.Counts.Unchanged)
			}
		}
	}

	// Then all at once: unchanged payloads in even rounds, changed values
	// and edge attributes in odd ones.
	for round := 1; round <= 12; round++ {
		payload := 0
		if round%2 == 1 {
			payload = round
		}
		resps := make([]ingest.Response, hosts)
		errs := make([]error, hosts)
		var wg sync.WaitGroup
		for i := range hosts {
			wg.Go(func() { resps[i], errs[i] = p.Process(ctx, meshActor(i), meshRun(i, hosts, payload)) })
		}
		wg.Wait()
		for i := range hosts {
			require.NoError(t, errs[i], "round %d, host %d", round, i)
			assert.Empty(t, resps[i].Errors, "round %d, host %d", round, i)
			assert.Empty(t, resps[i].Unresolved, "round %d, host %d", round, i)
		}
	}

	failed, err := st.ListIngestRuns(ctx, store.IngestRunFilter{Status: store.RunFailed})
	require.NoError(t, err)
	assert.Empty(t, failed)
	// Every host still connects to every other host's endpoint.
	edges, err := st.ListRelationships(ctx, store.RelationshipFilter{Type: "connects_to", Source: "agent"})
	require.NoError(t, err)
	assert.Len(t, edges, hosts*(hosts-1))
}
