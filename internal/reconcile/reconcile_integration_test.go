// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package reconcile_test

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/soupyframe/ngcdb/ingest"
	"github.com/soupyframe/ngcdb/internal/reconcile"
	"github.com/soupyframe/ngcdb/internal/schema"
	"github.com/soupyframe/ngcdb/internal/store"
	"github.com/soupyframe/ngcdb/internal/store/storetest"
)

func TestMain(m *testing.M) { storetest.Main(m) }

var collector = store.Actor{Name: "token:collector", Source: "proxmox"}

func setup(t *testing.T) (*store.Store, *reconcile.Processor) {
	t.Helper()
	st, _ := storetest.New(t)
	return setupOn(t, st)
}

// setupOn applies the infra pack to st.
func setupOn(t *testing.T, st *store.Store) (*store.Store, *reconcile.Processor) {
	t.Helper()
	_, file, _, _ := runtime.Caller(0)
	pack, err := schema.LoadPaths(filepath.Join(filepath.Dir(file), "..", "..", "schema-packs", "infra"))
	require.NoError(t, err)
	a := store.Actor{Name: "token:test", Source: "api"}
	for _, ct := range pack.CITypes {
		_, _, err := st.PutCIType(context.Background(), a, ct, false)
		require.NoError(t, err)
	}
	for _, rt := range pack.RelationshipTypes {
		_, _, err := st.PutRelationshipType(context.Background(), a, rt, false)
		require.NoError(t, err)
	}
	// Most tests stale a CI on its first missed run; TestStaleAfterMissedRuns
	// covers the default.
	return st, &reconcile.Processor{Store: st, StaleAfterRuns: 1}
}

func j(s string) json.RawMessage { return json.RawMessage(s) }

// node is a hypervisor host as the Proxmox collector reports it: a server
// with the observed role hypervisor.
func node(name, uuid string) ingest.Item {
	return ingest.Item{Type: "server", Name: name,
		Identity: map[string]json.RawMessage{"dmi_uuid": j(`"` + uuid + `"`), "fqdn": j(`"` + name + `.example.local"`)},
		Observed: map[string]json.RawMessage{"role": j(`["hypervisor"]`), "cpu_cores": j(`32`)}}
}

func vm(name, uuid, onNodeUUID string, vcpus int) ingest.Item {
	b, _ := json.Marshal(vcpus)
	return ingest.Item{Type: "vm", Name: name,
		Identity: map[string]json.RawMessage{"smbios_uuid": j(`"` + uuid + `"`), "fqdn": j(`"` + name + `.example.local"`)},
		Observed: map[string]json.RawMessage{"vcpus": b, "power_state": j(`"running"`)},
		Relationships: []ingest.Edge{{Type: "runs_on", To: ingest.Ref{Type: "server",
			Identity: map[string]json.RawMessage{"dmi_uuid": j(`"` + onNodeUUID + `"`)}}}}}
}

func TestSnapshotLifecycle(t *testing.T) {
	st, p := setup(t)
	ctx := context.Background()
	scope := map[string]string{"cluster": "pve-a"}

	// The VM is listed before its node: edges are resolved after all items.
	req := ingest.Request{Mode: ingest.ModeSnapshot, Scope: scope, Items: []ingest.Item{
		vm("app01", "vm-uuid-1", "node-uuid-1", 4),
		vm("app02", "vm-uuid-2", "node-uuid-1", 2),
		node("hv-01", "node-uuid-1"),
	}}
	resp, err := p.Process(ctx, collector, req)
	require.NoError(t, err)
	assert.Empty(t, resp.Errors)
	assert.Equal(t, 3, resp.Counts.Created)
	assert.Equal(t, 2, resp.Counts.RelationshipsCreated)

	// Idempotent: the same payload changes nothing and logs nothing.
	app01 := resp.Items[0].CIID
	before, err := st.History(ctx, app01, 100)
	require.NoError(t, err)
	resp, err = p.Process(ctx, collector, req)
	require.NoError(t, err)
	assert.Equal(t, 3, resp.Counts.Unchanged)
	assert.Zero(t, resp.Counts.RelationshipsCreated+resp.Counts.RelationshipsUpdated+resp.Counts.RelationshipsDeleted)
	after, err := st.History(ctx, app01, 100)
	require.NoError(t, err)
	assert.Equal(t, len(before), len(after))

	// The VM was renamed in DNS but kept its SMBIOS UUID: same CI, updated.
	renamed := vm("app01-new", "vm-uuid-1", "node-uuid-1", 8)
	req.Items = []ingest.Item{renamed, node("hv-01", "node-uuid-1")}
	resp, err = p.Process(ctx, collector, req)
	require.NoError(t, err)
	assert.Equal(t, app01, resp.Items[0].CIID)
	assert.Equal(t, ingest.ResultUpdated, resp.Items[0].Result)
	// app02 is missing from this snapshot: stale.
	assert.Equal(t, 1, resp.Counts.Stale)
	app02, err := st.ListCIs(ctx, store.CIFilter{Type: "vm", Name: "app02"})
	require.NoError(t, err)
	require.Len(t, app02, 1)
	assert.Equal(t, store.StatusStale, app02[0].Status)

	got, err := st.GetCI(ctx, app01)
	require.NoError(t, err)
	assert.JSONEq(t, `8`, string(got.Attributes["vcpus"].Observed.Value))
	assert.Equal(t, "proxmox", got.Attributes["vcpus"].Observed.Source)

	// app02 comes back: revived.
	req.Items = append(req.Items, vm("app02", "vm-uuid-2", "node-uuid-1", 2))
	resp, err = p.Process(ctx, collector, req)
	require.NoError(t, err)
	assert.Equal(t, 1, resp.Counts.Revived)
}

func TestSnapshotWithFailuresSkipsStale(t *testing.T) {
	_, p := setup(t)
	ctx := context.Background()
	scope := map[string]string{"cluster": "pve-b"}
	_, err := p.Process(ctx, collector, ingest.Request{Scope: scope, Items: []ingest.Item{node("hv-02", "n2"), node("hv-03", "n3")}})
	require.NoError(t, err)

	bad := node("hv-03", "n3")
	bad.Observed = map[string]json.RawMessage{"cpu_cores": j(`"lots"`)}
	resp, err := p.Process(ctx, collector, ingest.Request{Scope: scope, Items: []ingest.Item{bad}})
	require.NoError(t, err)
	assert.Equal(t, 1, resp.Counts.Failed)
	assert.True(t, resp.StaleSkipped)
	assert.Zero(t, resp.Counts.Stale, "hv-02 must not go stale on a partly failed run")
	require.Len(t, resp.Errors, 1)
	assert.Contains(t, resp.Errors[0].Details[0], "cpu_cores")
}

// Two items of one request matching the same CI (a VM restored beside its
// original keeps its SMBIOS UUID) must not take turns writing it: the
// second fails, and a run that sends them again changes nothing.
func TestItemsSharingIdentityDontFlap(t *testing.T) {
	st, p := setup(t)
	ctx := context.Background()
	scope := map[string]string{"cluster": "pve-dup"}
	a := vm("app01", "dup-uuid", "n9", 2)
	b := vm("app01", "dup-uuid", "n9", 4)
	b.Identity["fqdn"] = j(`"app01-restored.example.local"`)
	req := ingest.Request{Scope: scope, Items: []ingest.Item{node("hv-09", "n9"), a, b}}

	resp, err := p.Process(ctx, collector, req)
	require.NoError(t, err)
	assert.Equal(t, 1, resp.Counts.Failed)
	assert.True(t, resp.StaleSkipped)
	require.Len(t, resp.Errors, 1)
	assert.Equal(t, 2, resp.Errors[0].Index)
	assert.Contains(t, resp.Errors[0].Error, `item 1 (vm "app01")`)
	assert.Equal(t, ingest.ResultFailed, resp.Items[2].Result)
	assert.Empty(t, resp.Items[2].CIID)

	c, err := st.GetCI(ctx, resp.Items[1].CIID)
	require.NoError(t, err)
	assert.JSONEq(t, `2`, string(c.Attributes["vcpus"].Observed.Value), "the first item's values stay")

	again, err := p.Process(ctx, collector, req)
	require.NoError(t, err)
	assert.Equal(t, 1, again.Counts.Failed)
	assert.Zero(t, again.Counts.Updated, "nothing flips back and forth")
}

func TestEdgeMovesWithVM(t *testing.T) {
	st, p := setup(t)
	ctx := context.Background()
	scope := map[string]string{"cluster": "pve-c"}
	nodes := []ingest.Item{node("hv-04", "n4"), node("hv-05", "n5")}

	resp, err := p.Process(ctx, collector, ingest.Request{Scope: scope, Items: append(nodes, vm("db01", "v9", "n4", 2))})
	require.NoError(t, err)
	vmID := resp.Items[2].CIID

	// Live-migrated to hv-05: the old observed runs_on edge is replaced.
	resp, err = p.Process(ctx, collector, ingest.Request{Scope: scope, Items: append(nodes, vm("db01", "v9", "n5", 2))})
	require.NoError(t, err)
	assert.Empty(t, resp.Errors)
	assert.Equal(t, 1, resp.Counts.RelationshipsDeleted)
	assert.Equal(t, 1, resp.Counts.RelationshipsCreated)

	rels, err := st.ListRelationships(ctx, store.RelationshipFilter{FromCI: vmID, Type: "runs_on"})
	require.NoError(t, err)
	require.Len(t, rels, 1)
	assert.Equal(t, resp.Items[1].CIID, rels[0].ToCI)
}

func TestRequestValidation(t *testing.T) {
	_, p := setup(t)
	ctx := context.Background()
	_, err := p.Process(ctx, collector, ingest.Request{Mode: ingest.ModeSnapshot})
	_, ok := schema.AsProblems(err)
	assert.True(t, ok, "a snapshot without scope is rejected")

	resp, err := p.Process(ctx, collector, ingest.Request{Scope: map[string]string{"ci_type": "vm"}, Items: []ingest.Item{node("hv-09", "n9")}})
	require.NoError(t, err)
	assert.Equal(t, 1, resp.Counts.Failed, "item outside ci_type scope")

	_, err = p.Process(ctx, store.Actor{Name: "x", Source: "Bad Source"}, ingest.Request{Mode: ingest.ModeDelta})
	assert.Error(t, err)
}

// Two clusters each have a different VM called "web01". The name is only a
// label: without a matching identity value they must stay two CIs, and
// re-sending either snapshot must change nothing.
func TestSameNameInDifferentClustersStaysSeparate(t *testing.T) {
	_, p := setup(t)
	ctx := context.Background()
	web01 := func(uuid, mac string) ingest.Item {
		return ingest.Item{Type: "vm", Name: "web01",
			Identity: map[string]json.RawMessage{"smbios_uuid": j(`"` + uuid + `"`), "primary_mac": j(`"` + mac + `"`)},
			Observed: map[string]json.RawMessage{"vcpus": j(`2`)}}
	}
	reqA := ingest.Request{Scope: map[string]string{"cluster": "pve-a"},
		Items: []ingest.Item{web01("aaaaaaaa-0000-4000-8000-000000000001", "bc:24:11:00:00:01")}}
	reqB := ingest.Request{Scope: map[string]string{"cluster": "pve-b"},
		Items: []ingest.Item{web01("bbbbbbbb-0000-4000-8000-000000000002", "bc:24:11:00:00:02")}}

	a, err := p.Process(ctx, collector, reqA)
	require.NoError(t, err)
	b, err := p.Process(ctx, collector, reqB)
	require.NoError(t, err)
	assert.Equal(t, ingest.ResultCreated, b.Items[0].Result)
	assert.NotEqual(t, a.Items[0].CIID, b.Items[0].CIID, "same name, different machines")

	a2, err := p.Process(ctx, collector, reqA)
	require.NoError(t, err)
	assert.Equal(t, a.Items[0].CIID, a2.Items[0].CIID)
	assert.Equal(t, ingest.ResultUnchanged, a2.Items[0].Result)

	// A sender that does mean "match by name" says so in identity.
	byName := ingest.Item{Type: "vm", Name: "solo01", Identity: map[string]json.RawMessage{"name": j(`"solo01"`)}}
	scope := map[string]string{"cluster": "pve-n"}
	n1, err := p.Process(ctx, collector, ingest.Request{Scope: scope, Items: []ingest.Item{byName}})
	require.NoError(t, err)
	n2, err := p.Process(ctx, collector, ingest.Request{Scope: scope, Items: []ingest.Item{byName}})
	require.NoError(t, err)
	assert.Equal(t, n1.Items[0].CIID, n2.Items[0].CIID)
}

// A retired CI that a collector observes again exists after all: it goes back
// to active rather than staying hidden from the inventory.
func TestRetiredCIObservedAgainIsRevived(t *testing.T) {
	st, p := setup(t)
	ctx := context.Background()
	scope := map[string]string{"cluster": "pve-r"}
	req := ingest.Request{Scope: scope, Items: []ingest.Item{node("hv-07", "n7"), vm("app09", "v-app09", "n7", 2)}}
	resp, err := p.Process(ctx, collector, req)
	require.NoError(t, err)
	id := resp.Items[1].CIID

	retired := store.StatusRetired
	_, err = st.UpdateCI(ctx, store.Actor{Name: "token:test", Source: "api"}, id, store.CIPatch{Status: &retired})
	require.NoError(t, err)

	resp, err = p.Process(ctx, collector, req)
	require.NoError(t, err)
	assert.Equal(t, id, resp.Items[1].CIID)
	assert.Equal(t, 1, resp.Counts.Revived)
	got, err := st.GetCI(ctx, id)
	require.NoError(t, err)
	assert.Equal(t, store.StatusActive, got.Status)
}

// A planned CI (made before the machine is built, then deployed by
// Ansible) that a collector observes is the same CI, matched by its
// intended FQDN, and goes active: it has been built. The status change is
// logged as the collector's, and it is not counted as revived.
func TestPlannedCIObservedGoesActive(t *testing.T) {
	st, p := setup(t)
	ctx := context.Background()
	planned, err := st.CreateCI(ctx, store.Actor{Name: "user:alice", Source: "ui"}, store.NewCI{
		Type: "vm", Name: "app10", Status: store.StatusPlanned,
		Intended: map[string]json.RawMessage{"fqdn": j(`"app10.example.local"`), "vcpus": j(`4`)},
	})
	require.NoError(t, err)

	scope := map[string]string{"cluster": "pve-p"}
	req := ingest.Request{Scope: scope, Items: []ingest.Item{node("hv-08", "n8"), vm("app10", "v-app10", "n8", 4)}}
	resp, err := p.Process(ctx, collector, req)
	require.NoError(t, err)
	require.Len(t, resp.Items, 2)
	assert.Equal(t, planned.ID, resp.Items[1].CIID)
	assert.Equal(t, ingest.ResultUpdated, resp.Items[1].Result)
	assert.Equal(t, 0, resp.Counts.Revived)

	got, err := st.GetCI(ctx, planned.ID)
	require.NoError(t, err)
	assert.Equal(t, store.StatusActive, got.Status)

	hist, err := st.History(ctx, planned.ID, 100)
	require.NoError(t, err)
	var statusChange *store.Change
	for i, c := range hist {
		for _, d := range c.Diff {
			if c.Entity == "ci" && c.Op == "update" && d.Field == "status" {
				statusChange = &hist[i]
				assert.JSONEq(t, `"planned"`, string(d.Old))
				assert.JSONEq(t, `"active"`, string(d.New))
			}
		}
	}
	require.NotNil(t, statusChange, "status change in change_log")
	assert.Equal(t, collector.Name, statusChange.Actor)
	assert.Equal(t, collector.Source, statusChange.Source)

	// The same payload again writes nothing.
	resp, err = p.Process(ctx, collector, req)
	require.NoError(t, err)
	assert.Equal(t, ingest.ResultUnchanged, resp.Items[1].Result)
}

// Two runs for the same source and scope at once must not both create the
// same new CI: the second waits for the first, then finds its CI.
func TestConcurrentRunsForOneScopeCreateOneCI(t *testing.T) {
	st, p := setup(t)
	ctx := context.Background()
	const rounds = 10
	for i := range rounds {
		name := fmt.Sprintf("race%02d", i)
		req := ingest.Request{Mode: ingest.ModeDelta, Scope: map[string]string{"cluster": "pve-a"},
			Items: []ingest.Item{vm(name, "uuid-"+name, "no-such-node", 2)}}
		var wg sync.WaitGroup
		errs := make([]error, 2)
		for g := range errs {
			wg.Go(func() { _, errs[g] = p.Process(ctx, collector, req) })
		}
		wg.Wait()
		for _, err := range errs {
			require.NoError(t, err)
		}
	}
	cis, err := st.ListCIs(ctx, store.CIFilter{Type: "vm"})
	require.NoError(t, err)
	assert.Len(t, cis, rounds, "one CI per item, however the runs interleave")
}

// Two sources reporting the same new machine at once must not create two
// CIs: the scope lock doesn't serialise them, the identity locks do. Each run
// lists the two machines in the other's order, and only one source sends
// both identity keys, so the runs want overlapping lock sets in different
// orders: they must still not deadlock.
func TestConcurrentSourcesCreateOneCI(t *testing.T) {
	st, p := setup(t)
	ctx := context.Background()
	other := store.Actor{Name: "token:other", Source: "ansible"}
	const rounds = 10
	for i := range rounds {
		a := fmt.Sprintf("dup%02da", i)
		b := fmt.Sprintf("dup%02db", i)
		onlyUUID := func(it ingest.Item) ingest.Item {
			it.Identity = map[string]json.RawMessage{"smbios_uuid": it.Identity["smbios_uuid"]}
			it.Relationships = nil
			return it
		}
		reqs := []struct {
			actor store.Actor
			req   ingest.Request
		}{
			{collector, ingest.Request{Mode: ingest.ModeDelta, Scope: map[string]string{"cluster": "pve-a"},
				Items: []ingest.Item{vm(a, "uuid-"+a, "no-such-node", 2), vm(b, "uuid-"+b, "no-such-node", 2)}}},
			{other, ingest.Request{Mode: ingest.ModeDelta, Scope: map[string]string{"site": "dc1"},
				Items: []ingest.Item{onlyUUID(vm(b, "uuid-"+b, "", 2)), onlyUUID(vm(a, "uuid-"+a, "", 2))}}},
		}
		var wg sync.WaitGroup
		errs := make([]error, len(reqs))
		for g, r := range reqs {
			wg.Go(func() { _, errs[g] = p.Process(ctx, r.actor, r.req) })
		}
		wg.Wait()
		for _, err := range errs {
			require.NoError(t, err)
		}
	}
	cis, err := st.ListCIs(ctx, store.CIFilter{Type: "vm"})
	require.NoError(t, err)
	assert.Len(t, cis, 2*rounds, "one CI per machine, whichever source got there first")
}

// A delta that omits relationships leaves the source's edges alone; only an
// explicit empty list clears them. Decoded from JSON, as the API does.
func TestDeltaWithoutRelationshipsKeepsEdges(t *testing.T) {
	st, p := setup(t)
	ctx := context.Background()
	scope := map[string]string{"cluster": "pve-a"}
	_, err := p.Process(ctx, collector, ingest.Request{Mode: ingest.ModeSnapshot, Scope: scope,
		Items: []ingest.Item{node("hv-01", "node-uuid-1"), vm("app01", "vm-uuid-1", "node-uuid-1", 2)}})
	require.NoError(t, err)

	edges := func() int {
		rels, err := st.ListRelationships(ctx, store.RelationshipFilter{Type: "runs_on"})
		require.NoError(t, err)
		return len(rels)
	}
	require.Equal(t, 1, edges())

	delta := func(relationships string) ingest.Response {
		t.Helper()
		var req ingest.Request
		require.NoError(t, json.Unmarshal([]byte(`{"mode":"delta","items":[{"type":"vm",
			"identity":{"smbios_uuid":"vm-uuid-1"},"observed":{"vcpus":4}`+relationships+`}]}`), &req))
		resp, err := p.Process(ctx, collector, req)
		require.NoError(t, err)
		require.Empty(t, resp.Errors)
		return resp
	}
	assert.Zero(t, delta(``).Counts.RelationshipsDeleted, "absent: edges untouched")
	assert.Equal(t, 1, edges())
	assert.Zero(t, delta(`,"relationships":null`).Counts.RelationshipsDeleted, "null: edges untouched")
	assert.Equal(t, 1, edges())
	assert.Equal(t, 1, delta(`,"relationships":[]`).Counts.RelationshipsDeleted, "empty list clears")
	assert.Zero(t, edges())

	// A Go sender's empty slice survives encoding, so it clears too.
	b, err := json.Marshal(ingest.Item{Relationships: []ingest.Edge{}})
	require.NoError(t, err)
	assert.Contains(t, string(b), `"relationships":[]`)
}

// By default a CI goes stale only after DefaultStaleAfterRuns consecutive
// snapshots miss it; being seen again resets the count.
func TestStaleAfterMissedRuns(t *testing.T) {
	st, _ := setup(t)
	p := &reconcile.Processor{Store: st}
	ctx := context.Background()
	scope := map[string]string{"cluster": "pve-a"}
	snapshot := func(items ...ingest.Item) ingest.Response {
		t.Helper()
		resp, err := p.Process(ctx, collector, ingest.Request{Mode: ingest.ModeSnapshot, Scope: scope, Items: items})
		require.NoError(t, err)
		require.Empty(t, resp.Errors)
		return resp
	}
	status := func(name string) string {
		t.Helper()
		cis, err := st.ListCIs(ctx, store.CIFilter{Type: "server", Name: name})
		require.NoError(t, err)
		require.Len(t, cis, 1)
		return cis[0].Status
	}
	hv1, hv2 := node("hv-01", "node-uuid-1"), node("hv-02", "node-uuid-2")
	snapshot(hv1, hv2)

	require.Equal(t, 3, reconcile.DefaultStaleAfterRuns)
	assert.Zero(t, snapshot(hv1).Counts.Stale, "first miss")
	assert.Zero(t, snapshot(hv1).Counts.Stale, "second miss")
	assert.Equal(t, store.StatusActive, status("hv-02"))
	assert.Equal(t, 1, snapshot(hv1).Counts.Stale, "third miss")
	assert.Equal(t, store.StatusStale, status("hv-02"))

	// Seen again: active, and the count starts over.
	assert.Equal(t, 1, snapshot(hv1, hv2).Counts.Revived)
	assert.Zero(t, snapshot(hv1).Counts.Stale)
	assert.Equal(t, store.StatusActive, status("hv-02"))
}

// A removed VM goes stale although its agent reported it too: the agent went
// with the VM, so it never sends the snapshot that would miss it, and counts
// only until it has been quiet for QuietAfter.
func TestStaleOnceTheOtherSourceIsQuiet(t *testing.T) {
	st, dsn := storetest.New(t)
	setupOn(t, st)
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	require.NoError(t, err)
	defer conn.Close(ctx)
	require.Equal(t, 36*time.Hour, reconcile.DefaultQuietAfter)

	agent := store.Actor{Name: "token:agent:app01", Source: "agent"}
	send := func(p *reconcile.Processor, a store.Actor, scope map[string]string, items ...ingest.Item) ingest.Response {
		t.Helper()
		resp, err := p.Process(ctx, a, ingest.Request{Mode: ingest.ModeSnapshot, Scope: scope, Items: items})
		require.NoError(t, err)
		require.Empty(t, resp.Errors)
		return resp
	}
	cluster, host := map[string]string{"cluster": "pve-a"}, map[string]string{"host": "app01"}
	hv := node("hv-01", "node-uuid-1")
	app := vm("app01", "vm-uuid-1", "node-uuid-1", 2)
	seen := app
	seen.Relationships = nil // the agent doesn't know its hypervisor

	p := &reconcile.Processor{Store: st, StaleAfterRuns: 1}
	id := send(p, collector, cluster, hv, app).Items[1].CIID
	require.Equal(t, id, send(p, agent, host, seen).Items[0].CIID, "one CI, two sources")
	status := func() string {
		t.Helper()
		ci, err := st.GetCI(ctx, id)
		require.NoError(t, err)
		return ci.Status
	}
	quietFor := func(d time.Duration) {
		t.Helper()
		tag, err := conn.Exec(ctx, `UPDATE ingest_presence SET last_seen = now() - $2 * interval '1 second'
			WHERE ci_id = $1 AND source = 'agent'`, id, d.Seconds())
		require.NoError(t, err)
		require.EqualValues(t, 1, tag.RowsAffected())
	}

	assert.Zero(t, send(p, collector, cluster, hv).Counts.Stale, "the agent just reported it")
	quietFor(35 * time.Hour)
	assert.Zero(t, send(p, collector, cluster, hv).Counts.Stale, "a source that runs once a day still counts")
	quietFor(37 * time.Hour)
	forever := &reconcile.Processor{Store: st, StaleAfterRuns: 1, QuietAfter: -1}
	assert.Zero(t, send(forever, collector, cluster, hv).Counts.Stale, "turned off: a quiet source counts forever")
	assert.Equal(t, store.StatusActive, status())
	assert.Equal(t, 1, send(p, collector, cluster, hv).Counts.Stale)
	assert.Equal(t, store.StatusStale, status())

	// The other way round nothing changes: silence alone is no reason. The
	// agent is dead, but Proxmox still has the VM.
	assert.Equal(t, 1, send(p, collector, cluster, hv, app).Counts.Revived)
	assert.Zero(t, send(p, collector, cluster, hv, app).Counts.Stale)
	assert.Equal(t, store.StatusActive, status())
}

// Every run leaves a record: succeeded, partial (some items failed) or, when
// the transaction rolls back as a whole, failed with the reason.
func TestIngestRunsAreRecorded(t *testing.T) {
	st, dsn := storetest.New(t)
	ctx := context.Background()
	_, p := setupOn(t, st)
	scope := map[string]string{"cluster": "pve-a"}

	ok, err := p.Process(ctx, collector, ingest.Request{Mode: ingest.ModeSnapshot, Scope: scope,
		Items: []ingest.Item{node("hv-01", "node-uuid-1")}})
	require.NoError(t, err)
	run, err := st.GetIngestRun(ctx, ok.RunID)
	require.NoError(t, err)
	assert.Equal(t, store.RunSucceeded, run.Status)
	assert.Equal(t, "proxmox", run.Source)
	assert.Equal(t, "token:collector", run.Actor)
	assert.NotNil(t, run.FinishedAt)
	assert.JSONEq(t, `{"cluster":"pve-a"}`, string(run.Scope))

	partial, err := p.Process(ctx, collector, ingest.Request{Mode: ingest.ModeDelta,
		Items: []ingest.Item{node("hv-02", "node-uuid-2"), {Type: "no_such_type", Name: "x"}}})
	require.NoError(t, err)
	run, err = st.GetIngestRun(ctx, partial.RunID)
	require.NoError(t, err)
	assert.Equal(t, store.RunPartial, run.Status)
	assert.Contains(t, string(run.Errors), "no_such_type")

	// A store failure (not an item's fault) rolls the whole run back.
	conn, err := pgx.Connect(ctx, dsn)
	require.NoError(t, err)
	defer conn.Close(ctx)
	_, err = conn.Exec(ctx, `CREATE FUNCTION boom() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'disk on fire'; END $$;
		CREATE TRIGGER boom BEFORE INSERT ON ci FOR EACH ROW EXECUTE FUNCTION boom()`)
	require.NoError(t, err)
	failed, err := p.Process(ctx, collector, ingest.Request{Mode: ingest.ModeDelta,
		Items: []ingest.Item{node("hv-03", "node-uuid-3")}})
	require.Error(t, err)
	require.NotEmpty(t, failed.RunID)
	run, err = st.GetIngestRun(ctx, failed.RunID)
	require.NoError(t, err)
	assert.Equal(t, store.RunFailed, run.Status)
	assert.Contains(t, run.Error, "disk on fire")
	assert.JSONEq(t, `[]`, string(run.Errors))
	var counts ingest.Counts
	require.NoError(t, json.Unmarshal(run.Counts, &counts))
	assert.Equal(t, ingest.Counts{Received: 1}, counts)

	runs, err := st.ListIngestRuns(ctx, store.IngestRunFilter{Source: "proxmox"})
	require.NoError(t, err)
	require.Len(t, runs, 3)
	assert.Equal(t, failed.RunID, runs[0].ID, "newest first")
	runs, err = st.ListIngestRuns(ctx, store.IngestRunFilter{Status: store.RunFailed})
	require.NoError(t, err)
	require.Len(t, runs, 1)
	assert.Equal(t, failed.RunID, runs[0].ID)
}

// A hypervisor is a server whose observed roles are [hypervisor]. Intended
// roles may add others the collector can't see (no drift); leaving
// hypervisor out (the box is being repurposed) is drift until the collector
// stops reporting it as a hypervisor.
func TestRepurposedHypervisorShowsRoleDrift(t *testing.T) {
	st, p := setup(t)
	ctx := context.Background()
	resp, err := p.Process(ctx, collector, ingest.Request{Mode: ingest.ModeDelta, Items: []ingest.Item{node("hv-01", "node-uuid-1")}})
	require.NoError(t, err)
	require.Empty(t, resp.Errors)
	id := resp.Items[0].CIID

	ci, err := st.GetCI(ctx, id)
	require.NoError(t, err)
	assert.Equal(t, "server", ci.Type)
	assert.Empty(t, ci.Drift)

	setRoles := func(roles string) store.CI {
		t.Helper()
		_, err := st.SetAttributes(ctx, store.Actor{Name: "token:test", Source: "api"}, id, schema.Intended,
			map[string]json.RawMessage{"role": j(roles)})
		require.NoError(t, err)
		ci, err := st.GetCI(ctx, id)
		require.NoError(t, err)
		return ci
	}
	assert.Empty(t, setRoles(`["hypervisor","backup","ntp"]`).Drift, "more roles than the collector sees is fine")

	ci = setRoles(`["db"]`)
	require.Len(t, ci.Drift, 1)
	assert.Equal(t, "role", ci.Drift[0].Key)
	assert.JSONEq(t, `["db"]`, string(ci.Drift[0].Intended))
	assert.JSONEq(t, `["hypervisor"]`, string(ci.Drift[0].Observed))

	_, err = st.SetAttributes(ctx, store.Actor{Name: "token:test", Source: "api"}, id, schema.Intended,
		map[string]json.RawMessage{"role": j(`["not_a_role"]`)})
	assert.Error(t, err, "roles come from the shared list")
}

// A snapshot item is everything its source sees of the CI: keys the source
// no longer reports are removed (so an old value from a trusted source
// can't outrank a fresh one), other sources' values stay, and a delta
// removes nothing.
func TestSnapshotClearsUnreportedKeys(t *testing.T) {
	st, p := setup(t)
	ctx := context.Background()
	scope := map[string]string{"cluster": "pve-a"}
	snapshot := func(items ...ingest.Item) ingest.Response {
		t.Helper()
		resp, err := p.Process(ctx, collector, ingest.Request{Mode: ingest.ModeSnapshot, Scope: scope, Items: items})
		require.NoError(t, err)
		require.Empty(t, resp.Errors)
		return resp
	}
	app := vm("app01", "vm-uuid-1", "node-uuid-1", 4)
	resp := snapshot(node("hv-01", "node-uuid-1"), app)
	id := resp.Items[1].CIID

	// Another source reports power_state too.
	facts := store.Actor{Name: "token:facts", Source: "ansible-facts"}
	_, err := st.SetAttributes(ctx, facts, id, schema.Observed, map[string]json.RawMessage{"power_state": j(`"stopped"`)})
	require.NoError(t, err)

	// A delta without power_state removes nothing.
	_, err = p.Process(ctx, collector, ingest.Request{Mode: ingest.ModeDelta, Items: []ingest.Item{{Type: "vm",
		Identity: map[string]json.RawMessage{"smbios_uuid": j(`"vm-uuid-1"`)}, Observed: map[string]json.RawMessage{"vcpus": j(`4`)}}}})
	require.NoError(t, err)
	got, err := st.GetCI(ctx, id)
	require.NoError(t, err)
	ps := got.Attributes["power_state"]
	require.Len(t, ps.Other, 1)
	assert.ElementsMatch(t, []string{"proxmox", "ansible-facts"}, []string{ps.Observed.Source, ps.Other[0].Source},
		"the delta left proxmox's value")

	// The next snapshot no longer reports power_state.
	delete(app.Observed, "power_state")
	resp = snapshot(node("hv-01", "node-uuid-1"), app)
	assert.Equal(t, ingest.ResultUpdated, resp.Items[1].Result)
	got, err = st.GetCI(ctx, id)
	require.NoError(t, err)
	ps = got.Attributes["power_state"]
	require.NotNil(t, ps)
	assert.Equal(t, "ansible-facts", ps.Observed.Source, "only the other source's value is left")
	assert.Empty(t, ps.Other)
	for _, k := range []string{"vcpus", "smbios_uuid", "fqdn"} {
		require.Contains(t, got.Attributes, k, "reported keys and identity values stay")
		assert.Equal(t, "proxmox", got.Attributes[k].Observed.Source, k)
	}

	// The removal is in change_log, and sending the snapshot again is a no-op.
	hist, err := st.History(ctx, id, 1)
	require.NoError(t, err)
	require.Len(t, hist, 1)
	require.Len(t, hist[0].Diff, 1)
	assert.Equal(t, "attributes.power_state", hist[0].Diff[0].Field)
	assert.Equal(t, "proxmox", hist[0].Diff[0].Source)
	assert.Nil(t, hist[0].Diff[0].New, "removed")
	resp = snapshot(node("hv-01", "node-uuid-1"), app)
	assert.Equal(t, ingest.ResultUnchanged, resp.Items[1].Result)
}

// An item's packages replace its source's package list for the CI; absent
// packages leave it alone, [] clears it, and other sources' lists stay.
func TestPackageInventory(t *testing.T) {
	st, p := setup(t)
	ctx := context.Background()
	facts := store.Actor{Name: "token:facts", Source: "ansible-facts"}
	host := func(pkgs []ingest.Package) ingest.Item {
		return ingest.Item{Type: "vm", Name: "app01",
			Identity: map[string]json.RawMessage{"fqdn": j(`"app01.example.local"`)}, Packages: pkgs}
	}
	send := func(mode string, items ...ingest.Item) ingest.Response {
		t.Helper()
		resp, err := p.Process(ctx, facts, ingest.Request{Mode: mode, Scope: map[string]string{"inventory": "dc1"}, Items: items})
		require.NoError(t, err)
		return resp
	}
	base := []ingest.Package{
		{Name: "openssl", Version: "1:3.0.7-27.el9", Arch: "x86_64", Repo: "baseos"},
		{Name: "bash", Version: "5.1.8-9.el9", Arch: "x86_64"},
		{Name: "bash", Version: "5.1.8-9.el9", Arch: "x86_64"}, // duplicates count once
	}
	resp := send(ingest.ModeSnapshot, host(base))
	require.Empty(t, resp.Errors)
	assert.Equal(t, 2, resp.Counts.PackagesAdded)
	id := resp.Items[0].CIID

	// The same list again writes nothing.
	before, err := st.History(ctx, id, 100)
	require.NoError(t, err)
	resp = send(ingest.ModeSnapshot, host(base))
	assert.Equal(t, ingest.ResultUnchanged, resp.Items[0].Result)
	assert.Zero(t, resp.Counts.PackagesAdded+resp.Counts.PackagesRemoved)
	after, err := st.History(ctx, id, 100)
	require.NoError(t, err)
	assert.Len(t, after, len(before))

	// Another source reports a package on the same CI.
	trajectory := store.Actor{Name: "token:trajectory", Source: "trajectory"}
	_, err = st.ReplacePackages(ctx, trajectory, id, []store.Package{{Name: "trajectory-agent", Version: "0.4.0"}})
	require.NoError(t, err)

	// An upgrade: one removed, one added, one change_log entry.
	upgraded := []ingest.Package{base[1], {Name: "openssl", Version: "1:3.0.15-1.el9", Arch: "x86_64", Repo: "baseos"}}
	resp = send(ingest.ModeSnapshot, host(upgraded))
	assert.Equal(t, ingest.ResultUpdated, resp.Items[0].Result)
	assert.Equal(t, 1, resp.Counts.PackagesAdded)
	assert.Equal(t, 1, resp.Counts.PackagesRemoved)
	hist, err := st.History(ctx, id, 1)
	require.NoError(t, err)
	require.Len(t, hist[0].Diff, 1)
	assert.Equal(t, "packages", hist[0].Diff[0].Field)
	assert.JSONEq(t, `[{"name":"openssl","version":"1:3.0.7-27.el9","arch":"x86_64","repo":"baseos"}]`, string(hist[0].Diff[0].Old))
	assert.JSONEq(t, `[{"name":"openssl","version":"1:3.0.15-1.el9","arch":"x86_64","repo":"baseos"}]`, string(hist[0].Diff[0].New))

	// Absent packages leave the list alone, in a snapshot too.
	resp = send(ingest.ModeSnapshot, host(nil))
	assert.Zero(t, resp.Counts.PackagesRemoved)
	pkgs, err := st.CIPackages(ctx, id)
	require.NoError(t, err)
	require.Len(t, pkgs, 3)
	assert.Equal(t, []string{"bash", "openssl", "trajectory-agent"}, []string{pkgs[0].Name, pkgs[1].Name, pkgs[2].Name})

	// Version queries compare as package versions, not strings.
	old, err := st.FindPackages(ctx, store.PackageQuery{Name: "openssl", VersionLT: "1:3.0.9"})
	require.NoError(t, err)
	assert.Empty(t, old, "3.0.15 is newer than 3.0.9")
	cur, err := st.FindPackages(ctx, store.PackageQuery{Name: "openssl", VersionGE: "1:3.0.9"})
	require.NoError(t, err)
	require.Len(t, cur, 1)
	assert.Equal(t, "app01", cur[0].CI.Name)
	assert.Equal(t, "ansible-facts", cur[0].Source)
	pre, err := st.FindPackages(ctx, store.PackageQuery{NamePrefix: "traj"})
	require.NoError(t, err)
	assert.Len(t, pre, 1)
	_, err = st.FindPackages(ctx, store.PackageQuery{})
	assert.Error(t, err, "a name or prefix is required")

	// A bad package fails its item alone.
	resp = send(ingest.ModeDelta, host([]ingest.Package{{Name: "broken"}}), ingest.Item{Type: "vm", Name: "app02",
		Identity: map[string]json.RawMessage{"fqdn": j(`"app02.example.local"`)}, Packages: []ingest.Package{{Name: "bash", Version: "5.1.8-9.el9"}}})
	assert.Equal(t, 1, resp.Counts.Failed)
	require.Len(t, resp.Errors, 1)
	assert.Contains(t, resp.Errors[0].Details[0], "name and version are required")
	assert.Equal(t, 1, resp.Counts.PackagesAdded, "the good item's package")

	// [] clears this source's list; the other source's stays.
	resp = send(ingest.ModeDelta, host([]ingest.Package{}))
	assert.Equal(t, 2, resp.Counts.PackagesRemoved)
	pkgs, err = st.CIPackages(ctx, id)
	require.NoError(t, err)
	require.Len(t, pkgs, 1)
	assert.Equal(t, "trajectory", pkgs[0].Source)

	// Retired CIs are left out of queries unless asked for.
	retired := store.StatusRetired
	_, err = st.UpdateCI(ctx, facts, id, store.CIPatch{Status: &retired})
	require.NoError(t, err)
	found, err := st.FindPackages(ctx, store.PackageQuery{Name: "trajectory-agent"})
	require.NoError(t, err)
	assert.Empty(t, found)
	found, err = st.FindPackages(ctx, store.PackageQuery{Name: "trajectory-agent", Statuses: []string{store.StatusRetired}})
	require.NoError(t, err)
	assert.Len(t, found, 1)
}

// Keys an item lists in keep (the sender could not read them this time)
// keep their values in a snapshot; a bad key in keep fails the item.
func TestSnapshotKeepsUnreadKeys(t *testing.T) {
	st, p := setup(t)
	ctx := context.Background()
	scope := map[string]string{"cluster": "pve-a"}
	app := vm("app01", "vm-uuid-1", "node-uuid-1", 4)
	snapshot := func(items ...ingest.Item) ingest.Response {
		t.Helper()
		resp, err := p.Process(ctx, collector, ingest.Request{Mode: ingest.ModeSnapshot, Scope: scope, Items: items})
		require.NoError(t, err)
		return resp
	}
	id := snapshot(node("hv-01", "node-uuid-1"), app).Items[1].CIID

	delete(app.Observed, "power_state")
	app.Keep = []string{"power_state", "not_a_key_of_vm"}
	resp := snapshot(node("hv-01", "node-uuid-1"), app)
	require.Empty(t, resp.Errors)
	assert.Equal(t, ingest.ResultUnchanged, resp.Items[1].Result)
	got, err := st.GetCI(ctx, id)
	require.NoError(t, err)
	require.Contains(t, got.Attributes, "power_state", "kept")

	app.Keep = nil
	resp = snapshot(node("hv-01", "node-uuid-1"), app)
	assert.Equal(t, ingest.ResultUpdated, resp.Items[1].Result)
	got, err = st.GetCI(ctx, id)
	require.NoError(t, err)
	assert.NotContains(t, got.Attributes, "power_state", "no longer kept: removed")

	app.Keep = []string{"Power State"}
	resp = snapshot(node("hv-01", "node-uuid-1"), app)
	require.Len(t, resp.Errors, 1)
	assert.Contains(t, resp.Errors[0].Details[0], "keep")
}

// A CI two sources report goes stale only when both have stopped, so one
// source dropping it while another still sees it doesn't stale it and the
// other revive it on every run.
func TestStaleOnlyWhenEverySourceStops(t *testing.T) {
	st, p := setup(t) // stale after one missed run
	ctx := context.Background()
	item := ingest.Item{Type: "vm", Name: "app01",
		Identity: map[string]json.RawMessage{"fqdn": j(`"app01.example.local"`)}}
	agent := store.Actor{Name: "token:agent", Source: "agent"}
	send := func(a store.Actor, scope string, items ...ingest.Item) ingest.Response {
		t.Helper()
		resp, err := p.Process(ctx, a, ingest.Request{Mode: ingest.ModeSnapshot, Scope: map[string]string{"host": scope}, Items: items})
		require.NoError(t, err)
		require.Empty(t, resp.Errors)
		return resp
	}
	id := send(collector, "pve-a", item).Items[0].CIID
	send(agent, "app01", item)
	status := func() string {
		t.Helper()
		c, err := st.GetCI(ctx, id)
		require.NoError(t, err)
		return c.Status
	}

	for range 3 {
		assert.Zero(t, send(agent, "app01").Counts.Stale, "the agent stopped, but proxmox still reports it")
		assert.Equal(t, store.StatusActive, status())
		send(collector, "pve-a", item)
	}
	assert.Equal(t, 1, send(collector, "pve-a").Counts.Stale, "now neither reports it")
	assert.Equal(t, store.StatusStale, status())
}
