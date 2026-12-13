// SPDX-License-Identifier: AGPL-3.0-only

package graph

import (
	"context"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// memSource is an in-memory Source that counts its calls.
type memSource struct {
	edges []Edge
	calls int
}

func (m *memSource) EdgesTouching(_ context.Context, ids []string, _ Filter) ([]Edge, error) {
	m.calls++
	var out []Edge
	for _, e := range m.edges {
		if slices.Contains(ids, e.From) || slices.Contains(ids, e.To) {
			out = append(out, e)
		}
	}
	return out, nil
}

// Relationship rules like the infra schema pack's.
func runsOn(vm, server string) Edge {
	return Edge{Type: "runs_on", InverseName: "hosts", From: vm, To: server, Direction: DirToFrom, Mode: ModeFull}
}
func deployedOn(app, host string) Edge {
	return Edge{Type: "deployed_on", InverseName: "hosts_applications", From: app, To: host, Direction: DirToFrom, Mode: ModeFull}
}
func dependsOn(a, b string) Edge {
	return Edge{Type: "depends_on", InverseName: "depended_on_by", From: a, To: b, Direction: DirToFrom, Mode: ModeDegraded}
}
func backedUpTo(vm, ds string) Edge {
	return Edge{Type: "backed_up_to", InverseName: "holds_backups_of", From: vm, To: ds, Direction: DirToFrom, Mode: ModeNone}
}

// estate: hv-07 hosts vm-1 and vm-2; app-db runs on vm-1, app-web on vm-2;
// app-web depends on app-db; svc-shop depends on app-web; vm-1 is backed
// up to ds-1.
func estate() *memSource {
	return &memSource{edges: []Edge{
		runsOn("vm-1", "hv-07"), runsOn("vm-2", "hv-07"), runsOn("vm-3", "hv-08"),
		deployedOn("app-db", "vm-1"), deployedOn("app-web", "vm-2"),
		dependsOn("app-web", "app-db"), dependsOn("svc-shop", "app-web"),
		backedUpTo("vm-1", "ds-1"),
	}}
}

func byCI(as []Affected) map[string]Affected {
	m := map[string]Affected{}
	for _, a := range as {
		m[a.CI] = a
	}
	return m
}

func TestImpactHypervisor(t *testing.T) {
	src := estate()
	got, err := Impact(context.Background(), src, []string{"hv-07"}, Filter{}, 0)
	require.NoError(t, err)
	m := byCI(got)
	assert.Equal(t, Affected{CI: "vm-1", Impact: ModeFull, Depth: 1, Via: Via{Relationship: "runs_on", CI: "hv-07"}}, m["vm-1"])
	assert.Equal(t, Affected{CI: "app-db", Impact: ModeFull, Depth: 2, Via: Via{Relationship: "deployed_on", CI: "vm-1"}}, m["app-db"])
	assert.Equal(t, ModeFull, m["app-web"].Impact, "app-web runs on vm-2, also on hv-07")
	// svc-shop only depends on app-web (degraded), so it is degraded.
	assert.Equal(t, Affected{CI: "svc-shop", Impact: ModeDegraded, Depth: 3, Via: Via{Relationship: "depends_on", CI: "app-web"}}, m["svc-shop"])
	assert.NotContains(t, m, "ds-1", "a backup datastore is not affected by its VM")
	assert.NotContains(t, m, "vm-3")
	assert.NotContains(t, m, "hv-07", "starts are not listed")
	assert.Len(t, got, 5)
	// Sorted by depth.
	assert.True(t, slices.IsSortedFunc(got, func(a, b Affected) int { return a.Depth - b.Depth }))
}

func TestImpactDegradedThenFull(t *testing.T) {
	// app-db fails: app-web is degraded (depends_on), svc-shop too.
	got, err := Impact(context.Background(), estate(), []string{"app-db"}, Filter{}, 0)
	require.NoError(t, err)
	m := byCI(got)
	assert.Equal(t, ModeDegraded, m["app-web"].Impact)
	assert.Equal(t, ModeDegraded, m["svc-shop"].Impact)
	assert.NotContains(t, m, "vm-1", "an application failing does not take down its host")

	// Reached degraded at depth 1 and fully at depth 2: full wins.
	src := &memSource{edges: []Edge{
		dependsOn("app-x", "vm-a"), runsOn("vm-b", "vm-a"), deployedOn("app-x", "vm-b"),
	}}
	got, err = Impact(context.Background(), src, []string{"vm-a"}, Filter{}, 0)
	require.NoError(t, err)
	m = byCI(got)
	assert.Equal(t, Affected{CI: "app-x", Impact: ModeFull, Depth: 2, Via: Via{Relationship: "deployed_on", CI: "vm-b"}}, m["app-x"])
}

func TestImpactDirectionsAndDepth(t *testing.T) {
	src := &memSource{edges: []Edge{
		{Type: "feeds", InverseName: "fed_by", From: "a", To: "b", Direction: DirFromTo, Mode: ModeFull},
		{Type: "peers", InverseName: "peers", From: "c", To: "b", Direction: DirBoth, Mode: ModeFull},
		{Type: "documents", InverseName: "documented_by", From: "d", To: "a", Direction: DirNone, Mode: ModeFull},
	}}
	got, err := Impact(context.Background(), src, []string{"a"}, Filter{}, 0)
	require.NoError(t, err)
	m := byCI(got)
	assert.Equal(t, Via{Relationship: "fed_by", CI: "a"}, m["b"].Via)
	assert.Equal(t, Via{Relationship: "peers", CI: "b"}, m["c"].Via)
	assert.NotContains(t, m, "d")

	got, err = Impact(context.Background(), src, []string{"a"}, Filter{}, 1)
	require.NoError(t, err)
	assert.Len(t, got, 1)

	_, err = Impact(context.Background(), src, []string{"a"}, Filter{}, MaxDepth+1)
	assert.ErrorIs(t, err, ErrTooDeep)
}

func TestImpactSeveralStartsAndCycles(t *testing.T) {
	src := &memSource{edges: []Edge{
		dependsOn("a", "b"), dependsOn("b", "a"), dependsOn("c", "b"),
	}}
	got, err := Impact(context.Background(), src, []string{"a", "b"}, Filter{}, 0)
	require.NoError(t, err)
	assert.Equal(t, []Affected{{CI: "c", Impact: ModeDegraded, Depth: 1, Via: Via{Relationship: "depends_on", CI: "b"}}}, got)
}

func TestImpactLoadsEachLevelOnce(t *testing.T) {
	src := estate()
	_, err := Impact(context.Background(), src, []string{"hv-07"}, Filter{}, 0)
	require.NoError(t, err)
	// Levels: hv-07, vms, apps, svc-shop, then nothing new; the second
	// pass reuses the cache.
	assert.LessOrEqual(t, src.calls, 4)
}

func TestPath(t *testing.T) {
	src := estate()
	got, err := Path(context.Background(), src, "svc-shop", "hv-07", Filter{}, 0)
	require.NoError(t, err)
	assert.Equal(t, []Hop{
		{"svc-shop", "depends_on", "app-web"},
		{"app-web", "deployed_on", "vm-2"},
		{"vm-2", "runs_on", "hv-07"},
	}, got)

	// Against the edge direction, with inverse names.
	got, err = Path(context.Background(), src, "hv-07", "app-db", Filter{}, 0)
	require.NoError(t, err)
	assert.Equal(t, []Hop{{"hv-07", "hosts", "vm-1"}, {"vm-1", "hosts_applications", "app-db"}}, got)

	got, err = Path(context.Background(), src, "vm-1", "vm-3", Filter{}, 0)
	require.NoError(t, err)
	assert.Nil(t, got, "no path")

	got, err = Path(context.Background(), src, "svc-shop", "hv-07", Filter{}, 2)
	require.NoError(t, err)
	assert.Nil(t, got, "out of reach")

	got, err = Path(context.Background(), src, "vm-1", "vm-1", Filter{}, 0)
	require.NoError(t, err)
	assert.Equal(t, []Hop{}, got)
}

func byNearby(ns []Nearby) map[string]Nearby {
	m := map[string]Nearby{}
	for _, n := range ns {
		m[n.CI] = n
	}
	return m
}

func TestAroundUpstreamAndNeighbours(t *testing.T) {
	got, err := Around(context.Background(), estate(), []string{"app-web"}, Filter{}, 0, false)
	require.NoError(t, err)
	m := byNearby(got)
	assert.Equal(t, Nearby{CI: "vm-2", Depth: 1, Via: Via{Relationship: "hosts_applications", CI: "app-web"}, Upstream: true}, m["vm-2"])
	assert.Equal(t, Nearby{CI: "app-db", Depth: 1, Via: Via{Relationship: "depended_on_by", CI: "app-web"}, Upstream: true}, m["app-db"])
	assert.Equal(t, Nearby{CI: "hv-07", Depth: 2, Via: Via{Relationship: "hosts", CI: "vm-2"}, Upstream: true}, m["hv-07"])
	assert.Equal(t, Nearby{CI: "vm-1", Depth: 2, Via: Via{Relationship: "hosts_applications", CI: "app-db"}, Upstream: true}, m["vm-1"])
	assert.Equal(t, Nearby{CI: "svc-shop", Depth: 1, Via: Via{Relationship: "depends_on", CI: "app-web"}}, m["svc-shop"],
		"a dependent is a neighbour, not a cause")
	assert.NotContains(t, m, "ds-1", "a backup link carries no impact, and it is not next to app-web")
	assert.Len(t, got, 5)
	assert.True(t, slices.IsSortedFunc(got, func(a, b Nearby) int { return a.Depth - b.Depth }))
}

func TestAroundHostLeavesOutSiblings(t *testing.T) {
	got, err := Around(context.Background(), estate(), []string{"vm-1"}, Filter{}, 0, false)
	require.NoError(t, err)
	m := byNearby(got)
	assert.True(t, m["hv-07"].Upstream)
	assert.False(t, m["app-db"].Upstream, "what runs on the host is a neighbour")
	assert.Contains(t, m, "ds-1")
	assert.NotContains(t, m, "vm-2", "another VM on the same hypervisor is not near")
	assert.Len(t, got, 3)

	got, err = Around(context.Background(), estate(), []string{"vm-1"}, Filter{}, 2, true)
	require.NoError(t, err)
	m = byNearby(got)
	assert.Equal(t, 2, m["vm-2"].Depth, "with all, any edge counts")
	assert.Equal(t, 2, m["app-web"].Depth)
	_, err = Around(context.Background(), estate(), []string{"vm-1"}, Filter{}, MaxDepth+1, false)
	assert.ErrorIs(t, err, ErrTooDeep)
}

func hasMember(cluster, member string) Edge {
	return Edge{Type: "has_member", InverseName: "member_of", From: cluster, To: member, Direction: DirToFrom, Mode: ModeRedundant}
}
func fronts(vip, target string) Edge {
	return Edge{Type: "fronts", InverseName: "fronted_by", From: vip, To: target, Direction: DirToFrom, Mode: ModeFull}
}

// agEstate: availability group ag-prod has two instances, mssql@sql01 on
// sql01 and mssql@sql02 on sql02 (a VM on hv-1); its listener fronts it
// and the service orders depends on the listener. lb-solo is a
// cluster with one member.
func agEstate() *memSource {
	return &memSource{edges: []Edge{
		hasMember("ag-prod", "i1"), hasMember("ag-prod", "i2"),
		deployedOn("i1", "sql01"), deployedOn("i2", "sql02"), runsOn("sql02", "hv-1"),
		fronts("listener", "ag-prod"), dependsOn("orders", "listener"),
		hasMember("lb-solo", "h1"),
	}}
}

func TestImpactRedundant(t *testing.T) {
	ctx := context.Background()
	got, err := Impact(ctx, agEstate(), []string{"sql01"}, Filter{}, 0)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"i1": ModeFull, "ag-prod": ModeDegraded, "listener": ModeDegraded, "orders": ModeDegraded},
		impacts(got), "one node down: the group runs on the other")
	assert.Equal(t, []Group{{Relationship: "has_member", Members: 2, Down: 1}}, byCI(got)["ag-prod"].Groups)
	assert.Nil(t, byCI(got)["listener"].Groups)

	got, err = Impact(ctx, agEstate(), []string{"sql01", "sql02"}, Filter{}, 0)
	require.NoError(t, err)
	m := byCI(got)
	assert.Equal(t, map[string]string{"i1": ModeFull, "i2": ModeFull, "ag-prod": ModeFull, "listener": ModeFull, "orders": ModeDegraded},
		impacts(got), "every member down: the group is down, and so is what it fronts")
	assert.Equal(t, Affected{CI: "ag-prod", Impact: ModeFull, Depth: 2, Via: Via{Relationship: "has_member", CI: "i1"},
		Groups: []Group{{Relationship: "has_member", Members: 2, Down: 2}}}, m["ag-prod"])
	assert.Equal(t, 3, m["listener"].Depth)

	// The last member is reached by a longer chain (hv-1 → sql02 → i2).
	got, err = Impact(ctx, agEstate(), []string{"sql01", "hv-1"}, Filter{}, 0)
	require.NoError(t, err)
	m = byCI(got)
	assert.Equal(t, Affected{CI: "ag-prod", Impact: ModeFull, Depth: 3, Via: Via{Relationship: "has_member", CI: "i2"},
		Groups: []Group{{Relationship: "has_member", Members: 2, Down: 2}}}, m["ag-prod"])
	assert.Equal(t, ModeFull, m["listener"].Impact)

	// Too shallow to see every member: degraded at most.
	got, err = Impact(ctx, agEstate(), []string{"sql01", "hv-1"}, Filter{}, 2)
	require.NoError(t, err)
	assert.Equal(t, ModeDegraded, byCI(got)["ag-prod"].Impact)
	assert.Equal(t, []Group{{Relationship: "has_member", Members: 2, Down: 2}}, byCI(got)["ag-prod"].Groups,
		"both members are within reach; the group itself is one hop too far to be down")

	got, err = Impact(ctx, agEstate(), []string{"h1"}, Filter{}, 0)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"lb-solo": ModeFull}, impacts(got), "a group of one is down with its member")
}

func TestAroundRedundantIsUpstream(t *testing.T) {
	got, err := Around(context.Background(), agEstate(), []string{"ag-prod"}, Filter{}, 0, false)
	require.NoError(t, err)
	m := byNearby(got)
	assert.True(t, m["i1"].Upstream, "a member can cause a problem in its group")
	assert.True(t, m["sql02"].Upstream)
	assert.False(t, m["listener"].Upstream)
}

func impacts(as []Affected) map[string]string {
	m := map[string]string{}
	for _, a := range as {
		m[a.CI] = a.Impact
	}
	return m
}

func TestImpactAssuming(t *testing.T) {
	ctx := context.Background()

	// hv-1 failed earlier (taking sql02 and i2 down); now sql01 fails: the
	// group is down, and that is hv-1's doing as much as sql01's.
	got, used, err := ImpactAssuming(ctx, agEstate(), Whole("sql01"), Whole("hv-1"), Filter{}, 0)
	require.NoError(t, err)
	m := byCI(got)
	assert.Equal(t, map[string]string{"i1": ModeFull, "ag-prod": ModeFull, "listener": ModeFull, "orders": ModeDegraded},
		impacts(got), "the second node of the pair takes the group down")
	assert.Equal(t, []Group{{Relationship: "has_member", Members: 2, Down: 2}}, m["ag-prod"].Groups)
	assert.Equal(t, Via{Relationship: "has_member", CI: "i1"}, m["ag-prod"].Via, "reached through the new failure")
	assert.Equal(t, 2, m["ag-prod"].Depth)
	assert.False(t, m["ag-prod"].AlreadyDown)
	assert.Equal(t, Whole("hv-1"), used)

	// The same question with nothing assumed is the plain answer.
	plain, err := Impact(ctx, agEstate(), []string{"sql01"}, Filter{}, 0)
	require.NoError(t, err)
	got, used, err = ImpactAssuming(ctx, agEstate(), Whole("sql01"), nil, Filter{}, 0)
	require.NoError(t, err)
	assert.Equal(t, plain, got)
	assert.Empty(t, used)

	// An assumed failure that touches nothing the question reaches is not used.
	got, used, err = ImpactAssuming(ctx, agEstate(), Whole("sql01"), Whole("h1"), Filter{}, 0)
	require.NoError(t, err)
	assert.Equal(t, plain, got)
	assert.Empty(t, used)

	// Partly down before: one of two members held, counted in the group
	// even though the group stays degraded (a third member remains).
	three := agEstate()
	three.edges = append(three.edges, hasMember("ag-prod", "i3"))
	got, used, err = ImpactAssuming(ctx, three, Whole("sql01"), Whole("sql02"), Filter{}, 0)
	require.NoError(t, err)
	assert.Equal(t, ModeDegraded, byCI(got)["ag-prod"].Impact)
	assert.Equal(t, []Group{{Relationship: "has_member", Members: 3, Down: 2}}, byCI(got)["ag-prod"].Groups)
	assert.Equal(t, Whole("sql02"), used)

	// Something the assumed failures already took down is marked.
	got, _, err = ImpactAssuming(ctx, agEstate(), Whole("hv-1"), Whole("sql02"), Filter{}, 0)
	require.NoError(t, err)
	assert.True(t, byCI(got)["i2"].AlreadyDown, "sql02 failing already took its instance down")
	assert.True(t, byCI(got)["sql02"].AlreadyDown, "sql02 itself was reported down")

	// A start that is also held is not assumed against itself.
	got, used, err = ImpactAssuming(ctx, agEstate(), Whole("sql01"), Whole("sql01"), Filter{}, 0)
	require.NoError(t, err)
	assert.Equal(t, plain, got)
	assert.Empty(t, used)
}

// deployed is deployed_on as the infra pack has it: redundant.
func deployed(app, host string) Edge {
	e := deployedOn(app, host)
	e.Mode = ModeRedundant
	return e
}

// A failure of an application on one host: that member of its group is
// down, not the host and not the application while another is left.
func TestImpactOnOneHost(t *testing.T) {
	ctx := context.Background()
	estate := func() *memSource {
		return &memSource{edges: []Edge{
			deployed("pg", "db01"), deployed("pg", "db02"), deployed("other", "db01"),
			dependsOn("svc", "pg"),
			runsOn("db01", "hv-1"), runsOn("db02", "hv-2"),
		}}
	}
	on := func(ci, host string) Failure {
		return Failure{CI: ci, On: host, Via: Via{Relationship: "deployed_on", CI: host}}
	}
	group := func(down int) []Group {
		return []Group{{Relationship: "deployed_on", Members: 2, Down: down}}
	}

	// One of two: degraded, and nothing else on the host is touched.
	got, used, err := ImpactAssuming(ctx, estate(), []Failure{on("pg", "db01")}, nil, Filter{}, 0)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"pg": ModeDegraded, "svc": ModeDegraded}, impacts(got))
	assert.Equal(t, Affected{CI: "pg", Impact: ModeDegraded, Depth: 1, Via: Via{Relationship: "deployed_on", CI: "db01"}, Groups: group(1)}, byCI(got)["pg"])
	assert.Empty(t, used)

	// Both at once, and the second after the first.
	got, _, err = ImpactAssuming(ctx, estate(), []Failure{on("pg", "db01"), on("pg", "db02")}, nil, Filter{}, 0)
	require.NoError(t, err)
	assert.Equal(t, ModeFull, byCI(got)["pg"].Impact)
	got, used, err = ImpactAssuming(ctx, estate(), []Failure{on("pg", "db01")}, []Failure{on("pg", "db02")}, Filter{}, 0)
	require.NoError(t, err)
	assert.Equal(t, ModeFull, byCI(got)["pg"].Impact)
	assert.Equal(t, group(2), byCI(got)["pg"].Groups)
	assert.False(t, byCI(got)["pg"].AlreadyDown)
	assert.Equal(t, []Failure{on("pg", "db02")}, used)

	// A host and a service mix, either way round, by what takes the host down.
	got, used, err = ImpactAssuming(ctx, estate(), Whole("hv-2"), []Failure{on("pg", "db01")}, Filter{}, 0)
	require.NoError(t, err)
	assert.Equal(t, ModeFull, byCI(got)["pg"].Impact)
	assert.Equal(t, 2, byCI(got)["pg"].Depth)
	assert.Equal(t, []Failure{on("pg", "db01")}, used)
	got, used, err = ImpactAssuming(ctx, estate(), []Failure{on("pg", "db01")}, Whole("hv-2"), Filter{}, 0)
	require.NoError(t, err)
	assert.Equal(t, ModeFull, byCI(got)["pg"].Impact)
	assert.Equal(t, Whole("hv-2"), used)

	// Its host already down: nothing new. Both members already down: marked.
	got, _, err = ImpactAssuming(ctx, estate(), []Failure{on("pg", "db01")}, Whole("db01"), Filter{}, 0)
	require.NoError(t, err)
	assert.Equal(t, ModeDegraded, byCI(got)["pg"].Impact)
	assert.Equal(t, group(1), byCI(got)["pg"].Groups)
	got, _, err = ImpactAssuming(ctx, estate(), []Failure{on("pg", "db01")}, Whole("db01", "db02"), Filter{}, 0)
	require.NoError(t, err)
	assert.True(t, byCI(got)["pg"].AlreadyDown)

	// Reporting it again doesn't assume it against itself.
	got, used, err = ImpactAssuming(ctx, estate(), []Failure{on("pg", "db01")}, []Failure{on("pg", "db01")}, Filter{}, 0)
	require.NoError(t, err)
	assert.Equal(t, ModeDegraded, byCI(got)["pg"].Impact)
	assert.False(t, byCI(got)["pg"].AlreadyDown)
	assert.Empty(t, used)

	// An assumed last member takes its application down for others' groups.
	lb := estate()
	lb.edges = append(lb.edges, hasMember("cl", "other"), hasMember("cl", "x"))
	got, used, err = ImpactAssuming(ctx, lb, Whole("x"), []Failure{on("other", "db01")}, Filter{}, 0)
	require.NoError(t, err)
	assert.Equal(t, ModeFull, byCI(got)["cl"].Impact)
	assert.Equal(t, []Failure{on("other", "db01")}, used)

	// A group of one, or a full edge: down. No edge to the CI it is on:
	// down only if it is placed nowhere.
	got, _, err = ImpactAssuming(ctx, estate(), []Failure{on("other", "db01")}, nil, Filter{}, 0)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"other": ModeFull}, impacts(got))
	got, _, err = ImpactAssuming(ctx, &memSource{edges: []Edge{deployedOn("a", "h1"), deployedOn("a", "h2")}}, []Failure{on("a", "h1")}, nil, Filter{}, 0)
	require.NoError(t, err)
	assert.Equal(t, ModeFull, byCI(got)["a"].Impact)
	got, _, err = ImpactAssuming(ctx, estate(), []Failure{on("pg", "hv-1")}, nil, Filter{}, 0)
	require.NoError(t, err)
	assert.Equal(t, ModeDegraded, byCI(got)["pg"].Impact)
	sole := on("lone", "db01")
	sole.Sole = true
	got, _, err = ImpactAssuming(ctx, &memSource{edges: []Edge{dependsOn("svc", "lone")}}, []Failure{sole}, nil, Filter{}, 0)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"lone": ModeFull, "svc": ModeDegraded}, impacts(got))
}
